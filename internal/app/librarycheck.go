package app

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/soerenschneider/taki/internal/catalog"
	"github.com/soerenschneider/taki/internal/collection"
	"github.com/soerenschneider/taki/internal/flac"
	"github.com/soerenschneider/taki/internal/library"
)

// IssueKinds are the kinds of library issues, in the order they are shown.
var IssueKinds = []struct{ Key, Label string }{
	{"unreadable", "Unreadable files"},
	{"layout", "Folder layout"},
	{"missing", "Missing tags"},
	{"differs", "Tags differ between tracks"},
	{"albumartist", "Album artist"},
	{"folder", "Folder doesn't match tags"},
	{"names", "File names"},
	{"cover", "Covers"},
	{"rules", "Name rules"},
	{"spelling", "Spelling variants"},
	{"genres", "Artist in several genres"},
	{"duplicate", "Possible duplicates"},
	{"other", "Other files"},
	{"empty", "Empty folders"},
	{"noflac", "Folders without FLAC"},
	{"replaygain", "ReplayGain"},
}

// LibraryIssue is something to look at in the library, in one album or
// across several.
type LibraryIssue struct {
	Kind    string
	Message string
	// Albums are the paths of the albums concerned, for issues across
	// albums.
	Albums []string
	// Fix names the LibraryFix that resolves the issue without any
	// decisions, if there is one.
	Fix LibraryFix
	// Choices are changes that resolve the issue, of which the user picks
	// one.
	Choices []Choice
	// Folder is the folder of an issue about a folder without albums.
	Folder string
}

// Choice is a change that resolves a library issue: tags to set on every
// track of the album, or for spelling variants across albums, a spelling
// for the name rules.
type Choice struct {
	Label string
	// Tags are set on every track of the album at Album.
	Album string
	Tags  map[string]string
	// Confirm asks before tags are written.
	Confirm string
	// Spelling makes Name the spelling of every genre (Kind "genre") or
	// artist (Kind "artist") that matches it loosely; see UseSpelling.
	Spelling *Spelling
}

type Spelling struct {
	Kind, Name string
}

// tagChoice sets tags on every track of the album.
func tagChoice(label, albumPath string, tags map[string]string) Choice {
	var parts []string
	for _, tag := range slices.Sorted(maps.Keys(tags)) {
		parts = append(parts, fmt.Sprintf("%s “%s”", tagLabel(tag), tags[tag]))
	}
	return Choice{Label: label, Album: albumPath, Tags: tags, Confirm: fmt.Sprintf("Set %s on every track of %s?", strings.Join(parts, " and "), albumPath)}
}

// LibraryAlbum is an album of the library with what the checks found.
type LibraryAlbum struct {
	catalog.Album
	// Genre, Artist and Folder are the parts of the path when the album is
	// at <genre>/<artist>/<folder>, or at <genre>/<artist>/<folder>/<disc>
	// for a disc of an album, such as "cd1"; Disc is then that folder.
	Genre, Artist, Folder, Disc string
	Values                      AlbumValues
	Duration                    time.Duration
	Issues                      []LibraryIssue
	// Renames are the file renames FixNames would make.
	Renames []Rename
	// MoveTo is where FixFolder would move the album.
	MoveTo string
}

// LibraryReport is the checked library.
type LibraryReport struct {
	Root   string
	State  catalog.State
	Albums []LibraryAlbum
	// Issues are those across albums, such as spelling variants.
	Issues []LibraryIssue
}

// LibraryEnabled reports whether a library is configured and indexed.
func (a *App) LibraryEnabled() bool { return a.catalog != nil }

// RescanLibrary asks for the library to be indexed again soon.
func (a *App) RescanLibrary() {
	if a.catalog != nil {
		a.catalog.Rescan()
	}
}

// LibraryReport checks every album of the indexed library. It only reads
// the index; the library itself is not touched.
func (a *App) LibraryReport() (LibraryReport, error) {
	if a.catalog == nil {
		return LibraryReport{}, errorf(Conflict, "no library configured; set libraryDir in the config")
	}
	s := a.catalog.State()
	r := LibraryReport{Root: a.catalog.Root(), State: s}
	rules := a.Rules()
	for _, album := range s.Albums {
		la := checkAlbum(album, rules)
		a.checkReplayGain(&la)
		a.offerFolderFix(&la)
		r.Albums = append(r.Albums, la)
	}
	r.Issues = append(checkAcross(r.Albums), checkFolders(s.Folders)...)
	a.counts.keepLibrary(r)
	return r, nil
}

