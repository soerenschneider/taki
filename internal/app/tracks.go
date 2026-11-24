package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/soerenschneider/taki/internal/collection"
)

var trackNumberPattern = regexp.MustCompile(`^[1-9][0-9]{0,3}$`)

// TrackInfo is what a track's file name is made of.
type TrackInfo struct {
	File   string // relative to the download directory
	Artist string // ALBUMARTIST, or the track's ARTIST when there is none
	Title  string
	Number int // 0 when missing
	Disc   int // 0 when missing
}

func (t Track) Info() TrackInfo {
	return TrackInfo{File: t.File, Artist: t.fileArtist(), Title: t.Tag("TITLE"), Number: t.number("TRACKNUMBER"), Disc: t.number("DISCNUMBER")}
}

// fileArtist is the artist in the track's file name: the album artist, so
// featured artists stay out of the names and a compilation's are named
// alike, or the track's own artist when the album has none.
func (t Track) fileArtist() string {
	return fileArtist(t.Tag("ALBUMARTIST"), t.Tag("ARTIST"))
}

func fileArtist(albumArtist, artist string) string {
	if albumArtist = strings.TrimSpace(albumArtist); albumArtist != "" {
		return albumArtist
	}
	return strings.TrimSpace(artist)
}

// Rename is a planned or performed file rename, relative to the download
// directory.
type Rename struct {
	From, To string
}

// PlanNames works out the file names of an album's tracks:
//
//	01 - Artist - Title.flac        single disc
//	2-01 - Artist - Title.flac      multi disc
//
// Numbers are padded to two digits, or more for albums of 100+ tracks. It
// refuses missing or duplicate track numbers and names that would clash,
// compared case-insensitively since macOS file systems are. It returns only
// the files whose name changes.
func PlanNames(tracks []TrackInfo) ([]Rename, error) {
	multiDisc := slices.ContainsFunc(tracks, func(t TrackInfo) bool { return t.Disc != tracks[0].Disc })
	width := 2
	for _, t := range tracks {
		width = max(width, len(strconv.Itoa(t.Number)))
	}

	type slot struct{ disc, number int }
	byNumber := map[slot]string{}
	byName := map[string]string{}
	var renames []Rename
	for _, t := range tracks {
		if t.Number == 0 {
			return nil, errorf(Invalid, "%s has no track number", path.Base(t.File))
		}
		s := slot{t.Disc, t.Number}
		if other, dup := byNumber[s]; dup {
			where := ""
			if multiDisc {
				where = fmt.Sprintf(" on disc %d", t.Disc)
			}
			return nil, errorf(Invalid, "track number %d is used twice%s: %q and %q", t.Number, where, other, t.Title)
		}
		byNumber[s] = t.Title

		title, err := collection.Component(t.Title)
		if err != nil {
			return nil, errorf(Invalid, "title of track %d %v", t.Number, err)
		}
		artist, err := collection.Component(t.Artist)
		if err != nil {
			return nil, errorf(Invalid, "artist of track %d %v", t.Number, err)
		}
		prefix := fmt.Sprintf("%0*d", width, t.Number)
		if multiDisc {
			prefix = fmt.Sprintf("%d-%s", t.Disc, prefix)
		}
		// File names are at most 255 bytes. The title keeps at least half
		// of what is left for the two.
		room := 255 - len(prefix) - 2*len(" - ") - len(".flac")
		artist = truncate(artist, room-min(len(title), room/2))
		title = truncate(title, room-len(artist))
		name := prefix + " - " + artist + " - " + title + ".flac"

		key := strings.ToLower(name)
		if other, dup := byName[key]; dup {
			return nil, errorf(Invalid, "two tracks would both be named %q (%s and %s)", name, other, path.Base(t.File))
		}
		byName[key] = path.Base(t.File)

		if to := path.Join(path.Dir(t.File), name); to != t.File {
			renames = append(renames, Rename{From: t.File, To: to})
		}
	}
	slices.SortFunc(renames, func(a, b Rename) int { return cmp.Compare(a.To, b.To) })
	return renames, nil
}

// truncate shortens s to at most n bytes without splitting a character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimRight(s[:n], " .")
}

// renameFiles performs renames inside the download directory; see
// renameIn.
func (a *App) renameFiles(renames []Rename) error {
	return renameIn(a.library.Path(""), renames)
}

