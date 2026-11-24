// Package library tracks which directory of the download dir holds which album.
//
// godeez names album directories "<artist> - <title>" and keeps no record of
// the Deezer ID, so the mapping is stored in <dir>/.taki/albums.json.
package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
)

var ErrUnknownAlbum = errors.New("album has not been downloaded")

// CoverFiles are the names of the cover image taki saves next to an album's
// tracks, one per image type.
var CoverFiles = []string{"cover.jpg", "cover.png"}

// ExtraExtensions are the extensions of files that may sit next to an
// album's tracks besides the cover file: rip logs and checksums.
var ExtraExtensions = []string{".txt", ".log", ".sha256", ".md5", ".accurip"}

// AllowedExtra reports whether a file of this name may sit next to an
// album's tracks: the cover file, or a rip log or checksum file. Extensions
// are matched ignoring case.
func AllowedExtra(name string) bool {
	return slices.Contains(CoverFiles, name) || slices.Contains(ExtraExtensions, strings.ToLower(filepath.Ext(name)))
}

type Album struct {
	ID  string // Deezer album ID
	Dir string // directory name inside the download directory
}

type Library struct {
	dir       string
	indexPath string

	mu     sync.Mutex
	albums map[string]string // Deezer album ID -> directory name
}

func Open(dir string) (*Library, error) {
	l := &Library{
		dir:       dir,
		indexPath: filepath.Join(dir, ".taki", "albums.json"),
		albums:    make(map[string]string),
	}
	data, err := os.ReadFile(l.indexPath)
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read album index: %w", err)
	}
	if err := json.Unmarshal(data, &l.albums); err != nil {
		return nil, fmt.Errorf("parse album index %s: %w", l.indexPath, err)
	}
	return l, nil
}

// Record stores the directory of an album and persists the index.
func (l *Library) Record(albumID, dirName string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.albums[albumID] = dirName
	return l.persist()
}

// Forget removes an album from the index. Its files are left alone.
func (l *Library) Forget(albumID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if _, ok := l.albums[albumID]; !ok {
		return nil
	}
	delete(l.albums, albumID)
	return l.persist()
}

// persist writes the index; l.mu must be held.
func (l *Library) persist() error {
	data, err := json.MarshalIndent(l.albums, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.indexPath), 0o755); err != nil {
		return err
	}
	tmp := l.indexPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, l.indexPath)
}

// Albums returns all recorded albums, sorted by directory name.
func (l *Library) Albums() []Album {
	l.mu.Lock()
	defer l.mu.Unlock()
	albums := make([]Album, 0, len(l.albums))
	for id, dir := range l.albums {
		albums = append(albums, Album{ID: id, Dir: dir})
	}
	sort.Slice(albums, func(i, j int) bool { return albums[i].Dir < albums[j].Dir })
	return albums
}

func (l *Library) Album(albumID string) (Album, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	dir, ok := l.albums[albumID]
	return Album{ID: albumID, Dir: dir}, ok
}

// FLACFiles returns the absolute paths of the album's FLAC files, sorted.
func (l *Library) FLACFiles(albumID string) ([]string, error) {
	l.mu.Lock()
	dirName, ok := l.albums[albumID]
	l.mu.Unlock()
	if !ok {
		return nil, ErrUnknownAlbum
	}

	albumDir := filepath.Join(l.dir, dirName)
	var files []string
	err := filepath.WalkDir(albumDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && strings.EqualFold(filepath.Ext(path), ".flac") {
			files = append(files, path)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrUnknownAlbum
	}
	if err != nil {
		return nil, fmt.Errorf("list album files: %w", err)
	}
	sort.Strings(files)
	return files, nil
}

// Contents lists the files in an album directory, which need not be in the
// index yet, split into FLAC files and everything else. Hidden files such as
// godeez's .part leftovers are ignored, and so are the files AllowedExtra
// accepts directly in the folder, such as the cover file and rip logs; a
// move takes them along. Paths are absolute and sorted.
func (l *Library) Contents(dirName string) (flac, other []string, err error) {
	if !filepath.IsLocal(dirName) || strings.ContainsRune(dirName, filepath.Separator) {
		return nil, nil, fmt.Errorf("invalid album directory %q", dirName)
	}
	root := filepath.Join(l.dir, dirName)
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != root && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		switch {
		case d.IsDir():
		case d.Type().IsRegular() && filepath.Dir(path) == root && AllowedExtra(d.Name()):
		case d.Type().IsRegular() && filepath.Ext(path) == ".flac":
			flac = append(flac, path)
		default:
			other = append(other, path)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list %s: %w", dirName, err)
	}
	sort.Strings(flac)
	sort.Strings(other)
	return flac, other, nil
}

// Path returns the absolute path of an album directory.
func (l *Library) Path(dirName string) string {
	return filepath.Join(l.dir, dirName)
}

// Rel returns path relative to the download directory.
func (l *Library) Rel(path string) string {
	rel, err := filepath.Rel(l.dir, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}