// LibraryAlbum checks one album of the index.
func (a *App) LibraryAlbum(p string) (LibraryAlbum, error) {
	if a.catalog == nil {
		return LibraryAlbum{}, errorf(Conflict, "no library configured; set libraryDir in the config")
	}
	album, ok := a.catalog.Album(p)
	if !ok {
		return LibraryAlbum{}, errorf(NotFound, "no album at %q in the library index", p)
	}
	la := checkAlbum(album, a.Rules())
	a.checkReplayGain(&la)
	a.offerFolderFix(&la)
	// Issues across albums that concern this one, e.g. a duplicate.
	report, err := a.LibraryReport()
	if err != nil {
		return la, err
	}
	for _, is := range report.Issues {
		if slices.Contains(is.Albums, p) {
			la.Issues = append(la.Issues, is)
		}
	}
	return la, nil
}

// checkReplayGain reports, while ReplayGain is on, an album whose tracks
// lack track or album gain, and offers to add them. An album with
// unreadable files is left alone, as metaflac would fail on them.
func (a *App) checkReplayGain(la *LibraryAlbum) {
	if !a.replayGain || len(la.Tracks) == 0 {
		return
	}
	missing := 0
	for _, t := range la.Tracks {
		if t.Error != "" {
			return
		}
		if t.Tag("REPLAYGAIN_TRACK_GAIN") == "" || t.Tag("REPLAYGAIN_ALBUM_GAIN") == "" {
			missing++
		}
	}
	if missing == 0 {
		return
	}
	msg := "No ReplayGain tags"
	if missing < len(la.Tracks) {
		msg = fmt.Sprintf("No ReplayGain tags on %d of %d tracks", missing, len(la.Tracks))
	}
	la.Issues = append(la.Issues, LibraryIssue{Kind: "replaygain", Message: msg, Fix: FixReplayGain})
}

// offerFolderFix offers to move an album whose folder does not match its
// tags, or that is not filed at <genre>/<artist>/<year> - <album>, to where
// its tags put it, when they do so unambiguously.
func (a *App) offerFolderFix(la *LibraryAlbum) {
	i := slices.IndexFunc(la.Issues, func(is LibraryIssue) bool { return is.Kind == "folder" || is.Kind == "layout" })
	if i < 0 || slices.ContainsFunc(la.Issues, func(is LibraryIssue) bool { return is.Kind == "unreadable" }) || len(la.Values.Tracks) == 0 {
		return
	}
	dest, err := a.discFolderFor(la.Values, la.Path)
	if err != nil {
		return
	}
	la.Issues[i].Fix, la.MoveTo = FixFolder, dest
}

// LibraryCover returns a cover of a library album by its ID: an embedded
// one, read from the first track that carries it, or the cover file.
func (a *App) LibraryCover(albumPath, id string) (mime string, data []byte, err error) {
	if a.catalog == nil {
		return "", nil, errorf(Conflict, "no library configured")
	}
	album, ok := a.catalog.Album(albumPath)
	if !ok {
		return "", nil, errorf(NotFound, "no such album in the library index")
	}
	if cf := album.CoverFile; cf != nil && cf.ID == id {
		data, err := os.ReadFile(a.catalog.Path(path.Join(album.Path, cf.Name)))
		if err != nil {
			return "", nil, err
		}
		if coverID(data) != id {
			return "", nil, errorf(Conflict, "the cover changed since the library was indexed; rescan it")
		}
		return http.DetectContentType(data), data, nil
	}
	for _, t := range album.Tracks {
		if t.Cover == nil || t.Cover.ID != id {
			continue
		}
		p, err := flac.FrontCover(a.catalog.Path(t.File))
		if err != nil {
			return "", nil, err
		}
		if p == nil || coverID(p.Data) != id {
			return "", nil, errorf(Conflict, "the cover changed since the library was indexed; rescan it")
		}
		return p.MIME, p.Data, nil
	}
	return "", nil, errorf(NotFound, "no track of this album has that cover")
}

var albumFolderPattern = regexp.MustCompile(`^([0-9]{4}) - (.+)$`)

// discFolderPattern matches the folder of one disc of an album, such as
// "cd1", "CD 2" or "Disc 1".
var discFolderPattern = regexp.MustCompile(`(?i)^(cd|dis[ck])[ _-]?[0-9]+$`)

// splitDisc splits the path of a disc folder, such as
// "Rock/Artist/2000 - Album/cd1", into the album folder and the disc
// folder. Other paths are returned as they are, with no disc.
func splitDisc(p string) (album, disc string) {
	dir, last := path.Split(p)
	if dir != "" && discFolderPattern.MatchString(last) {
		return strings.TrimSuffix(dir, "/"), last
	}
	return p, ""
}

