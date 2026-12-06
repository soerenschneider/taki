package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/soerenschneider/taki/internal/app"
	"github.com/soerenschneider/taki/internal/catalog"
	"github.com/soerenschneider/taki/internal/collection"
)

// acrossKinds are the issue kinds found between albums rather than in one.
var acrossKinds = []string{"spelling", "genres", "duplicate", "empty", "noflac"}

type libraryView struct {
	Enabled bool
	// ReadOnly hides every change to the library's albums; see
	// libraryReadOnly in the config.
	ReadOnly bool
	Root     string
	Status   libraryStatus
	Kinds    []libraryKind
	Kind     string // the selected issue kind; "any" for every album with issues
	// KindLabels names the issue kinds.
	KindLabels map[string]string
	// FixAll offers to fix every album with an issue of the selected kind,
	// unless FixRun, a fix of all of a kind, is running.
	FixAll *fixAllOffer
	FixRun *fixRunView
	// ArtistHits are the artists a search matches, shown above the albums.
	ArtistHits []artistHit
	Query      string
	Error      string

	Albums, Tracks, WithIssues int
	Artists, GenreCount        int
	Duration                   time.Duration

	// Without a filter, the whole library is shown by artist or by album
	// (View), one genre or all (GenreChips), with the albums taki added
	// last above it.
	View       string
	ViewURLs   map[string]string // by view, keeping the genre
	GenreChips []libraryKind
	Recent     []albumCard

	// Exactly one of these is filled, by the filter.
	Genres  []genreGroup       // no filter: the whole library by genre
	Matches []libraryMatch     // a per-album kind, "any" or a search
	Across  []app.LibraryIssue // a kind found between albums
}

// artistHit is an artist of the library that a search matches.
type artistHit struct {
	Name   string
	Albums int
	Genres []string
	Art    albumCard // an album of the artist, for its cover
}

// artistHits are the library's artists whose name contains the search,
// matched like the albums, ignoring case, accents and punctuation.
func artistHits(albums []app.LibraryAlbum, query string) []artistHit {
	var out []artistHit
	index := map[string]int{}
	for _, a := range albums {
		key := collection.Key(a.Artist)
		if a.Folder == "" || key == "" || !strings.Contains(key, query) {
			continue
		}
		i, ok := index[key]
		if !ok {
			i = len(out)
			index[key] = i
			out = append(out, artistHit{Name: a.Artist, Art: cardOf(a)})
		}
		h := &out[i]
		h.Albums++
		if !slices.Contains(h.Genres, a.Genre) {
			h.Genres = append(h.Genres, a.Genre)
		}
		if h.Art.Cover == "" {
			h.Art = cardOf(a)
		}
	}
	// Names that start with the search first.
	slices.SortStableFunc(out, func(x, y artistHit) int {
		xs, ys := strings.HasPrefix(collection.Key(x.Name), query), strings.HasPrefix(collection.Key(y.Name), query)
		switch {
		case xs && !ys:
			return -1
		case ys && !xs:
			return 1
		}
		return strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
	})
	return out
}

type fixAllOffer struct {
	Kind, Label, Confirm string
	Count                int
}

// fixAllLabels say what fixing every album with an issue of a kind does.
var fixAllLabels = map[string]struct{ Button, Confirm string }{
	"empty":       {"Remove %s", "Remove %s? Folders they leave empty are removed too; a folder with anything in it is left alone."},
	"names":       {"Rename the files of %s", "Rename the files of %s to “01 - Artist - Title.flac”? Only the file names change."},
	"cover":       {"Save the cover as a file for %s", "Save the tracks' cover as cover.jpg or cover.png for %s? The tracks are not touched."},
	"folder":      {"Move the folders of %s", "Move the folders of %s to where their tags put them? Folders left empty are removed."},
	"layout":      {"Move the folders of %s", "Move the folders of %s to where their tags put them? Folders left empty are removed."},
	"rules":       {"Apply the name rules to %s", "Apply the name rules to the tags of %s?"},
	"albumartist": {"Set the album artist of %s", "Set the album artist of %s to the artist most of its tracks are by? File names follow the album artist, so files named after a featured artist are renamed."},
	"replaygain":  {"Add ReplayGain to %s", "Compute and write ReplayGain tags for every track of %s? Each album takes a few seconds; it runs in the background, and you can leave the page."},
}

