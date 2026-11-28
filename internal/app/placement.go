package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/soerenschneider/taki/internal/audit"
	"github.com/soerenschneider/taki/internal/collection"
)

var yearPattern = regexp.MustCompile(`^([0-9]{4})`)

// AlbumValues are the tags an album's place in the collection is derived
// from. NonUniform lists the tags that differ between tracks; their values
// here are empty.
type AlbumValues struct {
	Genre, AlbumArtist, Artist, Date, Album string
	NonUniform                              []string
	Tracks                                  []TrackInfo // for the file names
	// Artists are the tracks' ARTIST values when they differ; see
	// ArtistMayVary.
	Artists []string

	// Covers is the number of distinct front covers, and TracksWithoutCover
	// the number of tracks that have none. Checked only when Tracks is set.
	Covers, TracksWithoutCover int
}

// Suggestion is a proposed tag change, e.g. to match the spelling of an
// existing folder. Tags maps tag names to new values for the whole album.
type Suggestion struct {
	Message string
	Tags    map[string]string
	// Alternative marks a choice rather than a fix, e.g. the genre the
	// artist is already filed under.
	Alternative bool
	// Rule marks a change proposed by the name rules.
	Rule bool
	// Filing is set when the suggestion is a genre the artist is already
	// filed under.
	Filing *Filing
}

// Filing is an artist folder elsewhere in the collection. When there are
// several, they may be different artists that share a name, so the user
// picks; the albums in each help tell them apart.
type Filing struct {
	Genre, Artist string
	Albums        []string
}

// Placement is where an album would go in the collection.
type Placement struct {
	Genre, Artist, Year, Album string
	ArtistTag                  string // ALBUMARTIST, or ARTIST when that is empty
	Destination                string // relative to the collection; empty while there are problems
	// Problems block the move. Spelling variants of existing folders are
	// problems: on a case-insensitive file system "metal" and "Metal" are the
	// same folder, and elsewhere they would split one genre in two.
	Problems []string
	// Suggestions fix problems or point at alternatives, e.g. the genre
	// the artist is already filed under.
	Suggestions []Suggestion
	Notes       []string // informational, e.g. a new genre folder

	// GenreExists and ArtistExists say whether those folders exist.
	GenreExists, ArtistExists bool
	// SimilarArtists are artists of the genre with a name close to the
	// album's, e.g. "Orbit Culture" for "Orbit Cultre".
	SimilarArtists []string
	// ArtistAlbums are the album folders already in the artist's folder.
	ArtistAlbums []string
	// Renames are the file renames the move will make.
	Renames []Rename

	artistIsAlbumArtist bool // ARTIST equals ALBUMARTIST, so fixes set both
}

// ArtistFix returns the tags that change the album's artist to name: the
// tag the artist folder comes from, and ARTIST too where it held the same
// name, so the two do not drift apart.
func (p Placement) ArtistFix(name string) map[string]string {
	tags := map[string]string{p.ArtistTag: name}
	if p.artistIsAlbumArtist {
		tags["ARTIST"] = name
	}
	return tags
}

// FixAll merges the suggestions that fix spelling problems; suggestions for
// a different genre are choices, not fixes, and are left out.
func (p Placement) FixAll() map[string]string {
	tags := map[string]string{}
	for _, s := range p.Suggestions {
		if !s.Alternative {
			for k, v := range s.Tags {
				tags[k] = v
			}
		}
	}
	return tags
}

// LibraryGenres lists the collection's genres and their artists.
func (a *App) LibraryGenres() ([]collection.Genre, error) {
	if a.collection == nil {
		return nil, errorf(Conflict, "no library configured; set libraryDir in the config")
	}
	return a.collection.Genres()
}

// LibraryRoot is the collection's folder, or "" when none is configured.
func (a *App) LibraryRoot() string {
	if a.collection == nil {
		return ""
	}
	return a.collection.Root()
}

// SavedValues reads the placement tags from the album's files.
func (a *App) SavedValues(ctx context.Context, albumID string) (AlbumValues, error) {
	tracks, err := a.Tracks(ctx, albumID)
	if err != nil {
		return AlbumValues{}, err
	}
	v := valuesOf(tracks)
	if err := a.countCovers(&v, tracks); err != nil {
		return AlbumValues{}, err
	}
	return v, nil
}

