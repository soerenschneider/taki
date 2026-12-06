package app

import (
	"bytes"
	"context"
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

	"github.com/soerenschneider/taki/internal/audit"
	"github.com/soerenschneider/taki/internal/catalog"
	"github.com/soerenschneider/taki/internal/collection"
	"github.com/soerenschneider/taki/internal/flac"
	"github.com/soerenschneider/taki/internal/library"
)

// LibraryFix is a change to a library album that resolves an issue without
// any decisions. Fixes rename or move files or add a file; of the tracks'
// tags, only FixReplayGain writes its own.
type LibraryFix string

const (
	// FixNames renames the tracks to the PlanNames scheme.
	FixNames LibraryFix = "names"
	// FixCoverFile saves the cover every track carries as cover.jpg or
	// cover.png.
	FixCoverFile LibraryFix = "cover-file"
	// FixFolder moves the album folder to where its tags put it, as a
	// move into the library would.
	FixFolder LibraryFix = "folder"
	// FixEmptyFolder removes an empty folder, and the folders it leaves
	// empty; see FixLibraryKind.
	FixEmptyFolder LibraryFix = "empty-folder"
	// FixReplayGain computes and writes the ReplayGain tags of every
	// track, as a move into the library does.
	FixReplayGain LibraryFix = "replaygain"
)

// FixResult says what a fix did.
type FixResult struct {
	Message string
	// Path is the album's path afterwards, which a folder fix changes.
	Path string
}

// libraryTrack is a track of a library album as read from disk for a fix.
type libraryTrack struct {
	Track
	cover []byte // the front cover's image data; nil when there is none
}

// FixLibraryAlbum applies a fix to an album of the library. Rather than
// trusting the index, it reads the album folder again and refuses when the
// folder changed since it was indexed, when a track cannot be read, or when
// the fix no longer applies. Fixes run one at a time. It returns a summary
// for the user.
func (a *App) FixLibraryAlbum(ctx context.Context, albumPath string, fix LibraryFix) (FixResult, error) {
	if a.catalog == nil {
		return FixResult{}, errorf(Conflict, "no library configured; set libraryDir in the config")
	}
	if a.readOnly {
		return FixResult{}, errReadOnly
	}
	if fix != FixNames && fix != FixCoverFile && fix != FixFolder && fix != FixReplayGain {
		return FixResult{}, errorf(Invalid, "unknown fix %q", fix)
	}
	album, ok := a.catalog.Album(albumPath)
	if !ok {
		return FixResult{}, errorf(NotFound, "no album at %q in the library index", albumPath)
	}

	a.fixing.Lock()
	defer a.fixing.Unlock()
	tracks, err := a.readLibraryAlbum(album)
	if err != nil {
		return FixResult{}, err
	}
	res := FixResult{Path: album.Path}
	switch fix {
	case FixNames:
		res.Message, err = a.fixNames(ctx, album, tracks)
	case FixCoverFile:
		res.Message, err = a.fixCoverFile(ctx, album, tracks)
	case FixFolder:
		res, err = a.fixFolder(ctx, album, tracks)
	case FixReplayGain:
		res.Message, err = a.fixReplayGain(ctx, album, tracks)
	}
	if err != nil {
		if KindOf(err) == Internal {
			log.Printf("library album %s: %v", album.Path, err)
		}
		return FixResult{}, err
	}
	log.Printf("library album %s: %s", album.Path, res.Message)
	a.RescanLibrary()
	return res, nil
}