// checkAlbum runs the per-album checks, the same rules a move into the
// library follows.
func checkAlbum(album catalog.Album, rules Rules) LibraryAlbum {
	la := LibraryAlbum{Album: album}
	issue := func(kind, format string, args ...any) {
		la.Issues = append(la.Issues, LibraryIssue{Kind: kind, Message: fmt.Sprintf(format, args...)})
	}

	albumPath, disc := splitDisc(album.Path)
	parts := strings.Split(albumPath, "/")
	if len(parts) == 3 {
		la.Disc = disc
		la.Genre, la.Artist, la.Folder = parts[0], parts[1], parts[2]
		if !albumFolderPattern.MatchString(la.Folder) {
			issue("layout", "The folder name is not “<year> - <album>”")
		}
	} else {
		issue("layout", "Not at <genre>/<artist>/<year> - <album>, but %d folder(s) deep", len(strings.Split(album.Path, "/")))
	}

	var tracks []Track
	var unreadable []string
	for _, t := range album.Tracks {
		la.Duration += t.Duration
		if t.Error != "" {
			unreadable = append(unreadable, path.Base(t.File))
			continue
		}
		tracks = append(tracks, Track{File: t.File, Tags: t.Tags})
	}
	if len(unreadable) > 0 {
		issue("unreadable", "%s could not be read: %s", plural(len(unreadable), "file"), strings.Join(unreadable, ", "))
	}
	if len(tracks) == 0 {
		return la
	}
	v := valuesOf(tracks)
	la.Values = v

	// Tags every track or the album needs.
	for _, tag := range []string{"TITLE", "TRACKNUMBER"} {
		if n := countFunc(tracks, func(t Track) bool { return t.Tag(tag) == "" }); n > 0 {
			issue("missing", "%s missing on %s", tagLabel(tag), plural(n, "track"))
		}
	}
	for tag, value := range map[string]string{"GENRE": v.Genre, "ALBUM": v.Album, "DATE": v.Date} {
		if value == "" && !slices.Contains(v.NonUniform, tag) {
			issue("missing", "%s is empty", tagLabel(tag))
		}
	}
	if v.AlbumArtist == "" && v.Artist == "" && !slices.Contains(v.NonUniform, "ALBUMARTIST") && !slices.Contains(v.NonUniform, "ARTIST") {
		issue("missing", "Album artist and Artist are both empty")
	}

	// Album-wide tags that differ, with the artist's exceptions.
	for _, tag := range v.NonUniform {
		if tag == "ARTIST" && ArtistMayVary(v.AlbumArtist, v.Artists) {
			continue
		}
		var values []string
		for _, t := range tracks {
			if val := t.Tag(tag); !slices.Contains(values, val) {
				values = append(values, val)
			}
		}
		issue("differs", "%s differs between tracks: %s", tagLabel(tag), quoteAll(values))
		if len(unreadable) == 0 {
			for _, val := range values {
				if val != "" {
					la.Issues[len(la.Issues)-1].Choices = append(la.Issues[len(la.Issues)-1].Choices,
						tagChoice(fmt.Sprintf("Use “%s”", val), album.Path, map[string]string{tag: val}))
				}
			}
		}
	}

	// Tracks of different artists, e.g. with featured ones, and no album
	// artist: players may split the album. Most tracks' artist is proposed;
	// a compilation, without one, is left alone.
	if v.AlbumArtist == "" && !slices.Contains(v.NonUniform, "ALBUMARTIST") && slices.Contains(v.NonUniform, "ARTIST") {
		if name, count, ok := PrimaryArtist(v.Artists); ok {
			issue("albumartist", "No album artist, though the tracks' artists differ; %d of %d tracks are by “%s”", count, len(tracks), name)
			if len(unreadable) == 0 {
				la.Issues[len(la.Issues)-1].Choices = []Choice{
					tagChoice(fmt.Sprintf("Set the album artist to “%s”", name), album.Path, map[string]string{"ALBUMARTIST": name}),
				}
			}
		}
	}

	// The folder against the tags, as a move would name it.
	if la.Folder != "" {
		compare := func(label, value, folder string) {
			name, err := collection.Component(value)
			switch {
			case err != nil || name == folder || collection.SameName(value, folder):
			case collection.Key(name) == collection.Key(folder):
				issue("folder", "%s is “%s” in the tags but “%s” in the folder name", label, value, folder)
			default:
				issue("folder", "%s is “%s” in the tags, but the album is in “%s”", label, value, folder)
			}
		}
		compare("Genre", v.Genre, la.Genre)
		artist := v.AlbumArtist
		if artist == "" {
			if artist = v.Artist; artist == "" {
				artist, _ = MainArtist(v.Artists)
			}
		}
		compare("The artist", artist, la.Artist)
		if m := albumFolderPattern.FindStringSubmatch(la.Folder); m != nil {
			if y := yearPattern.FindStringSubmatch(v.Date); y != nil && y[1] != m[1] {
				issue("folder", "Year is %s in the tags but %s in the folder name", y[1], m[1])
			}
			compare("Album", v.Album, m[2])
		}
	}

	infos := make([]TrackInfo, len(tracks))
	for i, t := range tracks {
		infos[i] = t.Info()
	}
	if renames, err := PlanNames(infos); err != nil {
		issue("names", "%v", err)
	} else if renames = misnamed(renames); len(renames) > 0 {
		issue("names", "%s not named “01 - Artist - Title.flac”, e.g. “%s”", plural(len(renames), "file"), path.Base(renames[0].From))
		// Fixes leave albums with unreadable files alone.
		if len(unreadable) == 0 {
			la.Issues[len(la.Issues)-1].Fix = FixNames
			la.Renames = renames
		}
	}

	// Covers: on every track, the same, and saved as a file.
	var ids []string
	without := 0
	for _, t := range album.Tracks {
		switch {
		case t.Error != "":
		case t.Cover == nil:
			without++
		case !slices.Contains(ids, t.Cover.ID):
			ids = append(ids, t.Cover.ID)
		}
	}
	switch {
	case without == len(tracks):
		issue("cover", "No track has a cover")
	case without > 0:
		issue("cover", "%s without a cover", plural(without, "track"))
	}
	if len(ids) > 1 {
		issue("cover", "The cover differs between tracks (%d different covers)", len(ids))
	}
	if len(ids) == 1 {
		i := slices.IndexFunc(album.Tracks, func(t catalog.Track) bool { return t.Cover != nil })
		if c := album.Tracks[i].Cover; c.Width > 0 && min(c.Width, c.Height) < goodCoverSide {
			issue("cover", "The cover is only %d×%d; %d×%d or more looks sharp on large screens", c.Width, c.Height, goodCoverSide, goodCoverSide)
		}
	}
	switch cf := album.CoverFile; {
	case cf == nil && len(ids) > 0:
		issue("cover", "No cover.jpg or cover.png next to the tracks")
		if len(ids) == 1 && without == 0 && len(unreadable) == 0 {
			la.Issues[len(la.Issues)-1].Fix = FixCoverFile
		}
	case cf != nil && len(ids) == 1 && cf.ID != ids[0]:
		issue("cover", "%s is not the cover embedded in the tracks", cf.Name)
	}

	// Each rule's issue offers all of them at once, e.g. the artist and the
	// album artist together.
	suggestions := rules.suggest(v)
	ruleTags := map[string]string{}
	for _, s := range suggestions {
		maps.Copy(ruleTags, s.Tags)
	}
	label := "Apply the rule"
	if len(suggestions) > 1 {
		label = fmt.Sprintf("Apply all %d rules", len(suggestions))
	}
	for _, s := range suggestions {
		issue("rules", "%s", strings.TrimPrefix(s.Message, "Rule: "))
		if len(unreadable) == 0 {
			la.Issues[len(la.Issues)-1].Choices = []Choice{tagChoice(label, album.Path, ruleTags)}
		}
	}
	var unexpected []string
	for _, name := range album.Other {
		if !library.AllowedExtra(name) {
			unexpected = append(unexpected, name)
		}
	}
	if len(unexpected) > 0 {
		issue("other", "Other files: %s", strings.Join(unexpected, ", "))
	}
	return la
}