type libraryKind struct {
	Key, Label, URL string
	Count           int
	Selected        bool
}

type genreGroup struct {
	Name            string
	Artists, Issues int
	Albums          []albumCard
	// ArtistCards are the group's artists, for the view by artist; Loose
	// are its albums outside an artist folder, which it shows as albums.
	ArtistCards []artistCard
	Loose       []albumCard
}

// albumCard is an album as the library pages show it: its cover, or a
// placeholder colored from its name, and its name split into its parts.
type albumCard struct {
	Path                       string
	Genre, Artist, Title, Year string
	Cover                      string // URL; empty when there is none
	Initial                    string // for the placeholder
	Hue                        int    // of the placeholder, 0-359
	Tracks                     int
	Duration                   time.Duration
	Issues                     int
	Added                      time.Time // when taki moved it in, for the recently added
}

type libraryMatch struct {
	Album  albumCard
	Issues []app.LibraryIssue
}

// yearFolder splits an album folder named "<year> - <album>".
var yearFolder = regexp.MustCompile(`^([0-9]{4}) - (.+)$`)

// cardOf describes an album for the library pages.
func cardOf(a app.LibraryAlbum) albumCard {
	c := albumCard{Path: a.Path, Genre: a.Genre, Artist: a.Artist, Title: a.Folder, Tracks: len(a.Tracks), Duration: a.Duration, Issues: len(a.Issues)}
	if a.Folder == "" {
		c.Title = path.Base(a.Path)
		if dir := path.Dir(a.Path); dir != "." {
			c.Artist = dir
		}
	}
	if m := yearFolder.FindStringSubmatch(c.Title); m != nil {
		c.Year, c.Title = m[1], m[2]
	}
	if a.Disc != "" {
		c.Title += " (" + a.Disc + ")"
	}
	c.Cover = coverURL(a)
	c.Initial, c.Hue = initialAndHue(c.Title, c.Artist)
	return c
}

// mainCover returns the ID of the cover most of the album's tracks carry.
func mainCover(a app.LibraryAlbum) string {
	covers := map[string]int{}
	main := ""
	for _, t := range a.Tracks {
		if t.Cover != nil {
			covers[t.Cover.ID]++
			if covers[t.Cover.ID] > covers[main] {
				main = t.Cover.ID
			}
		}
	}
	return main
}

// coverURL is the album's main embedded cover, or its cover file.
func coverURL(a app.LibraryAlbum) string {
	id := mainCover(a)
	if id == "" && a.CoverFile != nil {
		id = a.CoverFile.ID
	}
	if id == "" {
		return ""
	}
	return "/ui/library/cover?" + url.Values{"path": {a.Path}, "id": {id}}.Encode()
}

type libraryStatus struct {
	Scanning    bool
	Done, Total int
	ScannedAt   time.Time
	Err         string
	Watch       bool // the page polls until the scan ends
	// Next is the page to go to when the scan ends, e.g. an album's new
	// address after its folder moved; empty reloads the page.
	Next string
}

func (u *UI) libraryStatus() libraryStatus {
	r, _ := u.app.LibraryReport()
	s := r.State
	return libraryStatus{Scanning: s.Scanning, Done: s.Done, Total: s.Total, ScannedAt: s.ScannedAt, Err: s.Err}
}