// countCovers fills in the cover counts of v.
func (a *App) countCovers(v *AlbumValues, tracks []Track) error {
	covers, without, err := a.coversOf(a.library.Path(""), tracks)
	if err != nil {
		return err
	}
	v.Covers, v.TracksWithoutCover = len(covers), len(without)
	return nil
}

func valuesOf(tracks []Track) AlbumValues {
	var v AlbumValues
	for _, t := range tracks {
		v.Tracks = append(v.Tracks, t.Info())
	}
	for tag, dst := range map[string]*string{"GENRE": &v.Genre, "ALBUMARTIST": &v.AlbumArtist, "ARTIST": &v.Artist, "DATE": &v.Date, "ALBUM": &v.Album} {
		value := tracks[0].Tag(tag)
		if slices.ContainsFunc(tracks, func(t Track) bool { return t.Tag(tag) != value }) {
			v.NonUniform = append(v.NonUniform, tag)
			continue
		}
		*dst = value
	}
	if slices.Contains(v.NonUniform, "ARTIST") {
		for _, t := range tracks {
			v.Artists = append(v.Artists, t.Tag("ARTIST"))
		}
	}
	slices.Sort(v.NonUniform)
	return v
}

// MainArtist returns the artist all values name first, leaving out featured
// artists and further values of a multi-valued tag: "Bonobo" for "Bonobo",
// "Bonobo feat. Andreya Triana" and "Bonobo (ft. Szjerdene)". ok is false
// when the values name different main artists.
func MainArtist(values []string) (main string, ok bool) {
	for i, v := range values {
		v, _, _ = strings.Cut(v, "; ") // how Track.Tag joins multiple values
		if loc := featPattern.FindStringIndex(v); loc != nil {
			v = v[:loc[0]]
		}
		v = strings.TrimRight(strings.TrimSpace(v), " ([")
		if v == "" || i > 0 && v != main {
			return "", false
		}
		main = v
	}
	return main, main != ""
}

// PrimaryArtist returns the artist most of an album's tracks are by,
// counting each track by its main artist, as MainArtist names it, so that
// "Bonobo feat. Andreya Triana" counts as Bonobo. ok is false unless one
// artist has more than half of the tracks, as on a compilation; count is
// that artist's number of tracks.
func PrimaryArtist(artists []string) (name string, count int, ok bool) {
	counts := map[string]int{}
	var order []string // the first seen first, for a stable answer
	for _, a := range artists {
		main, ok := MainArtist([]string{a})
		if !ok {
			continue
		}
		if counts[main] == 0 {
			order = append(order, main)
		}
		counts[main]++
	}
	for _, main := range order {
		if counts[main] > count {
			name, count = main, counts[main]
		}
	}
	return name, count, count*2 > len(artists)
}

// ArtistMayVary reports whether ARTIST may differ between tracks without
// blocking a move: when an album artist is set, as on compilations, or when
// the values differ only by featured artists. albumArtist is "" when the
// album artist is empty or itself differs.
func ArtistMayVary(albumArtist string, artists []string) bool {
	if albumArtist != "" {
		return true
	}
	_, ok := MainArtist(artists)
	return ok
}

