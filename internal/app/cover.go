package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // register decoders for DecodeConfig
	_ "image/png"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"github.com/soerenschneider/taki/internal/flac"
	"github.com/soerenschneider/taki/internal/library"
)

const (
	// MaxCoverBytes caps an uploaded cover. FLAC allows up to 16 MiB per
	// metadata block, but a cover that large is almost certainly a mistake.
	MaxCoverBytes = 10 << 20
	minCoverSide  = 100
)

// Cover is one distinct front cover of an album and the tracks carrying it.
type Cover struct {
	ID            string // SHA-256 of the image data
	MIME          string
	Width, Height int
	Size          int
	Tracks        []TrackInfo
}

// Covers groups the album's tracks by their front cover, most common first.
// Tracks without a cover are returned separately.
func (a *App) Covers(ctx context.Context, albumID string) (covers []Cover, without []TrackInfo, err error) {
	tracks, err := a.Tracks(ctx, albumID)
	if err != nil {
		return nil, nil, err
	}
	return a.coversOf(a.library.Path(""), tracks)
}

// coversOf groups tracks, whose files are relative to root, by their cover.
func (a *App) coversOf(root string, tracks []Track) ([]Cover, []TrackInfo, error) {
	var covers []Cover
	var without []TrackInfo
	index := map[string]int{}
	for _, t := range tracks {
		p, err := flac.FrontCover(filepath.Join(root, filepath.FromSlash(t.File)))
		if err != nil {
			return nil, nil, err
		}
		if p == nil {
			without = append(without, t.Info())
			continue
		}
		id := coverID(p.Data)
		i, ok := index[id]
		if !ok {
			i = len(covers)
			index[id] = i
			covers = append(covers, Cover{ID: id, MIME: p.MIME, Width: p.Width, Height: p.Height, Size: len(p.Data)})
		}
		covers[i].Tracks = append(covers[i].Tracks, t.Info())
	}
	slices.SortStableFunc(covers, func(x, y Cover) int { return len(y.Tracks) - len(x.Tracks) })
	return covers, without, nil
}