// readLibraryAlbum reads the tracks of an album folder, refusing unless
// they are exactly the files of the index, unchanged.
func (a *App) readLibraryAlbum(album catalog.Album) ([]libraryTrack, error) {
	stale := errorf(Conflict, "the album folder changed since the library was indexed; rescan it first")
	indexed := make(map[string]catalog.Track, len(album.Tracks))
	for _, t := range album.Tracks {
		indexed[path.Base(t.File)] = t
	}

	dir := a.catalog.Path(album.Path)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, stale
	}
	if err != nil {
		return nil, err
	}
	var tracks []libraryTrack
	for _, e := range entries {
		// The tracks as the index finds them.
		name := e.Name()
		if strings.HasPrefix(name, ".") || !e.Type().IsRegular() || !strings.EqualFold(filepath.Ext(name), ".flac") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		t, ok := indexed[name]
		if !ok || t.Size != info.Size() || !t.ModTime.Equal(info.ModTime()) {
			return nil, stale
		}
		m, err := flac.ReadMetadata(filepath.Join(dir, name))
		if err != nil {
			return nil, errorf(Conflict, "%s cannot be read, so the album is left alone: %v", name, err)
		}
		lt := libraryTrack{Track: Track{File: t.File, Tags: m.Comments}}
		if m.Cover != nil {
			lt.cover = m.Cover.Data
		}
		tracks = append(tracks, lt)
	}
	if len(tracks) != len(album.Tracks) {
		return nil, stale
	}
	return tracks, nil
}

// fixNames renames the album's tracks to the PlanNames scheme.
func (a *App) fixNames(ctx context.Context, album catalog.Album, tracks []libraryTrack) (string, error) {
	infos := make([]TrackInfo, len(tracks))
	for i, t := range tracks {
		infos[i] = t.Info()
	}
	renames, err := PlanNames(infos)
	if err != nil {
		return "", errorf(Invalid, "the files cannot be named from their tags: %v", err)
	}
	if renames = misnamed(renames); len(renames) == 0 {
		return "", errorf(Conflict, "the files are named correctly already; rescan the library")
	}
	err = renameIn(a.catalog.Root(), renames)
	a.record(ctx, audit.Event{Action: "library.renamed", Album: album.Path, Data: map[string]any{"renames": renames}}, err)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Renamed %s.", plural(len(renames), "file")), nil
}