// misnamed leaves out the renames of files whose name differs from the
// scheme only in characters other programs replace or leave out, e.g.
// "06 - Counterparts - A Plea- A Promise.flac" for the title "A Plea: A
// Promise": the library check accepts those names, and its fix leaves them
// alone.
func misnamed(renames []Rename) []Rename {
	var out []Rename
	stem := func(p string) string { return strings.TrimSuffix(path.Base(p), path.Ext(p)) }
	for _, r := range renames {
		// The extension's case counts: the scheme asks for ".flac".
		if path.Ext(r.From) != path.Ext(r.To) || !collection.SameName(stem(r.From), stem(r.To)) {
			out = append(out, r)
		}
	}
	return out
}

// checkFolders reports the folders of the library without FLAC files:
// empty ones, which can be removed, and ones holding something else, which
// are for the user to look at.
func checkFolders(folders []catalog.Folder) []LibraryIssue {
	var out []LibraryIssue
	for _, f := range folders {
		if len(f.Files) == 0 {
			out = append(out, LibraryIssue{Kind: "empty", Message: "Empty folder", Folder: f.Path, Fix: FixEmptyFolder})
			continue
		}
		out = append(out, LibraryIssue{Kind: "noflac", Folder: f.Path,
			Message: "No FLAC files, only " + strings.Join(f.Files, ", ")})
	}
	return out
}