func (u *UI) library(w http.ResponseWriter, r *http.Request) {
	v := libraryView{Enabled: u.app.LibraryEnabled(), Kind: r.URL.Query().Get("kind"), Query: strings.TrimSpace(r.URL.Query().Get("q")), KindLabels: kindLabels(), ReadOnly: u.app.LibraryReadOnly()}
	if !v.Enabled {
		u.render(w, http.StatusOK, "library", v)
		return
	}
	report, err := u.app.LibraryReport()
	if err != nil {
		v.Error = err.Error()
		u.render(w, http.StatusOK, "library", v)
		return
	}
	v.Root = report.Root
	v.Status = u.libraryStatus()
	v.Albums = len(report.Albums)

	link := func(kind string) string {
		p := url.Values{}
		if kind != "" {
			p.Set("kind", kind)
		}
		if v.Query != "" {
			p.Set("q", v.Query)
		}
		if len(p) == 0 {
			return "/ui/library"
		}
		return "/ui/library?" + p.Encode()
	}
	count := report.IssueCounts()
	artists, genres := map[string]bool{}, map[string]bool{}
	for _, a := range report.Albums {
		v.Tracks += len(a.Tracks)
		v.Duration += a.Duration
		if a.Folder != "" {
			artists[a.Genre+"/"+a.Artist], genres[a.Genre] = true, true
		}
		if len(a.Issues) > 0 {
			v.WithIssues++
		}
	}
	v.Artists, v.GenreCount = len(artists), len(genres)
	v.Kinds = append(v.Kinds, libraryKind{Key: "any", Label: "All issues", URL: link("any"), Count: v.WithIssues + len(report.Issues), Selected: v.Kind == "any"})
	for _, k := range app.IssueKinds {
		if count[k.Key] > 0 {
			v.Kinds = append(v.Kinds, libraryKind{Key: k.Key, Label: k.Label, URL: link(k.Key), Count: count[k.Key], Selected: v.Kind == k.Key})
		}
	}

	query := collection.Key(v.Query)
	matchesQuery := func(p string) bool { return query == "" || strings.Contains(collection.Key(p), query) }
	if run, ok := u.app.FixAllStatus(); ok && run.Running {
		v.FixRun = &fixRunView{Run: run, Label: v.KindLabels[run.Kind]}
	} else if l, ok := fixAllLabels[v.Kind]; ok && !v.ReadOnly && query == "" {
		if n := len(report.Fixable(v.Kind)); n > 0 {
			albums := plural(n, "album")
			if v.Kind == "empty" {
				albums = plural(n, "empty folder")
			}
			v.FixAll = &fixAllOffer{Kind: v.Kind, Count: n, Label: fmt.Sprintf(l.Button, albums), Confirm: fmt.Sprintf(l.Confirm, albums)}
		}
	}
	switch {
	case slices.Contains(acrossKinds, v.Kind):
		for _, is := range report.Issues {
			if is.Kind == v.Kind && issueMatches(is, matchesQuery) {
				v.Across = append(v.Across, u.offered(is))
			}
		}
	case v.Kind != "" || query != "":
		if query != "" && v.Kind == "" {
			v.ArtistHits = artistHits(report.Albums, query)
		}
		for _, a := range report.Albums {
			if !matchesQuery(a.Path) {
				continue
			}
			var issues []app.LibraryIssue
			for _, is := range a.Issues {
				if v.Kind == "" || v.Kind == "any" || is.Kind == v.Kind {
					issues = append(issues, is)
				}
			}
			if v.Kind != "" && len(issues) == 0 {
				continue
			}
			v.Matches = append(v.Matches, libraryMatch{Album: cardOf(a), Issues: issues})
		}
		if v.Kind == "any" {
			for _, is := range report.Issues {
				if issueMatches(is, matchesQuery) {
					v.Across = append(v.Across, u.offered(is))
				}
			}
		}
	default:
		u.browse(w, r, &v, report.Albums)
	}
	u.render(w, http.StatusOK, "library", v)
}

// issueMatches reports whether an issue across albums concerns an album, or
// a folder, that matches the search.
func issueMatches(is app.LibraryIssue, matches func(string) bool) bool {
	return slices.ContainsFunc(is.Albums, matches) || is.Folder != "" && matches(is.Folder)
}

