// Package catalog indexes the library for browsing: every album folder with
// the tags, cover and length of its FLAC files. It never writes to the
// library. What it read is cached in a file outside the library, and a
// rescan reads only files whose size or modification time changed, so
// keeping the index current is cheap.
package catalog

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/soerenschneider/taki/internal/flac"
	"github.com/soerenschneider/taki/internal/library"
)

// cacheVersion changes whenever what is cached changes meaning, which
// discards older caches.
const cacheVersion = 1

// readers is the number of files read at once during a scan.
const readers = 4

// Cover is an embedded front cover, or the cover file next to the tracks.
type Cover struct {
	ID     string `json:"id"` // SHA-256 of the image data
	MIME   string `json:"mime"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Size   int    `json:"size"`
}

// Track is a FLAC file of an album.
type Track struct {
	File     string              `json:"file"` // relative to the library, slash-separated
	Size     int64               `json:"size"`
	ModTime  time.Time           `json:"mtime"`
	Tags     map[string][]string `json:"tags,omitempty"`
	Duration time.Duration       `json:"duration,omitempty"`
	Cover    *Cover              `json:"cover,omitempty"`
	// Error is why the file could not be read; the other fields are then
	// empty.
	Error string `json:"error,omitempty"`
}

// Tag returns the values of the named tag joined with "; ".
func (t Track) Tag(name string) string {
	return strings.Join(t.Tags[name], "; ")
}

// CoverFile is the cover.jpg or cover.png saved next to an album's tracks.
type CoverFile struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mtime"`
	ID      string    `json:"id"` // SHA-256 of the file
}

// Album is a folder holding FLAC files, wherever it is in the library.
type Album struct {
	Path      string     `json:"path"`   // relative to the library, slash-separated
	Tracks    []Track    `json:"tracks"` // by file name
	CoverFile *CoverFile `json:"coverFile,omitempty"`
	// Other are the names of other files in the folder, hidden ones left
	// out.
	Other []string `json:"other,omitempty"`
}

// Folder is a folder of the library without FLAC files and without
// subfolders, such as an album folder emptied by hand.
type Folder struct {
	Path string `json:"path"` // relative to the library, slash-separated
	// Files are the names of the files in it, hidden ones left out.
	Files []string `json:"files,omitempty"`
}

// State is the index and the progress of a scan.
type State struct {
	Albums    []Album   `json:"albums"` // by path; never modified once published
	Folders   []Folder  `json:"folders,omitempty"`
	ScannedAt time.Time `json:"scannedAt"`

	Scanning    bool   `json:"-"`
	Done, Total int    `json:"-"` // files read so far and to read, while scanning
	Err         string `json:"-"` // why the last scan failed
}

// Catalog keeps the index of the library at root.
type Catalog struct {
	root, cachePath string
	trigger         chan struct{}

	mu        sync.Mutex
	state     State
	afterScan func()
}

// AfterScan has f called after every scan that succeeds, in the scanning
// goroutine.
func (c *Catalog) AfterScan(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.afterScan = f
}

// Open loads the cached index, if any, so the library can be browsed
// before the first scan finishes. A cache that cannot be read is ignored:
// the next scan rebuilds it.
func Open(root, cachePath string) *Catalog {
	c := &Catalog{root: root, cachePath: cachePath, trigger: make(chan struct{}, 1)}
	if s, err := loadCache(cachePath); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("library index: ignoring %s: %v", cachePath, err)
		}
	} else {
		c.state = s
	}
	return c
}

func (c *Catalog) Root() string { return c.root }

// State returns the current index and scan progress.
func (c *Catalog) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Album returns the album at path.
func (c *Catalog) Album(p string) (Album, bool) {
	albums := c.State().Albums
	i, ok := slices.BinarySearchFunc(albums, p, func(a Album, p string) int { return strings.Compare(a.Path, p) })
	if !ok {
		return Album{}, false
	}
	return albums[i], true
}

// Path returns the absolute path of a file of an album in the index.
func (c *Catalog) Path(file string) string {
	return filepath.Join(c.root, filepath.FromSlash(file))
}

// Rescan asks for a scan soon, without waiting for it.
func (c *Catalog) Rescan() {
	select {
	case c.trigger <- struct{}{}:
	default: // a scan is already pending
	}
}

// Run scans at once and then whenever Rescan is called, until ctx is
// cancelled.
func (c *Catalog) Run(ctx context.Context) {
	c.Rescan()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.trigger:
			if err := c.scan(ctx); err != nil && ctx.Err() == nil {
				log.Printf("library index: %v", err)
			}
		}
	}
}

// Scan indexes the library now and waits for it; Run does the same in the
// background.
func (c *Catalog) Scan(ctx context.Context) error { return c.scan(ctx) }

func (c *Catalog) scan(ctx context.Context) error {
	start := time.Now()
	c.mu.Lock()
	prev := c.state
	c.state.Scanning, c.state.Done, c.state.Total, c.state.Err = true, 0, 0, ""
	c.mu.Unlock()

	albums, folders, read, err := c.walkAndRead(ctx, prev.Albums)

	c.mu.Lock()
	c.state.Scanning = false
	if err != nil {
		c.state.Err = err.Error()
		c.mu.Unlock()
		return err
	}
	c.state.Albums, c.state.Folders, c.state.ScannedAt = albums, folders, time.Now().UTC()
	s, after := c.state, c.afterScan
	c.mu.Unlock()
	if after != nil {
		after()
	}

	if err := saveCache(c.cachePath, s); err != nil {
		log.Printf("library index: save %s: %v", c.cachePath, err)
	}
	log.Printf("library index: %d albums, read %d changed files in %s", len(albums), read, time.Since(start).Round(time.Millisecond))
	return nil
}