// checkAcross finds issues between albums: spellings of one genre or
// artist, artists in several genres and albums that may be duplicates.
func checkAcross(albums []LibraryAlbum) []LibraryIssue {
	var out []LibraryIssue

	// Folder names by their matching key, keeping each spelling's albums.
	type spellings struct {
		names  []string
		albums map[string][]string // by spelling
	}
	group := func(key, name, album string, into map[string]*spellings, order *[]string) {
		g := into[key]
		if g == nil {
			g = &spellings{albums: map[string][]string{}}
			into[key] = g
			*order = append(*order, key)
		}
		if !slices.Contains(g.names, name) {
			g.names = append(g.names, name)
		}
		g.albums[name] = append(g.albums[name], album)
	}
	genres, artists, albumsByKey := map[string]*spellings{}, map[string]*spellings{}, map[string]*spellings{}
	var genreOrder, artistOrder, albumOrder []string
	artistGenres := map[string][]string{} // artist folder → genres
	var artistNames []string
	for _, a := range albums {
		if a.Folder == "" {
			continue
		}
		group(collection.Key(a.Genre), a.Genre, a.Path, genres, &genreOrder)
		group(collection.Key(a.Artist), a.Artist, a.Path, artists, &artistOrder)
		if !slices.Contains(artistGenres[a.Artist], a.Genre) {
			if artistGenres[a.Artist] == nil {
				artistNames = append(artistNames, a.Artist)
			}
			artistGenres[a.Artist] = append(artistGenres[a.Artist], a.Genre)
		}
		title := a.Folder
		if m := albumFolderPattern.FindStringSubmatch(a.Folder); m != nil {
			title = m[2]
		}
		// The discs of an album are one album, not duplicates.
		dir, _ := splitDisc(a.Path)
		group(collection.Key(a.Artist)+"\x00"+collection.Key(title), dir, a.Path, albumsByKey, &albumOrder)
	}

	spelled := func(label, kind string, groups map[string]*spellings, order []string) {
		for _, key := range order {
			g := groups[key]
			if len(g.names) < 2 {
				continue
			}
			var all []string
			for _, n := range g.names {
				all = append(all, g.albums[n]...)
			}
			is := LibraryIssue{Kind: "spelling", Message: fmt.Sprintf("%s folders spelled differently: %s", label, quoteAll(g.names)), Albums: all}
			for _, n := range g.names {
				is.Choices = append(is.Choices, Choice{Label: fmt.Sprintf("Use “%s”", n), Spelling: &Spelling{Kind: kind, Name: n}})
			}
			out = append(out, is)
		}
	}
	spelled("Genre", "genre", genres, genreOrder)
	spelled("Artist", "artist", artists, artistOrder)

	for _, name := range artistNames {
		if gs := artistGenres[name]; len(gs) > 1 {
			var all []string
			for _, a := range albums {
				if a.Artist == name {
					all = append(all, a.Path)
				}
			}
			out = append(out, LibraryIssue{Kind: "genres", Message: fmt.Sprintf("“%s” is filed under %s: one artist, or different artists with the same name?", name, strings.Join(gs, ", ")), Albums: all})
		}
	}

	for _, key := range albumOrder {
		if g := albumsByKey[key]; len(g.names) > 1 {
			var all []string
			for _, n := range g.names {
				all = append(all, g.albums[n]...)
			}
			out = append(out, LibraryIssue{Kind: "duplicate", Message: fmt.Sprintf("The same album may be in the library %d times", len(g.names)), Albums: all})
		}
	}
	return out
}

func countFunc[T any](s []T, f func(T) bool) int {
	n := 0
	for _, v := range s {
		if f(v) {
			n++
		}
	}
	return n
}

func quoteAll(values []string) string {
	q := make([]string, len(values))
	for i, v := range values {
		if v == "" {
			q[i] = "(empty)"
		} else {
			q[i] = "“" + v + "”"
		}
	}
	return strings.Join(q, ", ")
}