// libraryStatusFragment is polled while a scan runs. When the scan the page
// was waiting for ends, the page reloads to show the new index.
func (u *UI) libraryStatusFragment(w http.ResponseWriter, r *http.Request) {
	s := u.libraryStatus()
	next := r.URL.Query().Get("next")
	if !strings.HasPrefix(next, "/ui/library") {
		next = "" // only ever a page of the library
	}
	if r.URL.Query().Get("watch") != "" && !s.Scanning {
		if next != "" {
			w.Header().Set("HX-Redirect", u.base+next)
		} else {
			w.Header().Set("HX-Refresh", "true")
		}
	}
	s.Watch, s.Next = s.Scanning, next
	u.render(w, http.StatusOK, "library-status", s)
}

func (u *UI) rescanLibrary(w http.ResponseWriter, r *http.Request) {
	u.app.RescanLibrary()
	s := u.libraryStatus()
	s.Scanning, s.Watch = true, true // it starts in a moment
	u.render(w, http.StatusOK, "library-status", s)
}

// fixLibraryAlbum applies a fix to a library album. The page reloads once
// the rescan that follows has indexed the result.
func (u *UI) fixLibraryAlbum(w http.ResponseWriter, r *http.Request) {
	path := r.FormValue("path")
	res, err := u.app.FixLibraryAlbum(r.Context(), path, app.LibraryFix(r.FormValue("fix")))
	if err != nil {
		u.fail(w, err, "#library-fix")
		return
	}
	s := u.libraryStatus()
	s.Scanning, s.Watch = true, true // it starts in a moment
	if res.Path != path {
		s.Next = "/ui/library/album?" + url.Values{"path": {res.Path}}.Encode()
	}
	u.render(w, http.StatusOK, "library-fixed", map[string]any{"Message": res.Message, "Status": s})
}

type libraryAlbumView struct {
	Album    app.LibraryAlbum
	ReadOnly bool
	Card     albumCard
	Root     string
	Cover    string // URL of the embedded cover, if any
	// CoverFile is the URL of the cover file when not every track carries
	// it, which offers to embed it.
	CoverFile string
	// SetCover offers to upload a cover, replacing any the album has; like
	// editing, only while the album has issues.
	SetCover bool
	// CoverInfo and CoverFileInfo describe the covers on hover, e.g.
	// "1000×1000 · JPEG · 245 KB".
	CoverInfo, CoverFileInfo string
	// AlbumGain is the ReplayGain album gain, when every track has the same.
	AlbumGain string
	// OfferDeezer looks Deezer's cover up, as the album has a cover issue.
	OfferDeezer bool
	// Edit is the track table, offered only while the album has issues.
	Edit      *tagsView
	Tags      []albumTag
	Tracks    []libraryTrack
	KindLabel map[string]string
	Error     string
}

type albumTag struct {
	Label  string
	Value  string
	Values []string // when the tag differs between tracks
}

type libraryTrack struct {
	Number, Title, Artist, File string
	Gain                        string // the ReplayGain track gain, e.g. "−4.4 dB"
	Duration                    time.Duration
	Cover                       string // "ok", "missing" or "other"
	Error                       string
}