// Place works out where an album with these tags would go.
func (a *App) Place(v AlbumValues) (Placement, error) {
	genres, err := a.LibraryGenres()
	if err != nil {
		return Placement{}, err
	}
	var p Placement
	problem := func(format string, args ...any) { p.Problems = append(p.Problems, fmt.Sprintf(format, args...)) }
	p.Suggestions = a.Rules().suggest(v)

	artistVaries := slices.Contains(v.NonUniform, "ARTIST")
	for _, tag := range v.NonUniform {
		switch {
		case tag != "ARTIST":
			problem("%s differs between tracks", tagLabel(tag))
		case !ArtistMayVary(v.AlbumArtist, v.Artists):
			problem("Artist differs between tracks by more than featured artists; set an Album artist")
		}
	}

	// Genre: an existing folder, a spelling variant of one, or a new one.
	var genre *collection.Genre
	if name, err := collection.Component(v.Genre); err != nil {
		if !slices.Contains(v.NonUniform, "GENRE") {
			problem("Genre %v", err)
		}
	} else {
		p.Genre = name
		// A folder named from the same tag under other rules, e.g. with
		// accents, is the genre's folder; see collection.SameName.
		if i := slices.IndexFunc(genres, func(g collection.Genre) bool { return g.Name == name || collection.SameName(g.Name, name) }); i >= 0 {
			genre = &genres[i]
			p.Genre = genre.Name
			p.GenreExists = true
		} else if i := slices.IndexFunc(genres, func(g collection.Genre) bool { return collection.Key(g.Name) == collection.Key(name) }); i >= 0 {
			genre = &genres[i]
			problem("Genre “%s” is spelled “%s” in the library", v.Genre, genre.Name)
			p.Suggestions = append(p.Suggestions, Suggestion{
				Message: fmt.Sprintf("Use the library's spelling “%s”", genre.Name),
				Tags:    map[string]string{"GENRE": genre.Name},
			})
		} else {
			p.Notes = append(p.Notes, fmt.Sprintf("“%s” is a new genre; its folder will be created.", name))
		}
	}

	// Artist: the album artist, or the artist when there is none. An artist
	// that differs only by featured artists gives its main artist, and
	// fixes go to the album artist, so the featured artists are kept.
	artistValue, artistTag := v.AlbumArtist, "ALBUMARTIST"
	if artistValue == "" && !slices.Contains(v.NonUniform, "ALBUMARTIST") {
		if !artistVaries {
			artistValue, artistTag = v.Artist, "ARTIST"
		} else if main, ok := MainArtist(v.Artists); ok {
			artistValue = main
			p.Suggestions = append(p.Suggestions, Suggestion{
				Message: fmt.Sprintf("Set Album artist to “%s”, so players group the tracks with featured artists", main),
				Tags:    map[string]string{"ALBUMARTIST": main},
			})
		}
	}
	p.ArtistTag = artistTag
	p.artistIsAlbumArtist = artistTag == "ALBUMARTIST" && !artistVaries && v.Artist == v.AlbumArtist
	artistFix := p.ArtistFix
	if name, err := collection.Component(artistValue); err != nil {
		if !slices.Contains(v.NonUniform, artistTag) && !artistVaries {
			problem("Album artist and Artist are both empty")
		}
	} else {
		p.Artist = name
		key := collection.Key(name)
		match := func(g collection.Genre, exact bool) string {
			for _, a := range g.Artists {
				if a == name || collection.SameName(a, name) || !exact && collection.Key(a) == key {
					return a
				}
			}
			return ""
		}

		switch {
		case genre != nil && match(*genre, true) != "":
			name = match(*genre, true) // the folder's own spelling
			p.Artist = name
			p.ArtistExists = p.GenreExists
			p.Notes = append(p.Notes, fmt.Sprintf("“%s” already has a folder under %s.", name, genre.Name))
			if p.ArtistExists {
				p.ArtistAlbums, _ = a.collection.Albums(genre.Name, name)
			}
		case genre != nil && match(*genre, false) != "":
			existing := match(*genre, false)
			problem("Artist “%s” is spelled “%s” in %s", name, existing, genre.Name)
			p.Suggestions = append(p.Suggestions, Suggestion{
				Message: fmt.Sprintf("Use the library's spelling “%s”", existing),
				Tags:    artistFix(existing),
			})
		default:
			var elsewhere []string
			var filings []Suggestion
			for _, g := range genres {
				if genre != nil && g.Name == genre.Name {
					continue
				}
				if existing := match(g, false); existing != "" {
					elsewhere = append(elsewhere, g.Name)
					tags := map[string]string{"GENRE": g.Name}
					if existing != name {
						for k, v := range artistFix(existing) {
							tags[k] = v
						}
					}
					albums, _ := a.collection.Albums(g.Name, existing)
					filings = append(filings, Suggestion{
						Message:     fmt.Sprintf("Filed under %s as “%s”: use that genre", g.Name, existing),
						Tags:        tags,
						Alternative: true,
						Filing:      &Filing{Genre: g.Name, Artist: existing, Albums: albums},
					})
				}
			}
			// Without a genre, the artist's one folder is the fix. Several
			// may be different artists of the same name, so they stay
			// choices.
			if len(filings) == 1 && p.Genre == "" && !slices.Contains(v.NonUniform, "GENRE") {
				filings[0].Alternative = false
			}
			p.Suggestions = append(p.Suggestions, filings...)
			if genre != nil {
				p.SimilarArtists = similar(name, genre.Artists)
			}
			if p.Genre != "" {
				msg := fmt.Sprintf("“%s” is new in %s; its folder will be created.", name, p.Genre)
				if len(elsewhere) > 0 {
					msg = fmt.Sprintf("“%s” is not in %s yet, but is filed under %s.", name, p.Genre, strings.Join(elsewhere, ", "))
				}
				p.Notes = append(p.Notes, msg)
			}
		}
	}

	if m := yearPattern.FindStringSubmatch(v.Date); m != nil {
		p.Year = m[1]
	} else if !slices.Contains(v.NonUniform, "DATE") {
		problem("Year must start with four digits, e.g. 2024 or 2024-03-01")
	}
	if name, err := collection.Component(v.Album); err != nil {
		if !slices.Contains(v.NonUniform, "ALBUM") {
			problem("Album %v", err)
		}
	} else {
		p.Album = name
	}

	if len(v.Tracks) > 0 {
		switch {
		case v.TracksWithoutCover == len(v.Tracks):
			problem("The album has no cover")
		case v.TracksWithoutCover == 1:
			problem("1 track has no cover")
		case v.TracksWithoutCover > 1:
			problem("%d tracks have no cover", v.TracksWithoutCover)
		}
		if v.Covers > 1 {
			problem("The cover differs between tracks (%d different covers)", v.Covers)
		}

		renames, err := PlanNames(v.Tracks)
		if err != nil {
			problem("%v", err)
		}
		p.Renames = renames
	}

	if len(p.Problems) == 0 {
		rel := filepath.Join(p.Genre, p.Artist, p.Year+" - "+p.Album)
		if a.collection.Exists(rel) {
			problem("%s already exists in the library", rel)
		} else {
			p.Destination = rel
		}
	}
	return p, nil
}