// renameIn performs renames relative to root in two steps, first to hidden
// temporary names and then to the final ones, so that swapping two tracks'
// numbers cannot overwrite a file. A final name taken by a file outside the
// plan is refused, and on any failure the files are put back where they
// were.
func renameIn(root string, renames []Rename) error {
	if len(renames) == 0 {
		return nil
	}
	abs := func(rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
	moving := map[string]bool{}
	for _, r := range renames {
		moving[strings.ToLower(r.From)] = true
	}
	for _, r := range renames {
		if _, err := os.Lstat(abs(r.To)); err == nil && !moving[strings.ToLower(r.To)] {
			return errorf(Conflict, "cannot rename to %s: a file with that name exists", r.To)
		}
	}

	tmp := make([]string, len(renames))
	var done []int // renames that reached their temporary name
	rollback := func(final int) {
		for i := final - 1; i >= 0; i-- {
			_ = os.Rename(abs(renames[i].To), abs(tmp[i]))
		}
		for _, i := range slices.Backward(done) {
			_ = os.Rename(abs(tmp[i]), abs(renames[i].From))
		}
	}
	for i, r := range renames {
		tmp[i] = path.Join(path.Dir(r.From), fmt.Sprintf(".taki-rename-%d.flac", i))
		if err := os.Rename(abs(r.From), abs(tmp[i])); err != nil {
			rollback(0)
			return fmt.Errorf("rename %s: %w", r.From, err)
		}
		done = append(done, i)
	}
	for i, r := range renames {
		if err := os.Rename(abs(tmp[i]), abs(r.To)); err != nil {
			rollback(i)
			return fmt.Errorf("rename %s: %w", r.From, err)
		}
	}
	return nil
}

// TrackEdit changes a single track. Nil fields are left alone.
type TrackEdit struct {
	Title  *string
	Number *string // a positive integer
	// Artist sets the track's ARTIST, e.g. with a featured artist; empty
	// removes it.
	Artist *string
}

type TracksResult struct {
	Written []string // files whose tags were written, by their old name
	Renamed []Rename
}

// UpdateTracks sets titles, track numbers and artists of individual tracks, keyed by
// File as returned by Tracks, and then renames every file of the album to
// the PlanNames scheme. Everything is checked before anything is written.
func (a *App) UpdateTracks(ctx context.Context, albumID string, edits map[string]TrackEdit) (TracksResult, error) {
	if len(edits) == 0 {
		return TracksResult{}, errorf(Invalid, "no track changes given")
	}
	af, err := a.downloadFiles(albumID)
	if err != nil {
		return TracksResult{}, err
	}
	return a.updateTracks(ctx, af, edits)
}

// updateTracks applies track edits to the album's files; see UpdateTracks.
func (a *App) updateTracks(ctx context.Context, af albumFiles, edits map[string]TrackEdit) (TracksResult, error) {
	tracks, err := a.readTracksIn(ctx, af)
	if err != nil {
		return TracksResult{}, err
	}

	infos := make([]TrackInfo, len(tracks))
	index := make(map[string]int, len(tracks))
	for i, t := range tracks {
		infos[i] = t.Info()
		index[t.File] = i
	}
	writes := map[string]map[string]string{}
	for file, e := range edits {
		i, ok := index[file]
		if !ok {
			return TracksResult{}, errorf(Invalid, "%q is not a FLAC file of this album", file)
		}
		tags := map[string]string{}
		if e.Title != nil {
			title := strings.TrimSpace(*e.Title)
			if title == "" {
				return TracksResult{}, errorf(Invalid, "title of %q must not be empty", file)
			}
			tags["TITLE"], infos[i].Title = title, title
		}
		if e.Artist != nil {
			infos[i].Artist = fileArtist(tracks[i].Tag("ALBUMARTIST"), *e.Artist)
		}
		if e.Number != nil {
			number := strings.TrimSpace(*e.Number)
			if !trackNumberPattern.MatchString(number) {
				return TracksResult{}, errorf(Invalid, "track number of %q must be a whole number from 1 to 9999", file)
			}
			n, _ := strconv.Atoi(number)
			tags["TRACKNUMBER"], infos[i].Number = number, n
		}
		if e.Artist != nil {
			tags["ARTIST"] = strings.TrimSpace(*e.Artist)
		}
		if len(tags) > 0 {
			writes[file] = tags
		}
	}
	renames, err := PlanNames(infos)
	if err != nil {
		return TracksResult{}, err
	}
	renames = af.planned(renames)

	res, err := a.writeTracks(ctx, af, writes, renames)
	a.record(ctx, af.event("tracks.set", map[string]any{
		"changes": tagChanges(tracks, writes), "renames": res.Renamed,
	}), err)
	if err != nil {
		log.Printf("album %s: %v", af.name(), err)
	}
	return res, err
}

// writeTracks writes the tags of each file and then renames the files.
func (a *App) writeTracks(ctx context.Context, af albumFiles, writes map[string]map[string]string, renames []Rename) (TracksResult, error) {
	var res TracksResult
	for _, file := range slices.Sorted(maps.Keys(writes)) {
		if err := a.tagger.SetTags(ctx, []string{af.path(file)}, writes[file]); err != nil {
			return res, err
		}
		res.Written = append(res.Written, file)
	}
	if err := renameIn(af.root, renames); err != nil {
		var appErr *Error
		if errors.As(err, &appErr) {
			return res, err
		}
		return res, fmt.Errorf("tags written, but renaming the files failed: %w", err)
	}
	res.Renamed = renames
	return res, nil
}