func coverID(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (a *App) trackPath(t Track) string {
	return a.library.Path(t.File)
}

// AlbumCoverID returns the ID of the front cover most of the album's tracks
// carry, or "" when none has one. Unlike Covers it reads no tags, so it is
// cheap enough for a list of albums.
func (a *App) AlbumCoverID(albumID string) (string, error) {
	files, err := a.flacFiles(albumID)
	if err != nil {
		return "", err
	}
	best, counts := "", map[string]int{}
	for _, f := range files {
		p, err := flac.FrontCover(f)
		if err != nil {
			return "", err
		}
		if p == nil {
			continue
		}
		id := coverID(p.Data)
		counts[id]++
		if counts[id] > counts[best] {
			best = id
		}
	}
	return best, nil
}

// CoverImage returns the image data of one of the album's covers.
func (a *App) CoverImage(ctx context.Context, albumID, id string) (mime string, data []byte, err error) {
	files, err := a.flacFiles(albumID)
	if err != nil {
		return "", nil, err
	}
	for _, f := range files {
		p, err := flac.FrontCover(f)
		if err != nil {
			return "", nil, err
		}
		if p != nil && coverID(p.Data) == id {
			return p.MIME, p.Data, nil
		}
	}
	return "", nil, errorf(NotFound, "no track of this album has that cover")
}

// UseCover makes one of the album's existing covers the cover of every track.
func (a *App) UseCover(ctx context.Context, albumID, id string) (Cover, error) {
	_, data, err := a.CoverImage(ctx, albumID, id)
	if err != nil {
		return Cover{}, err
	}
	return a.SetCover(ctx, albumID, data)
}

// SetCover makes data, a JPEG or PNG image, the front cover of every track.
// The image is checked by its content, not by a name or declared type.
// Afterwards every file is tested with flac --test and must carry exactly
// this cover.
func (a *App) SetCover(ctx context.Context, albumID string, data []byte) (Cover, error) {
	if _, _, _, err := checkCover(data); err != nil {
		return Cover{}, err
	}
	af, err := a.downloadFiles(albumID)
	if err != nil {
		return Cover{}, err
	}
	return a.setCover(ctx, af, data)
}

// setCover makes data the front cover of every track of the album and
// saves it as the album's cover file; see SetCover.
func (a *App) setCover(ctx context.Context, af albumFiles, data []byte) (Cover, error) {
	mime, w, h, err := checkCover(data)
	if err != nil {
		return Cover{}, err
	}
	// The covers being replaced, for the audit log.
	tracks, err := a.readTracksIn(ctx, af)
	if err != nil {
		return Cover{}, err
	}
	oldCovers, _, err := a.coversOf(af.root, tracks)
	if err != nil {
		return Cover{}, err
	}
	from := make([]string, len(oldCovers))
	for i, c := range oldCovers {
		from[i] = c.ID
	}

	tmp, err := os.CreateTemp("", "taki-cover-*")
	if err != nil {
		return Cover{}, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close() // the write failed already
		return Cover{}, err
	}
	if err := tmp.Close(); err != nil {
		return Cover{}, err
	}

	want := coverID(data)
	cover := Cover{ID: want, MIME: mime, Width: w, Height: h, Size: len(data)}
	var file string
	err = a.writeCover(ctx, af, tmp.Name(), cover)
	if err == nil {
		if file, _, err = saveCoverFileIn(af.dir, data); err != nil {
			err = fmt.Errorf("the cover is set on every track, but saving it as a file failed: %w", err)
		}
	}
	a.record(ctx, af.event("cover.set", map[string]any{
		"from": from, "to": want, "mime": mime, "width": w, "height": h, "size": len(data), "files": len(af.files), "coverFile": file,
	}), err)
	if err != nil {
		log.Printf("album %s: %v", af.name(), err)
		return cover, err
	}
	log.Printf("album %s: set a %dx%d %s cover on %d files", af.name(), w, h, mime, len(af.files))
	return cover, nil
}

// writeCover sets the cover at path on every file, then tests each file and
// checks it carries exactly that cover.
func (a *App) writeCover(ctx context.Context, af albumFiles, path string, cover Cover) error {
	if err := a.tagger.SetCover(ctx, af.files, path, cover.MIME); err != nil {
		return err
	}
	for _, f := range af.files {
		if err := a.tester.Test(ctx, f); err != nil {
			return fmt.Errorf("%s failed verification after setting the cover: %w", af.rel(f), err)
		}
		p, err := flac.FrontCover(f)
		if err != nil {
			return err
		}
		if p == nil || coverID(p.Data) != cover.ID {
			return fmt.Errorf("%s does not carry the new cover after writing it", af.rel(f))
		}
	}
	return nil
}

// saveUniformCover saves the tracks' cover as the album folder's cover file
// if every track of the folder carries the same one. It returns the file's
// name, or "" when the covers differ or are missing, and whether the file
// changed.
func (a *App) saveUniformCover(dir string) (string, bool, error) {
	files, _, err := a.library.Contents(dir)
	if err != nil || len(files) == 0 {
		return "", false, err
	}
	var data []byte
	for i, f := range files {
		p, err := flac.FrontCover(f)
		if err != nil {
			return "", false, err
		}
		if p == nil || i > 0 && !bytes.Equal(p.Data, data) {
			return "", false, nil
		}
		data = p.Data
	}
	return a.saveCoverFile(dir, data)
}

// saveCoverFile writes data, a JPEG or PNG image, to cover.jpg or cover.png
// in the download folder dir; see saveCoverFileIn.
func (a *App) saveCoverFile(dir string, data []byte) (name string, changed bool, err error) {
	return saveCoverFileIn(a.library.Path(dir), data)
}

// saveCoverFileIn writes data, a JPEG or PNG image, to cover.jpg or
// cover.png in folder and removes the other one. An identical file is left
// alone. Other image types are not saved.
func saveCoverFileIn(folder string, data []byte) (name string, changed bool, err error) {
	switch http.DetectContentType(data) {
	case "image/jpeg":
		name = "cover.jpg"
	case "image/png":
		name = "cover.png"
	default:
		return "", false, nil
	}
	path := filepath.Join(folder, name)
	if old, err := os.ReadFile(path); err != nil || !bytes.Equal(old, data) {
		// Hidden, so the folder checks ignore it if it is left behind.
		tmp := filepath.Join(folder, "."+name+".taki-tmp")
		if err := os.WriteFile(tmp, data, 0o644); err != nil {
			return "", false, err
		}
		if err := os.Rename(tmp, path); err != nil {
			_ = os.Remove(tmp)
			return "", false, err
		}
		changed = true
	}
	for _, other := range library.CoverFiles {
		if other == name {
			continue
		}
		switch err := os.Remove(filepath.Join(folder, other)); {
		case err == nil:
			changed = true
		case !errors.Is(err, fs.ErrNotExist):
			return name, changed, err
		}
	}
	return name, changed, nil
}

// checkCover accepts JPEG and PNG images of a sensible size and returns
// their type and dimensions.
func checkCover(data []byte) (mime string, w, h int, err error) {
	if len(data) == 0 {
		return "", 0, 0, errorf(Invalid, "the cover image is empty")
	}
	if len(data) > MaxCoverBytes {
		return "", 0, 0, errorf(Invalid, "the cover image is larger than %d MiB", MaxCoverBytes>>20)
	}
	mime = http.DetectContentType(data)
	if mime != "image/jpeg" && mime != "image/png" {
		return "", 0, 0, errorf(Invalid, "the cover must be a JPEG or PNG image, not %s", mime)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || "image/"+format != mime {
		return "", 0, 0, errorf(Invalid, "the cover image is damaged or not really a %s", mime)
	}
	if cfg.Width < minCoverSide || cfg.Height < minCoverSide {
		return "", 0, 0, errorf(Invalid, "the cover is %dx%d; it must be at least %dx%d", cfg.Width, cfg.Height, minCoverSide, minCoverSide)
	}
	return mime, cfg.Width, cfg.Height, nil
}