// similar returns up to five names whose matching key is within a small
// edit distance of name's, closest first.
func similar(name string, names []string) []string {
	key := collection.Key(name)
	type scored struct {
		name string
		d    int
	}
	var hits []scored
	for _, n := range names {
		k := collection.Key(n)
		limit := max(1, min(len(key), len(k))/4)
		if d := levenshtein(key, k); d <= limit || len(key) >= 4 && (strings.Contains(k, key) || strings.Contains(key, k)) {
			hits = append(hits, scored{n, d})
		}
	}
	slices.SortStableFunc(hits, func(a, b scored) int { return a.d - b.d })
	var out []string
	for i := 0; i < len(hits) && i < 5; i++ {
		out = append(out, hits[i].name)
	}
	return out
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(rb)]
}

func tagLabel(tag string) string {
	switch tag {
	case "ALBUMARTIST":
		return "Album artist"
	case "DATE":
		return "Year"
	}
	return strings.ToUpper(tag[:1]) + strings.ToLower(tag[1:])
}

// MoveToLibrary moves a downloaded album into the collection, placed by its
// saved tags. Every file is tested with flac --test first. Afterwards the
// album is no longer part of taki's downloads.
func (a *App) MoveToLibrary(ctx context.Context, albumID string) (string, error) {
	if a.collection == nil {
		return "", errorf(Conflict, "no library configured; set libraryDir in the config")
	}
	album, err := a.Album(albumID)
	if err != nil {
		return "", err
	}
	if !a.startMove(albumID) {
		return "", errorf(Conflict, "album is being downloaded or moved")
	}
	defer a.endMove(albumID)

	// The album is marked as moving, which the public readers refuse.
	files, err := a.albumFLACFiles(albumID)
	if err != nil {
		return "", err
	}
	tracks, err := a.readTracks(ctx, files)
	if err != nil {
		return "", err
	}
	values := valuesOf(tracks)
	if err := a.countCovers(&values, tracks); err != nil {
		return "", err
	}
	p, err := a.Place(values)
	if err != nil {
		return "", err
	}
	if len(p.Problems) > 0 {
		return "", errorf(Invalid, "cannot move: %s", strings.Join(p.Problems, "; "))
	}

	files, other, err := a.library.Contents(album.Dir)
	if err != nil {
		return "", err
	}
	if len(files) != len(tracks) {
		return "", errorf(Conflict, "album folder changed while preparing the move; try again")
	}
	if len(other) > 0 {
		return "", errorf(Conflict, "album folder holds files that are not FLAC: %s", a.library.Rel(other[0]))
	}
	// Before the test, which then covers the written tags too.
	replayGain := a.addReplayGain(ctx, albumID, files, tracks)
	for _, f := range files {
		if err := a.tester.Test(ctx, f); err != nil {
			return "", errorf(Conflict, "%s failed verification, not moving: %v", a.library.Rel(f), err)
		}
	}

	// File names follow the tags in the library; renaming first, inside the
	// download folder, keeps the move itself a plain folder move.
	// The placement checked that every track has the same cover; the file
	// goes along into the library, also for albums downloaded before taki
	// saved one.
	coverFile, _, err := a.saveUniformCover(album.Dir)
	if err != nil {
		return "", fmt.Errorf("save cover file: %w", err)
	}
	event := audit.Event{Action: "album.moved", AlbumID: albumID, Album: album.Dir,
		Data: map[string]any{"from": album.Dir, "to": p.Destination, "renames": p.Renames, "coverFile": coverFile, "replayGain": replayGain}}
	if err := a.renameFiles(p.Renames); err != nil {
		a.record(ctx, event, err)
		return "", err
	}

	dest, err := a.collection.Move(a.library.Path(album.Dir), p.Destination)
	a.record(ctx, event, err)
	if errors.Is(err, collection.ErrExists) {
		return "", errorf(Conflict, "%v", err)
	}
	if err != nil {
		return "", fmt.Errorf("move album: %w", err)
	}
	// The album's jobs keep where it went, as it leaves the downloads.
	a.mu.Lock()
	for _, j := range a.jobs {
		if j.AlbumID == albumID {
			j.MovedTo = p.Destination
		}
	}
	a.mu.Unlock()
	a.saveJobs()
	if err := a.library.Forget(albumID); err != nil {
		log.Printf("album %s moved to %s, but removing it from the download index failed: %v", albumID, dest, err)
	}
	log.Printf("moved album %s to %s", albumID, dest)
	a.RescanLibrary()
	return p.Destination, nil
}

// addReplayGain writes the ReplayGain tags of an album about to be moved,
// unless its tracks have them already, and says what it did: "added",
// "present", "" when ReplayGain is off, or why it failed. A failure does
// not stop the move: loudness is no reason to keep an album out of the
// library.
func (a *App) addReplayGain(ctx context.Context, albumID string, files []string, tracks []Track) string {
	if !a.replayGain {
		return ""
	}
	missing := func(t Track) bool {
		return t.Tag("REPLAYGAIN_TRACK_GAIN") == "" || t.Tag("REPLAYGAIN_ALBUM_GAIN") == ""
	}
	if !slices.ContainsFunc(tracks, missing) {
		return "present"
	}
	if err := a.tagger.AddReplayGain(ctx, files); err != nil {
		log.Printf("album %s: ReplayGain left out: %v", albumID, err)
		return "failed: " + err.Error()
	}
	return "added"
}

// startMove marks an album as being moved unless it is downloading or
// already moving.
func (a *App) startMove(albumID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.moving[albumID] {
		return false
	}
	for _, job := range a.jobs {
		if job.AlbumID == albumID && job.Active() {
			return false
		}
	}
	a.moving[albumID] = true
	return true
}

func (a *App) endMove(albumID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.moving, albumID)
}