func (u *UI) libraryAlbum(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	a, err := u.app.LibraryAlbum(p)
	if err != nil {
		u.fail(w, err, "")
		return
	}
	v := libraryAlbumView{Album: a, KindLabel: kindLabels(), ReadOnly: u.app.LibraryReadOnly()}
	if v.ReadOnly {
		for i, is := range a.Issues {
			a.Issues[i] = u.offered(is)
		}
		v.Album = a
	}

	// The most common embedded cover is the album's.
	main := mainCover(a)
	v.Card = cardOf(a)
	if main != "" {
		v.Cover = "/ui/library/cover?" + url.Values{"path": {a.Path}, "id": {main}}.Encode()
		for _, t := range a.Tracks {
			if c := t.Cover; c != nil && c.ID == main {
				v.CoverInfo = coverInfo(c.Width, c.Height, c.Size, c.MIME)
				break
			}
		}
	}
	if cf := a.CoverFile; cf != nil {
		v.CoverFileInfo = cf.Name + " · " + humanBytes(int(cf.Size))
	}
	v.SetCover = len(a.Issues) > 0 && !v.ReadOnly
	v.OfferDeezer = v.SetCover && u.app.DeezerCatalogEnabled() &&
		slices.ContainsFunc(a.Issues, func(is app.LibraryIssue) bool { return is.Kind == "cover" })
	if cf := a.CoverFile; v.SetCover && cf != nil && slices.ContainsFunc(a.Tracks, func(t catalog.Track) bool { return t.Cover == nil || t.Cover.ID != cf.ID }) {
		v.CoverFile = "/ui/library/cover?" + url.Values{"path": {a.Path}, "id": {cf.ID}}.Encode()
	}
	if len(a.Issues) > 0 && !v.ReadOnly {
		edit := u.libraryTagsView(r, a.Path, "")
		v.Edit = &edit
	}

	for _, c := range albumColumns {
		if c.Tag == "ARTIST" {
			continue // per track, in the track list
		}
		tag := albumTag{Label: c.Label}
		for _, t := range a.Tracks {
			if t.Error != "" {
				continue
			}
			if val := t.Tag(c.Tag); !slices.Contains(tag.Values, val) {
				tag.Values = append(tag.Values, val)
			}
		}
		if len(tag.Values) == 1 {
			tag.Value, tag.Values = tag.Values[0], nil
		}
		v.Tags = append(v.Tags, tag)
	}

	v.AlbumGain = albumGain(a)
	multiDisc := hasDiscs(a)
	for _, t := range a.Tracks {
		lt := libraryTrack{File: path.Base(t.File), Duration: t.Duration, Error: t.Error}
		if t.Error == "" {
			lt.Number, lt.Title, lt.Artist = t.Tag("TRACKNUMBER"), t.Tag("TITLE"), t.Tag("ARTIST")
			lt.Gain = gainLabel(t.Tag("REPLAYGAIN_TRACK_GAIN"))
			if d := t.Tag("DISCNUMBER"); d != "" && multiDisc {
				lt.Number = d + "-" + lt.Number
			}
			switch {
			case t.Cover == nil:
				lt.Cover = "missing"
			case t.Cover.ID == main:
				lt.Cover = "ok"
			default:
				lt.Cover = "other"
			}
		}
		v.Tracks = append(v.Tracks, lt)
	}
	u.render(w, http.StatusOK, "library-album", v)
}

// libraryTagsView is the track table of a library album, read from disk.
func (u *UI) libraryTagsView(r *http.Request, albumPath, msg string) tagsView {
	q := "?" + url.Values{"path": {albumPath}}.Encode()
	v := tagsView{LibraryPath: albumPath, Message: msg, SaveURL: "/ui/library/metadata" + q, DiscardURL: "/ui/library/album" + q}
	tracks, err := u.app.LibraryTracks(r.Context(), albumPath)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	u.fillTags(&v, tracks)
	return v
}

// updateLibraryMetadata saves the track table of a library album. Once the
// rescan that follows has indexed the change, the page reloads with the
// new check.
func (u *UI) updateLibraryMetadata(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	u.saveTags(w, r, tagSaver{
		tracks: func(ctx context.Context) ([]app.Track, error) { return u.app.LibraryTracks(ctx, p) },
		metadata: func(ctx context.Context, tags map[string]string) (app.MetadataResult, error) {
			return u.app.UpdateLibraryMetadata(ctx, p, tags)
		},
		trackEdits: func(ctx context.Context, edits map[string]app.TrackEdit) (app.TracksResult, error) {
			return u.app.UpdateLibraryTracks(ctx, p, edits)
		},
		view: func(msg string, changed bool) tagsView {
			v := u.libraryTagsView(r, p, msg)
			if changed {
				s := u.libraryStatus()
				s.Scanning, s.Watch = true, true // it starts in a moment
				v.Rescan = &s
			}
			return v
		},
	})
}