// fixCoverFile saves the cover every track carries as the album's cover
// file. It never replaces a cover file: one that differs from the tracks'
// cover may well be the better image.
func (a *App) fixCoverFile(ctx context.Context, album catalog.Album, tracks []libraryTrack) (string, error) {
	dir := a.catalog.Path(album.Path)
	for _, name := range library.CoverFiles {
		_, err := os.Lstat(filepath.Join(dir, name))
		if err == nil {
			return "", errorf(Conflict, "the album has a %s already; rescan the library", name)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	var data []byte
	for i, t := range tracks {
		switch {
		case t.cover == nil:
			return "", errorf(Conflict, "%s has no cover", path.Base(t.File))
		case i > 0 && !bytes.Equal(t.cover, data):
			return "", errorf(Conflict, "the tracks' covers differ")
		}
		data = t.cover
	}
	name, _, err := saveCoverFileIn(dir, data)
	if err == nil && name == "" {
		return "", errorf(Conflict, "the tracks' cover is neither a JPEG nor a PNG image")
	}
	a.record(ctx, audit.Event{Action: "library.cover-saved", Album: album.Path, Data: map[string]any{"coverFile": name, "size": len(data)}}, err)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Saved the tracks' cover as %s.", name), nil
}

// fixFolder moves the album folder to where its tags put it. Folders left
// empty, such as the old artist folder, are removed.
func (a *App) fixFolder(ctx context.Context, album catalog.Album, tracks []libraryTrack) (FixResult, error) {
	plain := make([]Track, len(tracks))
	for i, t := range tracks {
		plain[i] = t.Track
	}
	dest, err := a.discFolderFor(valuesOf(plain), album.Path)
	if err != nil {
		return FixResult{}, err
	}
	err = a.moveLibraryFolder(album.Path, dest)
	a.record(ctx, audit.Event{Action: "library.moved", Album: dest, Data: map[string]any{"from": album.Path, "to": dest}}, err)
	if err != nil {
		return FixResult{}, err
	}
	return FixResult{Message: "Moved to " + dest + ".", Path: dest}, nil
}

// folderFor is where tags with these values put a library album now at
// current: the destination a move into the library would choose, by the
// same rules. It refuses while the tags leave that open, e.g. a genre
// spelled differently from its folder, and when the album is there
// already or another folder is in the way.
func (a *App) folderFor(v AlbumValues, current string) (string, error) {
	if a.collection == nil {
		return "", errorf(Conflict, "no library configured; set libraryDir in the config")
	}
	// The folder alone: no file names or covers.
	v.Tracks, v.Covers, v.TracksWithoutCover = nil, 0, 0
	p, err := a.Place(v)
	if err != nil {
		return "", err
	}
	if len(p.Problems) > 0 {
		return "", errorf(Conflict, "the tags do not say where the album belongs: %s", strings.Join(p.Problems, "; "))
	}
	dest := filepath.ToSlash(p.Destination)
	if dest == current {
		return "", errorf(Conflict, "the album is where its tags put it already; rescan the library")
	}
	return dest, nil
}

// discFolderFor is folderFor for a folder that may be one disc of an
// album, such as ".../2000 - Album/cd1": the disc keeps its folder inside
// the album folder its tags put it in.
func (a *App) discFolderFor(v AlbumValues, current string) (string, error) {
	albumPath, disc := splitDisc(current)
	dest, err := a.folderFor(v, albumPath)
	if err != nil {
		return "", err
	}
	return path.Join(dest, disc), nil
}

// moveLibraryFolder moves an album folder within the library and removes
// the folders it leaves empty.
func (a *App) moveLibraryFolder(from, to string) error {
	if _, err := a.collection.Move(a.catalog.Path(from), filepath.FromSlash(to)); err != nil {
		if errors.Is(err, collection.ErrExists) {
			return errorf(Conflict, "%s exists already in the library", to)
		}
		return err
	}
	removeEmptyFolders(a.catalog.Root(), filepath.Dir(a.catalog.Path(from)))
	return nil
}

// removeEmptyFolders removes dir and its parents up to root while they are
// empty, or hold nothing but the .DS_Store files macOS leaves behind.
func removeEmptyFolders(root, dir string) {
	for dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.Name() != ".DS_Store" {
				return
			}
		}
		if len(entries) > 0 {
			_ = os.Remove(filepath.Join(dir, ".DS_Store")) // if this fails, so does removing dir
		}
		if os.Remove(dir) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

// FixPlan is a one-click fix of one album: a LibraryFix, or for the name
// rules, the tags to set.
type FixPlan struct {
	Album string
	Fix   LibraryFix
	Tags  map[string]string
}

// choiceFixKinds are the issue kinds whose first choice fixes them with one
// click: the tags the name rules give, and the album artist most tracks
// are by.
var choiceFixKinds = []string{"rules", "albumartist"}

// Fixable lists the one-click fixes for the issues of one kind across the
// library, at most one per album: file names, cover files, folders
// ("folder" and "layout") and the name rules ("rules").
func (r LibraryReport) Fixable(kind string) []FixPlan {
	var out []FixPlan
	for _, is := range r.Issues {
		if is.Kind == kind && is.Fix != "" && is.Folder != "" {
			out = append(out, FixPlan{Album: is.Folder, Fix: is.Fix})
		}
	}
	for _, la := range r.Albums {
		for _, is := range la.Issues {
			if is.Kind != kind {
				continue
			}
			if is.Fix != "" {
				out = append(out, FixPlan{Album: la.Path, Fix: is.Fix})
				break
			}
			if slices.Contains(choiceFixKinds, kind) && len(is.Choices) > 0 && is.Choices[0].Tags != nil {
				out = append(out, FixPlan{Album: la.Path, Tags: is.Choices[0].Tags})
				break
			}
		}
	}
	return out
}

// FixAllResult says what FixLibraryKind did.
type FixAllResult struct {
	Fixed  []string // the albums fixed, by their path before
	Failed []string // "<path>: <why>"
}

// FixLibraryKind applies the one-click fix of every album with an issue of
// this kind, one album at a time, each as FixLibraryAlbum or, for the name
// rules, UpdateLibraryMetadata would. An album that fails is reported and
// the others are still fixed. StartFixAll does the same in the background.
func (a *App) FixLibraryKind(ctx context.Context, kind string) (FixAllResult, error) {
	plans, err := a.fixAllPlans(kind)
	if err != nil {
		return FixAllResult{}, err
	}
	var res FixAllResult
	a.fixPlans(ctx, plans, nil, func(album string, err error) {
		if err != nil {
			res.Failed = append(res.Failed, album+": "+err.Error())
		} else {
			res.Fixed = append(res.Fixed, album)
		}
	})
	log.Printf("library: fixed %s issues of %d albums, %d failed", kind, len(res.Fixed), len(res.Failed))
	return res, ctx.Err()
}

// fixAllPlans are the fixes of every album with an issue of the kind.
func (a *App) fixAllPlans(kind string) ([]FixPlan, error) {
	if a.catalog == nil {
		return nil, errorf(Conflict, "no library configured; set libraryDir in the config")
	}
	if a.readOnly {
		return nil, errReadOnly
	}
	report, err := a.LibraryReport()
	if err != nil {
		return nil, err
	}
	plans := report.Fixable(kind)
	if len(plans) == 0 {
		return nil, errorf(Conflict, "no %s issue can be fixed with one click; rescan the library", kind)
	}
	return plans, nil
}

// fixPlans applies plans in turn, until ctx ends, telling start and done
// about each.
func (a *App) fixPlans(ctx context.Context, plans []FixPlan, start func(album string), done func(album string, err error)) {
	for _, p := range plans {
		if ctx.Err() != nil {
			return
		}
		if start != nil {
			start(p.Album)
		}
		var err error
		switch {
		case p.Fix == FixEmptyFolder:
			err = a.removeEmptyFolder(ctx, p.Album)
		case p.Tags != nil:
			_, err = a.UpdateLibraryMetadata(ctx, p.Album, p.Tags)
		default:
			_, err = a.FixLibraryAlbum(ctx, p.Album, p.Fix)
		}
		done(p.Album, err)
	}
}

// FixAllRun is a "fix all" running in the background, or the last one.
type FixAllRun struct {
	Kind        string
	Running     bool
	Total, Done int
	// Current is the album being fixed while running.
	Current               string
	Fixed, Failed         []string // Failed as "<path>: <why>"
	StartedAt, FinishedAt time.Time
}

// fixAllState is the latest FixAllRun.
type fixAllState struct {
	mu  sync.Mutex
	run *FixAllRun
}

// StartFixAll fixes every album with an issue of the kind in the
// background, as FixLibraryKind does, so that slow fixes, such as
// ReplayGain for a whole library, outlive the request that started them.
// Its changes are recorded as made by whoever started it. One runs at a
// time; FixAllStatus tells how far it is.
func (a *App) StartFixAll(ctx context.Context, kind string) (FixAllRun, error) {
	a.fixAll.mu.Lock()
	defer a.fixAll.mu.Unlock()
	if r := a.fixAll.run; r != nil && r.Running {
		return FixAllRun{}, errorf(Conflict, "the %s issues are being fixed; wait until that is done", r.Kind)
	}
	plans, err := a.fixAllPlans(kind)
	if err != nil {
		return FixAllRun{}, err
	}
	run := &FixAllRun{Kind: kind, Running: true, Total: len(plans), StartedAt: time.Now()}
	a.fixAll.run = run

	life := a.ctx
	if life == nil {
		life = context.Background()
	}
	bg := audit.WithActor(life, audit.ActorOf(ctx))
	go func() {
		a.fixPlans(bg, plans, func(album string) {
			a.fixAll.mu.Lock()
			run.Current = album
			a.fixAll.mu.Unlock()
		}, func(album string, err error) {
			a.fixAll.mu.Lock()
			defer a.fixAll.mu.Unlock()
			run.Done++
			if err != nil {
				run.Failed = append(run.Failed, album+": "+err.Error())
			} else {
				run.Fixed = append(run.Fixed, album)
			}
		})
		a.fixAll.mu.Lock()
		run.Running, run.Current, run.FinishedAt = false, "", time.Now()
		fixed, failed := len(run.Fixed), len(run.Failed)
		a.fixAll.mu.Unlock()
		log.Printf("library: fixed %s issues of %d albums, %d failed", kind, fixed, failed)
		a.RescanLibrary()
	}()
	return run.snapshot(), nil
}

// FixAllStatus returns the running or latest "fix all", if any.
func (a *App) FixAllStatus() (FixAllRun, bool) {
	a.fixAll.mu.Lock()
	defer a.fixAll.mu.Unlock()
	if a.fixAll.run == nil {
		return FixAllRun{}, false
	}
	return a.fixAll.run.snapshot(), true
}

// snapshot copies the run; the fixAll lock is held.
func (r *FixAllRun) snapshot() FixAllRun {
	c := *r
	c.Fixed, c.Failed = slices.Clone(r.Fixed), slices.Clone(r.Failed)
	return c
}

// removeEmptyFolder removes an empty folder of the index, after checking on
// disk that it holds nothing but a .DS_Store, and the folders it leaves
// empty.
func (a *App) removeEmptyFolder(ctx context.Context, folder string) error {
	if !filepath.IsLocal(filepath.FromSlash(folder)) {
		return errorf(Invalid, "invalid folder %q", folder)
	}
	if !slices.ContainsFunc(a.catalog.State().Folders, func(f catalog.Folder) bool { return f.Path == folder && len(f.Files) == 0 }) {
		return errorf(Conflict, "%s is not an empty folder of the index; rescan the library", folder)
	}
	a.fixing.Lock()
	defer a.fixing.Unlock()
	defer a.RescanLibrary()
	dir := a.catalog.Path(folder)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return errorf(Conflict, "%s cannot be read; rescan the library: %v", folder, err)
	}
	for _, e := range entries {
		if e.Name() != ".DS_Store" {
			return errorf(Conflict, "%s is not empty any more; rescan the library", folder)
		}
	}
	removeEmptyFolders(a.catalog.Root(), dir)
	if _, err = os.Stat(dir); err == nil {
		err = errorf(Internal, "%s could not be removed", folder)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	a.record(ctx, audit.Event{Action: "library.folder-removed", Data: map[string]string{"folder": folder}}, err)
	return err
}

// fixReplayGain writes the ReplayGain tags of every track of a library
// album, track and album gain, and tests every file afterwards.
func (a *App) fixReplayGain(ctx context.Context, album catalog.Album, tracks []libraryTrack) (string, error) {
	files := make([]string, len(tracks))
	for i, t := range tracks {
		files[i] = a.catalog.Path(t.File)
	}
	err := a.tagger.AddReplayGain(ctx, files)
	if err == nil {
		for _, f := range files {
			if err = a.tester.Test(ctx, f); err != nil {
				err = fmt.Errorf("%s failed verification after adding ReplayGain: %w", filepath.Base(f), err)
				break
			}
		}
	}
	a.record(ctx, audit.Event{Action: "library.replaygain", Album: album.Path, Data: map[string]int{"tracks": len(files)}}, err)
	if err != nil {
		return "", errorf(Conflict, "%v", err)
	}
	return "Added ReplayGain to " + plural(len(files), "track") + ".", nil
}