// walkAndRead lists the album folders of the library and reads the files
// that are new or changed since prev. It returns the albums, the folders
// without FLAC files or subfolders, and how many files it read.
func (c *Catalog) walkAndRead(ctx context.Context, prev []Album) ([]Album, []Folder, int, error) {
	known := map[string]Track{}
	knownCovers := map[string]*CoverFile{}
	for _, a := range prev {
		for _, t := range a.Tracks {
			known[t.File] = t
		}
		if a.CoverFile != nil {
			knownCovers[a.Path] = a.CoverFile
		}
	}

	// Albums are folders with FLAC files; each file to read is a job.
	type job struct {
		album, track int
		path         string
	}
	var albums []Album
	var folders []Folder
	var jobs []job
	err := filepath.WalkDir(c.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != c.root && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(c.root, p)
		album := Album{Path: filepath.ToSlash(rel)}
		var coverEntry fs.DirEntry
		subfolders := false
		for _, e := range entries {
			name := e.Name()
			switch {
			case strings.HasPrefix(name, "."):
			case e.IsDir():
				subfolders = true
			case e.Type().IsRegular() && strings.EqualFold(filepath.Ext(name), ".flac"):
				info, err := e.Info()
				if err != nil {
					return err
				}
				file := path.Join(album.Path, name)
				t, ok := known[file]
				if !ok || t.Size != info.Size() || !t.ModTime.Equal(info.ModTime()) {
					t = Track{File: file, Size: info.Size(), ModTime: info.ModTime()}
					jobs = append(jobs, job{len(albums), len(album.Tracks), filepath.Join(p, name)})
				}
				album.Tracks = append(album.Tracks, t)
			case slices.Contains(library.CoverFiles, name) && e.Type().IsRegular():
				coverEntry = e
			default:
				album.Other = append(album.Other, name)
			}
		}
		if len(album.Tracks) == 0 {
			if p != c.root && !subfolders {
				f := Folder{Path: album.Path, Files: album.Other}
				if coverEntry != nil {
					f.Files = append(f.Files, coverEntry.Name())
				}
				slices.Sort(f.Files)
				folders = append(folders, f)
			}
			return nil
		}
		if coverEntry != nil {
			cf, err := c.coverFile(p, album.Path, coverEntry, knownCovers[album.Path])
			if err != nil {
				return err
			}
			album.CoverFile = cf
		}
		albums = append(albums, album)
		return nil
	})
	if err != nil {
		return nil, nil, 0, fmt.Errorf("scan %s: %w", c.root, err)
	}

	c.mu.Lock()
	c.state.Total = len(jobs)
	c.mu.Unlock()

	// Read the changed files with a few workers; each writes only its own
	// track.
	work := make(chan job)
	var wg sync.WaitGroup
	for range readers {
		wg.Go(func() {
			for j := range work {
				t := &albums[j.album].Tracks[j.track]
				readTrack(j.path, t)
				c.mu.Lock()
				c.state.Done++
				c.mu.Unlock()
			}
		})
	}
	for _, j := range jobs {
		if ctx.Err() != nil {
			break
		}
		work <- j
	}
	close(work)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, nil, 0, err
	}
	return albums, folders, len(jobs), nil
}

func readTrack(p string, t *Track) {
	m, err := flac.ReadMetadata(p)
	if err != nil {
		t.Error = err.Error()
		return
	}
	t.Tags, t.Duration = m.Comments, m.Duration
	if pic := m.Cover; pic != nil {
		t.Cover = &Cover{ID: hash(pic.Data), MIME: pic.MIME, Width: pic.Width, Height: pic.Height, Size: len(pic.Data)}
	}
}

// coverFile describes the cover file e in dir, reading it only if it
// changed since known.
func (c *Catalog) coverFile(dir, albumPath string, e fs.DirEntry, known *CoverFile) (*CoverFile, error) {
	info, err := e.Info()
	if err != nil {
		return nil, err
	}
	if known != nil && known.Name == e.Name() && known.Size == info.Size() && known.ModTime.Equal(info.ModTime()) {
		return known, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, e.Name()))
	if err != nil {
		return nil, err
	}
	return &CoverFile{Name: e.Name(), Size: info.Size(), ModTime: info.ModTime(), ID: hash(data)}, nil
}

func hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type cacheFile struct {
	Version int `json:"version"`
	State
}

func loadCache(p string) (State, error) {
	f, err := os.Open(p)
	if err != nil {
		return State{}, err
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return State{}, err
	}
	var cf cacheFile
	if err := json.NewDecoder(zr).Decode(&cf); err != nil {
		return State{}, err
	}
	if cf.Version != cacheVersion {
		return State{}, fmt.Errorf("cache version %d, want %d", cf.Version, cacheVersion)
	}
	return cf.State, nil
}

// saveCache writes the index next to its final name and renames it into
// place, so a crash never leaves half a cache.
func saveCache(p string, s State) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	err = json.NewEncoder(zw).Encode(cacheFile{Version: cacheVersion, State: s})
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, p)
}