// uploadLibraryCover sets the cover of a library album whose tracks carry
// none.
func (u *UI) uploadLibraryCover(w http.ResponseWriter, r *http.Request) {
	data, err := coverUpload(r)
	if err != nil {
		u.fail(w, err, "#library-fix")
		return
	}
	c, err := u.app.SetLibraryCover(r.Context(), r.FormValue("path"), data)
	u.libraryCoverSet(w, c, err)
}

// setLibraryTags applies a choice of an issue: tags, sent as JSON, to set
// on every track of a library album.
func (u *UI) setLibraryTags(w http.ResponseWriter, r *http.Request) {
	var tags map[string]string
	if err := json.Unmarshal([]byte(r.FormValue("tags")), &tags); err != nil {
		u.fail(w, &app.Error{Kind: app.Invalid, Msg: "invalid tags"}, "#library-fix")
		return
	}
	res, err := u.app.UpdateLibraryMetadata(r.Context(), r.FormValue("path"), tags)
	if err != nil {
		u.fail(w, err, "#library-fix")
		return
	}
	var set []string
	for _, tag := range slices.Sorted(maps.Keys(res.Tags)) {
		set = append(set, fmt.Sprintf("%s to “%s”", tag, res.Tags[tag]))
	}
	msg := "Set " + strings.Join(set, " and ") + " on " + plural(len(res.Files), "track")
	if len(res.Renamed) > 0 {
		msg += " and renamed " + plural(len(res.Renamed), "file")
	}
	s := u.libraryStatus()
	s.Scanning, s.Watch = true, true // it starts in a moment
	u.render(w, http.StatusOK, "library-fixed", map[string]any{"Message": msg + ".", "Status": s})
}

// useSpelling saves a name rule for one spelling of a genre or artist.
// The check applies it at once: albums whose tags spell the name another
// way then offer to apply the rule.
func (u *UI) useSpelling(w http.ResponseWriter, r *http.Request) {
	// A rule changes no file, but it is offered as a fix for the library.
	if u.app.LibraryReadOnly() {
		u.fail(w, &app.Error{Kind: app.Conflict, Msg: "the library is read-only: libraryReadOnly is set in the config"}, "")
		return
	}
	kind, name := r.FormValue("kind"), r.FormValue("name")
	if err := u.app.UseSpelling(r.Context(), kind, name); err != nil {
		u.fail(w, err, "")
		return
	}
	u.render(w, http.StatusOK, "spelling-saved", map[string]string{"Kind": kind, "Name": name})
}

// fixRunView is a "fix all" running in the background, or just finished.
type fixRunView struct {
	Run   app.FixAllRun
	Label string // of its issue kind
}

// Percent is how far the run is.
func (v fixRunView) Percent() int {
	if v.Run.Total == 0 {
		return 100
	}
	return v.Run.Done * 100 / v.Run.Total
}

// fixLibraryKind starts fixing every album with an issue of a kind in the
// background, and shows its progress.
func (u *UI) fixLibraryKind(w http.ResponseWriter, r *http.Request) {
	run, err := u.app.StartFixAll(r.Context(), r.FormValue("kind"))
	if err != nil {
		u.fail(w, err, "#fix-all-result")
		return
	}
	u.render(w, http.StatusOK, "fix-all-progress", fixRunView{Run: run, Label: kindLabels()[run.Kind]})
}

// fixAllProgress is polled while a "fix all" runs.
func (u *UI) fixAllProgress(w http.ResponseWriter, r *http.Request) {
	run, ok := u.app.FixAllStatus()
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	u.render(w, http.StatusOK, "fix-all-progress", fixRunView{Run: run, Label: kindLabels()[run.Kind]})
}

