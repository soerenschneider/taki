package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/soerenschneider/taki/internal/library"
)

// Library albums are edited like downloads, from the tags on disk, but only
// while the library check finds an issue with them: an album that is filed
// and tagged correctly is left alone. Edits run one at a time, like fixes,
// and ask for a rescan afterwards.

// errReadOnly refuses changes to the library's albums.
var errReadOnly = errorf(Conflict, "the library is read-only: libraryReadOnly is set in the config")

// LibraryReadOnly reports whether the library's albums are read-only.
func (a *App) LibraryReadOnly() bool { return a.readOnly }

// LibraryTracks reads the tracks of a library album from disk, in disc and
// track order. Track.File is relative to the library.
func (a *App) LibraryTracks(ctx context.Context, albumPath string) ([]Track, error) {
	af, err := a.libraryFiles(albumPath)
	if err != nil {
		return nil, err
	}
	return a.readTracksIn(ctx, af)
}

// UpdateLibraryMetadata sets tags on every track of a library album that
// has issues; see UpdateMetadata.
func (a *App) UpdateLibraryMetadata(ctx context.Context, albumPath string, tags map[string]string) (MetadataResult, error) {
	upper, err := albumTags(tags)
	if err != nil {
		return MetadataResult{}, err
	}
	var res MetadataResult
	err = a.editLibraryAlbum(albumPath, func(af albumFiles) (err error) {
		res, err = a.setAlbumTags(ctx, af, upper)
		return err
	})
	return res, err
}

// UpdateLibraryTracks edits single tracks of a library album that has
// issues; see UpdateTracks.
func (a *App) UpdateLibraryTracks(ctx context.Context, albumPath string, edits map[string]TrackEdit) (TracksResult, error) {
	if len(edits) == 0 {
		return TracksResult{}, errorf(Invalid, "no track changes given")
	}
	var res TracksResult
	err := a.editLibraryAlbum(albumPath, func(af albumFiles) (err error) {
		res, err = a.updateTracks(ctx, af, edits)
		return err
	})
	return res, err
}

// SetLibraryCover makes data, a JPEG or PNG image, the cover of every
// track of a library album that has issues, replacing any cover the tracks
// carry. Like SetCover, it tests every file afterwards and saves the image
// as the cover file, replacing that too.
func (a *App) SetLibraryCover(ctx context.Context, albumPath string, data []byte) (Cover, error) {
	if _, _, _, err := checkCover(data); err != nil {
		return Cover{}, err
	}
	var cover Cover
	err := a.editLibraryAlbum(albumPath, func(af albumFiles) (err error) {
		cover, err = a.setCover(ctx, af, data)
		return err
	})
	return cover, err
}

// UseLibraryCoverFile makes the cover file of a library album the cover of
// every track, unless every track carries it already.
func (a *App) UseLibraryCoverFile(ctx context.Context, albumPath string) (Cover, error) {
	var cover Cover
	err := a.editLibraryAlbum(albumPath, func(af albumFiles) error {
		for _, name := range library.CoverFiles {
			data, err := os.ReadFile(filepath.Join(af.dir, name))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if _, _, _, err := checkCover(data); err != nil {
				return errorf(Invalid, "%s cannot be used: %v", name, err)
			}
			tracks, err := a.readTracksIn(ctx, af)
			if err != nil {
				return err
			}
			covers, without, err := a.coversOf(af.root, tracks)
			if err != nil {
				return err
			}
			if len(covers) == 1 && len(without) == 0 && covers[0].ID == coverID(data) {
				return errorf(Conflict, "every track carries %s already; rescan the library", name)
			}
			cover, err = a.setCover(ctx, af, data)
			return err
		}
		return errorf(Conflict, "the album has no cover file any more; rescan the library")
	})
	return cover, err
}

// editLibraryAlbum runs edit on the files of a library album, refusing
// albums without issues, and asks for a rescan afterwards.
func (a *App) editLibraryAlbum(albumPath string, edit func(albumFiles) error) error {
	if a.catalog == nil {
		return errorf(Conflict, "no library configured; set libraryDir in the config")
	}
	if a.readOnly {
		return errReadOnly
	}
	la, err := a.LibraryAlbum(albumPath)
	if err != nil {
		return err
	}
	if len(la.Issues) == 0 {
		return errorf(Conflict, "the album has no issues, so it is left alone; rescan the library if it changed")
	}

	a.fixing.Lock()
	defer a.fixing.Unlock()
	af, err := a.libraryFiles(albumPath)
	if err != nil {
		return err
	}
	err = edit(af)
	// Even a failed edit may have changed files.
	a.RescanLibrary()
	return err
}

// libraryFiles returns the FLAC files of an album folder of the index, as
// they are on disk now.
func (a *App) libraryFiles(albumPath string) (albumFiles, error) {
	if a.catalog == nil {
		return albumFiles{}, errorf(Conflict, "no library configured; set libraryDir in the config")
	}
	album, ok := a.catalog.Album(albumPath)
	if !ok {
		return albumFiles{}, errorf(NotFound, "no album at %q in the library index", albumPath)
	}
	af := albumFiles{root: a.catalog.Root(), dir: a.catalog.Path(album.Path), library: album.Path}
	entries, err := os.ReadDir(af.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return albumFiles{}, errorf(Conflict, "the album folder is gone; rescan the library")
	}
	if err != nil {
		return albumFiles{}, err
	}
	for _, e := range entries {
		// The tracks as the index finds them.
		name := e.Name()
		if strings.HasPrefix(name, ".") || !e.Type().IsRegular() || !strings.EqualFold(filepath.Ext(name), ".flac") {
			continue
		}
		af.files = append(af.files, filepath.Join(af.dir, name))
	}
	if len(af.files) == 0 {
		return albumFiles{}, errorf(Conflict, "the album folder has no FLAC files any more; rescan the library")
	}
	return af, nil
}