// useLibraryCoverFile embeds the cover file of a library album in its
// tracks.
func (u *UI) useLibraryCoverFile(w http.ResponseWriter, r *http.Request) {
	c, err := u.app.UseLibraryCoverFile(r.Context(), r.FormValue("path"))
	u.libraryCoverSet(w, c, err)
}

// libraryCoverSet reports a new cover. The page reloads once the rescan
// that follows has indexed the result.
func (u *UI) libraryCoverSet(w http.ResponseWriter, c app.Cover, err error) {
	if err != nil {
		u.fail(w, err, "#library-fix")
		return
	}
	s := u.libraryStatus()
	s.Scanning, s.Watch = true, true // it starts in a moment
	msg := fmt.Sprintf("Cover set on every track and saved as a file: %d×%d %s.", c.Width, c.Height, strings.ToUpper(strings.TrimPrefix(c.MIME, "image/")))
	u.render(w, http.StatusOK, "library-fixed", map[string]any{"Message": msg, "Status": s})
}

// coverInfo describes a cover in a few words, e.g. "1000×1000 · JPEG ·
// 245 KB"; what is not known is left out.
func coverInfo(width, height, size int, mime string) string {
	var parts []string
	if width > 0 && height > 0 {
		parts = append(parts, fmt.Sprintf("%d×%d", width, height))
	}
	if f := strings.ToUpper(strings.TrimPrefix(mime, "image/")); f != "" {
		parts = append(parts, f)
	}
	if size > 0 {
		parts = append(parts, humanBytes(size))
	}
	return strings.Join(parts, " · ")
}

// gainLabel shows a ReplayGain gain such as "-4.35 dB" as "−4.4 dB", and
// a value that is not a number as it is.
func gainLabel(v string) string {
	if v == "" {
		return ""
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "dB")), 64)
	if err != nil {
		return v
	}
	return strings.Replace(fmt.Sprintf("%+.1f dB", n), "-", "−", 1)
}

// albumGain is the album's ReplayGain album gain, when every readable
// track carries the same; "" otherwise.
func albumGain(a app.LibraryAlbum) string {
	gain := ""
	for _, t := range a.Tracks {
		if t.Error != "" {
			continue
		}
		g := t.Tag("REPLAYGAIN_ALBUM_GAIN")
		if g == "" || gain != "" && g != gain {
			return ""
		}
		gain = g
	}
	return gainLabel(gain)
}

// hasDiscs reports whether the album's tracks are on more than one disc.
func hasDiscs(a app.LibraryAlbum) bool {
	first := ""
	for i, t := range a.Tracks {
		d := t.Tag("DISCNUMBER")
		if i == 0 {
			first = d
		} else if d != first {
			return true
		}
	}
	return false
}

// libraryCover serves an embedded cover. It is addressed by its hash, so
// it can be cached for good.
func (u *UI) libraryCover(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	mime, data, err := u.app.LibraryCover(q.Get("path"), q.Get("id"))
	if err != nil {
		http.Error(w, err.Error(), statusOf(err))
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	_, _ = w.Write(data)
}

func statusOf(err error) int {
	switch app.KindOf(err) {
	case app.Invalid:
		return http.StatusBadRequest
	case app.NotFound:
		return http.StatusNotFound
	case app.Conflict:
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

// offered leaves out of an issue the changes the library pages offer for
// it while the library is read-only.
func (u *UI) offered(is app.LibraryIssue) app.LibraryIssue {
	if u.app.LibraryReadOnly() {
		is.Fix, is.Choices = "", nil
	}
	return is
}

// kindLabels names the issue kinds.
func kindLabels() map[string]string {
	m := make(map[string]string, len(app.IssueKinds))
	for _, k := range app.IssueKinds {
		m[k.Key] = k.Label
	}
	return m
}

// hours formats a long playing time as "31 h 12 min", or "45 min".
func hours(d time.Duration) string {
	m := int(d.Round(time.Minute).Minutes())
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// duration formats a length as m:ss or h:mm:ss.
func duration(d time.Duration) string {
	s := int(d.Round(time.Second).Seconds())
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}
