// Package ui serves an htmx front end on top of internal/app. Handlers render
// HTML fragments from embedded templates; htmx itself is embedded too, so the
// UI works offline.
package ui

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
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
	"github.com/soerenschneider/taki/internal/collection"
	"github.com/soerenschneider/taki/internal/credentials"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// albumColumns are the tags shown as table columns, by the Vorbis comment
// names godeez writes. Editing one sets it on every track, except for
// per-track columns such as the artist, whose cells are edited one by one,
// like titles.
var albumColumns = []albumColumn{
	{"ARTIST", "Artist", true},
	{"ALBUMARTIST", "Album artist", false},
	{"ALBUM", "Album", false},
	{"GENRE", "Genre", false},
	{"DATE", "Year", false},
	{"PUBLISHER", "Label", false},
}

type albumColumn struct {
	Tag, Label string
	PerTrack   bool
}

// albumIDPattern matches a Deezer album ID.
var albumIDPattern = regexp.MustCompile(`^[0-9]+$`)

// deezerAlbumURL matches album links such as https://www.deezer.com/en/album/302127.
var deezerAlbumURL = regexp.MustCompile(`/album/([0-9]+)`)

type UI struct {
	app  *app.App
	tmpl *template.Template
	// base is the path prefix taki is served under, e.g. "/taki"; empty
	// at /. Handlers see paths without it; render adds it to the links.
	base string
	// LogoutButton shows a logout button in the header, when a login is
	// required.
	LogoutButton bool
}

// New returns the UI of a; basePath is the prefix taki is served under,
// empty at /.
func New(a *app.App, basePath string) *UI {
	funcs := template.FuncMap{
		"ago": func(t time.Time) string {
			return time.Since(t).Round(time.Second).String() + " ago"
		},
		"join":   strings.Join,
		"plural": plural,
		"brief":  brief,
		"dur":    duration,
		"artist": artistURL,
		"minus":  func(a, b int) int { return a - b },
		"percent": func(part, whole int) int {
			if whole == 0 {
				return 0
			}
			return part * 100 / whole
		},
		"hours":     hours,
		"coverInfo": coverInfo,
		"highlight": highlight,
		"base":      path.Base,
		"tracks":    trackList,
		"rel":       relTime,
		"bytes":     humanBytes,
		"upper":     strings.ToUpper,
		"trim":      strings.TrimPrefix,
		"dict": func(kv ...string) map[string]string {
			m := make(map[string]string, len(kv)/2)
			for i := 0; i+1 < len(kv); i += 2 {
				m[kv[i]] = kv[i+1]
			}
			return m
		},
		"json": func(v any) (string, error) {
			b, err := json.Marshal(v)
			return string(b), err
		},
	}
	u := &UI{app: a, base: basePath}
	funcs["logoutButton"] = func() bool { return u.LogoutButton }
	u.tmpl = template.Must(template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html"))
	return u
}

// Register adds the UI routes, all under /ui/, to mux.
func (u *UI) Register(mux *http.ServeMux) {
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /ui/static/", http.StripPrefix("/ui/static/", http.FileServerFS(static)))
	mux.Handle("GET /{$}", http.RedirectHandler(u.base+"/ui/", http.StatusFound))

	mux.HandleFunc("GET /ui/{$}", u.index)
	mux.HandleFunc("POST /ui/downloads", u.download)
	mux.HandleFunc("GET /ui/jobs/{id}", u.job)
	mux.HandleFunc("DELETE /ui/jobs/{id}", u.cancelJob)
	mux.HandleFunc("POST /ui/jobs/{id}/dismiss", u.dismissJob)
	mux.HandleFunc("GET /ui/albums", u.albums)
	mux.HandleFunc("GET /ui/albums/{id}", u.album)
	mux.HandleFunc("PATCH /ui/albums/{id}/metadata", u.updateMetadata)
	mux.HandleFunc("GET /ui/albums/{id}/placement", u.placement)
	mux.HandleFunc("POST /ui/albums/{id}/cover", u.uploadCover)
	mux.HandleFunc("POST /ui/albums/{id}/cover/use", u.useCover)
	mux.HandleFunc("GET /ui/albums/{id}/musicbrainz", u.musicbrainz)
	mux.HandleFunc("PUT /ui/settings/rules", u.setRules)
	mux.HandleFunc("PUT /ui/settings/downloads", u.setDownloadOptions)
	mux.HandleFunc("POST /ui/albums/{id}/move", u.move)
	mux.HandleFunc("GET /ui/settings", u.settings)
	mux.HandleFunc("PUT /ui/settings/arl", u.setARL)
	mux.HandleFunc("DELETE /ui/settings/arl", u.deleteARL)
	mux.HandleFunc("POST /ui/settings/arl/check", u.checkARL)
	mux.HandleFunc("GET /ui/arl-banner", u.arlBanner)
	mux.HandleFunc("GET /ui/log", u.auditLog)
	mux.HandleFunc("GET /ui/library/artist", u.libraryArtist)
	mux.HandleFunc("POST /ui/releases/download", u.downloadRelease)
	mux.HandleFunc("GET /ui/jobs", u.jobs)
	mux.HandleFunc("GET /ui/releases", u.newReleases)
	mux.HandleFunc("POST /ui/releases/check", u.checkReleases)
	mux.HandleFunc("POST /ui/releases/dismiss", u.dismissRelease)
	mux.HandleFunc("POST /ui/releases/restore", u.restoreRelease)
	mux.HandleFunc("GET /ui/albums/{id}/deezer-cover", u.downloadCoverOffer)
	mux.HandleFunc("POST /ui/albums/{id}/deezer-cover", u.useDownloadCoverOffer)
	mux.HandleFunc("GET /ui/library/deezer-cover", u.libraryCoverOffer)
	mux.HandleFunc("POST /ui/library/deezer-cover", u.useLibraryCoverOffer)
	mux.HandleFunc("POST /ui/log/undo", u.undo)
	mux.HandleFunc("GET /ui/library", u.library)
	mux.HandleFunc("GET /ui/library/suggest", u.librarySuggest)
	mux.HandleFunc("GET /ui/library/album", u.libraryAlbum)
	mux.HandleFunc("GET /ui/library/cover", u.libraryCover)
	mux.HandleFunc("GET /ui/library/status", u.libraryStatusFragment)
	mux.HandleFunc("POST /ui/library/scan", u.rescanLibrary)
	mux.HandleFunc("POST /ui/library/fix", u.fixLibraryAlbum)
	mux.HandleFunc("POST /ui/library/fix-all", u.fixLibraryKind)
	mux.HandleFunc("GET /ui/library/fix-all", u.fixAllProgress)
	mux.HandleFunc("PATCH /ui/library/metadata", u.updateLibraryMetadata)
	mux.HandleFunc("POST /ui/library/cover", u.uploadLibraryCover)
	mux.HandleFunc("POST /ui/library/cover/file", u.useLibraryCoverFile)
	mux.HandleFunc("POST /ui/library/tags", u.setLibraryTags)
	mux.HandleFunc("POST /ui/library/spelling", u.useSpelling)
}

func (u *UI) index(w http.ResponseWriter, r *http.Request) {
	albums := u.albumArts(r.Context())
	arts := make(map[string]downloadArt, len(albums))
	for _, a := range albums {
		arts[a.ID] = a
	}
	u.render(w, http.StatusOK, "index", map[string]any{
		"Jobs":       u.jobList(r.Context(), arts, time.Now()),
		"Albums":     albums,
		"Releases":   u.app.NewReleases(),
		"Defaults":   u.app.DownloadDefaults(),
		"ARL":        u.app.ARLStatus(),
		"ARLBlocked": u.app.ARLHealth().NeedsAttention(),
	})
}

// download queues the album the form names by its ID or link; anything
// else is searched for on Deezer, and the results are shown below the
// form instead.
func (u *UI) download(w http.ResponseWriter, r *http.Request) {
	album := strings.TrimSpace(r.FormValue("album"))
	if m := deezerAlbumURL.FindStringSubmatch(album); m != nil {
		album = m[1]
	}
	if !albumIDPattern.MatchString(album) {
		s, err := u.app.SearchDeezer(r.Context(), album)
		if err != nil {
			u.fail(w, err, "#download-error")
			return
		}
		w.Header().Set("HX-Retarget", "#dl-search")
		w.Header().Set("HX-Reswap", "innerHTML")
		u.render(w, http.StatusOK, "deezer-search", s)
		return
	}

	_, err := u.app.Download(r.Context(), album, app.DownloadOptions{
		BPM:   r.FormValue("bpm") != "",
		Genre: r.FormValue("genre") != "",
	})
	if err != nil {
		u.fail(w, err, "#download-error")
		return
	}
	// The whole list, so the job takes its place in the queue.
	w.Header().Set("HX-Trigger", "download-queued") // clears the form
	w.Header().Set("HX-Retarget", "#jobs")
	w.Header().Set("HX-Reswap", "outerHTML")
	u.render(w, http.StatusOK, "job-created", u.jobList(r.Context(), nil, time.Now()))
}

// job renders a job for polling. The fragment of a finished job carries no
// polling trigger, so swapping it in ends the polling.
func (u *UI) job(w http.ResponseWriter, r *http.Request) {
	job, err := u.app.Job(r.PathValue("id"))
	if err != nil {
		u.fail(w, err, "")
		return
	}
	// A finished job moves from the upcoming jobs to the recent ones.
	switch job.Status {
	case app.Succeeded:
		w.Header().Set("HX-Trigger", "albums-changed, jobs-changed")
	case app.Failed:
		w.Header().Set("HX-Trigger", "jobs-changed")
	}
	u.render(w, http.StatusOK, "job", u.jobView(r.Context(), job))
}

// cancelJob removes a job that has not started; the empty answer removes
// its card.
func (u *UI) cancelJob(w http.ResponseWriter, r *http.Request) {
	if err := u.app.CancelJob(r.Context(), r.PathValue("id")); err != nil {
		u.fail(w, err, "")
		return
	}
	w.WriteHeader(http.StatusOK)
}

// dismissJob removes a failed job and answers with the job list, which
// may be empty now.
func (u *UI) dismissJob(w http.ResponseWriter, r *http.Request) {
	if err := u.app.DismissJob(r.Context(), r.PathValue("id")); err != nil {
		u.fail(w, err, "")
		return
	}
	u.render(w, http.StatusOK, "jobs", u.jobList(r.Context(), nil, time.Now()))
}

func (u *UI) albums(w http.ResponseWriter, r *http.Request) {
	u.render(w, http.StatusOK, "albums", u.albumArts(r.Context()))
}

// albumArts are the downloaded albums as cards.
func (u *UI) albumArts(ctx context.Context) []downloadArt {
	var out []downloadArt
	for _, a := range u.app.Albums() {
		out = append(out, u.downloadArt(ctx, a))
	}
	return out
}

func (u *UI) album(w http.ResponseWriter, r *http.Request) {
	album, err := u.app.Album(r.PathValue("id"))
	if err != nil {
		u.fail(w, err, "")
		return
	}
	u.render(w, http.StatusOK, "album", map[string]any{
		"Album": album,
		"Hero":  u.downloadHero(r.Context(), album),
		"Cover": u.coverView(r.Context(), album, ""),
		"MB":    mbView{Album: album, Enabled: u.app.MusicBrainzEnabled()},
		"Tags":  u.tagsView(r, album, ""),
	})
}

// updateMetadata saves the track table of a download; see saveTags.
func (u *UI) updateMetadata(w http.ResponseWriter, r *http.Request) {
	album, err := u.app.Album(r.PathValue("id"))
	if err != nil {
		u.fail(w, err, "#tags-error")
		return
	}
	u.saveTags(w, r, tagSaver{
		tracks: func(ctx context.Context) ([]app.Track, error) { return u.app.Tracks(ctx, album.ID) },
		metadata: func(ctx context.Context, tags map[string]string) (app.MetadataResult, error) {
			return u.app.UpdateMetadata(ctx, album.ID, tags)
		},
		trackEdits: func(ctx context.Context, edits map[string]app.TrackEdit) (app.TracksResult, error) {
			return u.app.UpdateTracks(ctx, album.ID, edits)
		},
		view: func(msg string, _ bool) tagsView { return u.tagsView(r, album, msg) },
	})
}

// tagSaver saves the track table of an album: a download or a library
// album.
type tagSaver struct {
	tracks     func(context.Context) ([]app.Track, error)
	metadata   func(context.Context, map[string]string) (app.MetadataResult, error)
	trackEdits func(context.Context, map[string]app.TrackEdit) (app.TracksResult, error)
	// view renders the table after saving; changed reports whether any
	// file changed.
	view func(msg string, changed bool) tagsView
}

// saveTags saves the track table; see parseEdits for how the form is
// read. The page's script mirrors an album-wide edit into the whole column,
// but not an edit of a per-track column.
func (u *UI) saveTags(w http.ResponseWriter, r *http.Request, s tagSaver) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	form := r.PostForm

	tracks, err := s.tracks(r.Context())
	if err != nil {
		u.fail(w, err, "#tags-error")
		return
	}
	edits, tags, err := parseEdits(form, tracks)
	if err != nil {
		u.fail(w, err, "#tags-error")
		return
	}
	if name := strings.TrimSpace(form.Get("custom_name")); name != "" {
		tags[name] = strings.TrimSpace(form.Get("custom_value"))
	}
	for tag, value := range extraTags(form) {
		tags[tag] = value
	}

	var done []string
	if len(tags) > 0 {
		res, err := s.metadata(r.Context(), tags)
		if err != nil {
			u.fail(w, err, "#tags-error")
			return
		}
		names := slices.Sorted(maps.Keys(res.Tags))
		done = append(done, "updated "+strings.Join(names, ", ")+" on "+plural(len(res.Files), "track"))
		if len(res.Renamed) > 0 {
			done = append(done, "renamed "+plural(len(res.Renamed), "file"))
		}
		// A new artist renames the files; the track edits follow them.
		for _, rn := range res.Renamed {
			if e, ok := edits[rn.From]; ok {
				delete(edits, rn.From)
				edits[rn.To] = e
			}
		}
	}
	if len(edits) > 0 {
		res, err := s.trackEdits(r.Context(), edits)
		if err != nil {
			if len(done) > 0 {
				err = fmt.Errorf("%s, but changing tracks failed: %w", done[0], err)
			}
			u.fail(w, err, "#tags-error")
			return
		}
		done = append(done, "changed "+plural(len(res.Written), "track"))
		if len(res.Renamed) > 0 {
			done = append(done, "renamed "+plural(len(res.Renamed), "file"))
		}
	}

	msg := "Nothing changed."
	if len(done) > 0 {
		msg = strings.Join(done, "; ") + "."
		msg = strings.ToUpper(msg[:1]) + msg[1:]
	}
	u.render(w, http.StatusOK, "tags", s.view(msg, len(done) > 0))
}

// parseEdits compares the track table form with the tracks' current tags
// and returns the per-track edits and album-wide tags that changed. Titles,
// numbers and per-track columns are compared per track. An album-wide
// column counts as edited when all its cells hold the same value and some
// track's current value differs; that holds for a per-track column too,
// whose edit then is album-wide. Otherwise, cells of an album-wide column
// that differ from each other and from the tracks' current values mean an
// edit did not reach the whole column (e.g. without JavaScript), which is
// refused rather than half applied.
func parseEdits(form url.Values, tracks []app.Track) (edits map[string]app.TrackEdit, tags map[string]string, err error) {
	invalid := func(format string, args ...any) error {
		return &app.Error{Kind: app.Invalid, Msg: fmt.Sprintf(format, args...)}
	}
	current := make(map[string]app.Track, len(tracks))
	for _, t := range tracks {
		current[t.File] = t
	}

	// The form must cover exactly the album's tracks, once each.
	files := form["file"]
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		if _, ok := current[f]; !ok || seen[f] {
			return nil, nil, invalid("the album's tracks changed since the page was loaded; reload it")
		}
		seen[f] = true
	}
	if len(files) != len(tracks) || len(form["title"]) != len(files) || len(form["number"]) != len(files) {
		return nil, nil, invalid("the album's tracks changed since the page was loaded; reload it")
	}

	edits = make(map[string]app.TrackEdit)
	for i, f := range files {
		info := current[f].Info()
		var e app.TrackEdit
		if title := form["title"][i]; title != info.Title {
			if strings.TrimSpace(title) == "" {
				return nil, nil, invalid("track %d has an empty title", i+1)
			}
			e.Title = &title
		}
		if number := strings.TrimSpace(form["number"][i]); number != numberString(info.Number) {
			e.Number = &number
		}
		if e.Title != nil || e.Number != nil {
			edits[f] = e
		}
	}

	tags = make(map[string]string)
	for _, col := range albumColumns {
		vals := form["tag."+col.Tag]
		if len(vals) != len(files) {
			return nil, nil, invalid("the form is incomplete; reload the page")
		}
		if uniform(vals) {
			for _, f := range files {
				if current[f].Tag(col.Tag) != vals[0] {
					tags[col.Tag] = strings.TrimSpace(vals[0])
					break
				}
			}
			continue
		}
		if col.PerTrack { // only the artist is
			for i, f := range files {
				if vals[i] != current[f].Tag(col.Tag) {
					e := edits[f]
					e.Artist = &vals[i]
					edits[f] = e
				}
			}
			continue
		}
		for i, f := range files {
			if vals[i] != current[f].Tag(col.Tag) {
				return nil, nil, invalid("%s applies to the whole album; set the same value on every track", col.Label)
			}
		}
	}
	return edits, tags, nil
}

// extraTags returns album-wide tags that are not table columns, sent as
// hidden "extra.<TAG>" fields, e.g. MusicBrainz IDs filled in from a lookup.
func extraTags(form url.Values) map[string]string {
	tags := map[string]string{}
	for key, vals := range form {
		if tag, ok := strings.CutPrefix(key, "extra."); ok && len(vals) > 0 {
			tags[tag] = strings.TrimSpace(vals[0])
		}
	}
	return tags
}

func numberString(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func uniform(vals []string) bool {
	for _, v := range vals[1:] {
		if v != vals[0] {
			return false
		}
	}
	return true
}

type valueCount struct {
	Value string
	Count int
}

type column struct {
	Tag    string
	Label  string
	Values []valueCount // distinct values, most common first
	Width  int          // in ch, fits the longest value; the header sizes itself
	// PerTrack columns are edited cell by cell instead of as a whole.
	PerTrack bool
	// Expected marks a column that may differ between tracks, such as an
	// artist with featured artists; it is not flagged.
	Expected bool
}

func (c column) Uniform() bool { return len(c.Values) <= 1 }

type cell struct {
	Tag      string
	PerTrack bool
	Value    string
	Odd      bool // differs from the column's most common value
	Width    int  // the column's, in ch
}

type row struct {
	File   string
	Disc   string // shown before the number on multi-disc albums
	Number string
	Title  string
	Cells  []cell
}

type tagsView struct {
	Album app.Album
	// LibraryPath is set instead of Album for an album of the library,
	// which has no placement panel.
	LibraryPath string
	SaveURL     string // where the form is sent
	DiscardURL  string // reloads the saved values
	// Rescan follows the library scan a save started, to reload the page
	// with the new check.
	Rescan     *libraryStatus
	Genres     []string // genre folders of the library, for suggestions
	Placement  placementView
	Columns    []column
	Rows       []row
	TitleWidth int // in ch
	// AlbumArtist proposes an album artist while every track lacks one:
	// the artist most tracks are by.
	AlbumArtist *albumArtistHint
	Message     string
	Error       string // set when the tags cannot be read, e.g. a failed album
}

// Varies reports whether the column of tag differs between tracks.
func (v tagsView) Varies(tag string) bool {
	for _, c := range v.Columns {
		if c.Tag == tag {
			return !c.Uniform()
		}
	}
	return false
}

// NonUniform returns the columns whose value differs between tracks where
// it should not.
func (v tagsView) NonUniform() []column {
	var out []column
	for _, c := range v.Columns {
		if !c.Uniform() && !c.Expected {
			out = append(out, c)
		}
	}
	return out
}

// albumArtistHintFor proposes the artist most tracks are by as the album
// artist, when no track has one.
func albumArtistHintFor(tracks []app.Track) *albumArtistHint {
	if len(tracks) == 0 || slices.ContainsFunc(tracks, func(t app.Track) bool { return t.Tag("ALBUMARTIST") != "" }) {
		return nil
	}
	artists := make([]string, len(tracks))
	for i, t := range tracks {
		artists[i] = t.Tag("ARTIST")
	}
	name, count, ok := app.PrimaryArtist(artists)
	if !ok {
		return nil
	}
	return &albumArtistHint{Name: name, Count: count, Total: len(tracks)}
}

// maxColumnWidth caps a table column, in ch; longer values scroll inside
// their input.
const maxColumnWidth = 48

func (u *UI) tagsView(r *http.Request, album app.Album, msg string) tagsView {
	v := tagsView{Album: album, Message: msg, SaveURL: "/ui/albums/" + album.ID + "/metadata", DiscardURL: "/ui/albums/" + album.ID}
	tracks, err := u.app.Tracks(r.Context(), album.ID)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	u.fillTags(&v, tracks)
	v.Placement = u.placementView(r.Context(), album, nil, false)
	return v
}

// albumArtistHint is an album artist to propose, and how many of the
// album's tracks are by it.
type albumArtistHint struct {
	Name         string
	Count, Total int
}

// fillTags fills the track table of v from the album's tracks.
func (u *UI) fillTags(v *tagsView, tracks []app.Track) {
	v.AlbumArtist = albumArtistHintFor(tracks)

	for _, c := range albumColumns {
		counts := map[string]int{}
		for _, t := range tracks {
			counts[t.Tag(c.Tag)]++
		}
		col := column{Tag: c.Tag, Label: c.Label, PerTrack: c.PerTrack}
		for value, n := range counts {
			col.Values = append(col.Values, valueCount{value, n})
		}
		slices.SortFunc(col.Values, func(a, b valueCount) int {
			if a.Count != b.Count {
				return b.Count - a.Count
			}
			return strings.Compare(a.Value, b.Value)
		})
		for _, vc := range col.Values {
			col.Width = max(col.Width, len([]rune(vc.Value)))
		}
		if !col.Uniform() {
			col.Width += 3 // the ⇣ button sits inside the cell
		}
		col.Width = min(col.Width+2, maxColumnWidth)
		v.Columns = append(v.Columns, col)
	}

	// Artists may differ by featured artists, or freely under an album
	// artist; see app.ArtistMayVary.
	albumArtist := ""
	if i := slices.IndexFunc(v.Columns, func(c column) bool { return c.Tag == "ALBUMARTIST" }); i >= 0 && v.Columns[i].Uniform() {
		albumArtist = v.Columns[i].Values[0].Value
	}
	artists := make([]string, len(tracks))
	for i, t := range tracks {
		artists[i] = t.Tag("ARTIST")
	}
	for i := range v.Columns {
		if c := &v.Columns[i]; c.Tag == "ARTIST" && !c.Uniform() {
			c.Expected = app.ArtistMayVary(albumArtist, artists)
		}
	}

	for _, t := range tracks {
		v.TitleWidth = max(v.TitleWidth, len([]rune(t.Tag("TITLE"))))
	}
	v.TitleWidth = min(v.TitleWidth+2, maxColumnWidth)

	if genres, err := u.app.LibraryGenres(); err == nil {
		for _, g := range genres {
			v.Genres = append(v.Genres, g.Name)
		}
	}

	multiDisc := slices.ContainsFunc(tracks, func(t app.Track) bool { return t.Tag("DISCNUMBER") != tracks[0].Tag("DISCNUMBER") })
	for _, t := range tracks {
		info := t.Info()
		rw := row{File: t.File, Number: numberString(info.Number), Title: info.Title}
		if multiDisc {
			rw.Disc = numberString(info.Disc)
		}
		for _, col := range v.Columns {
			value := t.Tag(col.Tag)
			rw.Cells = append(rw.Cells, cell{Tag: col.Tag, PerTrack: col.PerTrack, Value: value, Odd: !col.Uniform() && !col.Expected && value != col.Values[0].Value, Width: col.Width})
		}
		v.Rows = append(v.Rows, rw)
	}
}

type placementView struct {
	Album     app.Album
	Library   string // the library's root, empty when none is configured
	Placement app.Placement
	FixAll    map[string]string
	Fixes     []app.Suggestion // spelling fixes; alternatives are the starred genres
	// Filings are the genres the artist is already filed under, when not in
	// the album's: one is proposed, several are asked about.
	Filings []app.Suggestion
	Dirty   bool   // the table has unsaved edits; the move uses saved tags
	Error   string // the placement could not be worked out

	Genres  []genreChip
	Artists []string // artists of the chosen genre, for the artist columns' suggestions
	// States of the destination's parts: exists, new, fix or missing.
	GenreState, ArtistState, FolderState string
	// AlbumFolders are the artist's album folders with the new one in its
	// sorted place.
	AlbumFolders []albumFolder
}

type genreChip struct {
	Name      string
	Artists   int
	Selected  bool
	HasArtist bool // the album's artist has a folder in this genre
}

type albumFolder struct {
	Name string
	New  bool
}

// placementView works out where the album would go. With form values it
// shows the table's current, possibly unsaved, values; without, the saved
// tags.
func (u *UI) placementView(ctx context.Context, album app.Album, values *app.AlbumValues, dirty bool) placementView {
	v := placementView{Album: album, Dirty: dirty, Library: u.app.LibraryRoot()}
	if v.Library == "" {
		return v
	}

	if values == nil {
		saved, err := u.app.SavedValues(ctx, album.ID)
		if err != nil {
			v.Error = err.Error()
			return v
		}
		values = &saved
	}
	p, err := u.app.Place(*values)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	v.Placement = p
	if fix := p.FixAll(); len(fix) > 1 {
		v.FixAll = fix
	}
	for _, sg := range p.Suggestions {
		switch {
		case sg.Filing != nil:
			v.Filings = append(v.Filings, sg)
		case !sg.Alternative:
			v.Fixes = append(v.Fixes, sg)
		}
	}

	genres, err := u.app.LibraryGenres()
	if err != nil {
		v.Error = err.Error()
		return v
	}
	artistKey := collection.Key(p.Artist)
	for _, g := range genres {
		chip := genreChip{Name: g.Name, Artists: len(g.Artists), Selected: p.Genre != "" && collection.Key(g.Name) == collection.Key(p.Genre)}
		chip.HasArtist = p.Artist != "" && slices.ContainsFunc(g.Artists, func(a string) bool { return collection.Key(a) == artistKey })
		v.Genres = append(v.Genres, chip)
		if collection.Key(g.Name) == collection.Key(p.Genre) {
			v.Artists = g.Artists
		}
	}

	fixes := p.FixAll()
	state := func(value string, exists bool, tag string) string {
		switch {
		case value == "":
			return "missing"
		case exists:
			return "exists"
		// A fix that keeps the value, such as filling in the album artist
		// from the artist, changes nothing about the destination.
		case fixes[tag] != "" && fixes[tag] != value:
			return "fix"
		}
		return "new"
	}
	v.GenreState = state(p.Genre, p.GenreExists, "GENRE")
	v.ArtistState = state(p.Artist, p.ArtistExists, p.ArtistTag)
	switch {
	case p.Year == "" || p.Album == "":
		v.FolderState = "missing"
	case p.Destination == "" && len(p.Problems) > 0 && p.GenreExists && p.ArtistExists:
		v.FolderState = "fix" // most likely: the folder already exists
	default:
		v.FolderState = "new"
	}

	if p.ArtistExists && p.Year != "" && p.Album != "" {
		newName := p.Year + " - " + p.Album
		for _, name := range p.ArtistAlbums {
			v.AlbumFolders = append(v.AlbumFolders, albumFolder{Name: name})
		}
		if !slices.ContainsFunc(p.ArtistAlbums, func(n string) bool { return strings.EqualFold(n, newName) }) {
			v.AlbumFolders = append(v.AlbumFolders, albumFolder{Name: newName, New: true})
			slices.SortFunc(v.AlbumFolders, func(a, b albumFolder) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
		}
	}
	return v
}

// placement re-renders the placement panel from the table's current values,
// sent along by htmx whenever a column changes.
func (u *UI) placement(w http.ResponseWriter, r *http.Request) {
	album, err := u.app.Album(r.PathValue("id"))
	if err != nil {
		u.fail(w, err, "")
		return
	}
	tracks, err := u.app.Tracks(r.Context(), album.ID)
	if err != nil {
		u.fail(w, err, "")
		return
	}
	form := r.URL.Query()

	var values app.AlbumValues
	for tag, dst := range map[string]*string{"GENRE": &values.Genre, "ALBUMARTIST": &values.AlbumArtist, "ARTIST": &values.Artist, "DATE": &values.Date, "ALBUM": &values.Album} {
		vals := form["tag."+tag]
		switch {
		case len(vals) == 0:
		case uniform(vals):
			*dst = vals[0]
		default:
			values.NonUniform = append(values.NonUniform, tag)
			if tag == "ARTIST" {
				values.Artists = vals
			}
		}
	}
	slices.Sort(values.NonUniform)

	// File names as they would be with the table's titles, numbers and
	// artists.
	byFile := make(map[string]app.TrackInfo, len(tracks))
	for _, t := range tracks {
		byFile[t.File] = t.Info()
	}
	for i, f := range form["file"] {
		info, ok := byFile[f]
		if !ok || i >= len(form["title"]) || i >= len(form["number"]) {
			continue
		}
		info.Title = form["title"][i]
		info.Number, _ = strconv.Atoi(strings.TrimSpace(form["number"][i]))
		if artists, albumArtists := form["tag.ARTIST"], form["tag.ALBUMARTIST"]; i < len(artists) && i < len(albumArtists) {
			info.Artist = strings.TrimSpace(albumArtists[i])
			if info.Artist == "" {
				info.Artist = strings.TrimSpace(artists[i])
			}
		}
		values.Tracks = append(values.Tracks, info)
	}

	edits, tags, err := parseEdits(form, tracks)
	dirty := err != nil || len(edits) > 0 || len(tags) > 0 || strings.TrimSpace(form.Get("custom_name")) != "" || len(extraTags(form)) > 0
	u.render(w, http.StatusOK, "placement", u.placementView(r.Context(), album, &values, dirty))
}

func (u *UI) move(w http.ResponseWriter, r *http.Request) {
	dest, err := u.app.MoveToLibrary(r.Context(), r.PathValue("id"))
	if err != nil {
		u.fail(w, err, "#placement-error")
		return
	}
	w.Header().Set("HX-Trigger", "albums-changed")
	u.render(w, http.StatusOK, "moved", map[string]string{"Library": u.app.LibraryRoot(), "Destination": dest})
}

type coverView struct {
	Album   app.Album
	Covers  []app.Cover // most common first
	Without []app.TrackInfo
	Message string
	Error   string
	// OfferDeezer looks Deezer's cover up, as the album has none, several,
	// or one smaller than Deezer's 1000×1000.
	OfferDeezer bool
}

// deezerCoverSide is the size of the covers Deezer offers.
const deezerCoverSide = 1000

// Uniform reports whether every track carries the same cover.
func (v coverView) Uniform() bool { return len(v.Covers) == 1 && len(v.Without) == 0 }

func (u *UI) coverView(ctx context.Context, album app.Album, msg string) coverView {
	v := coverView{Album: album, Message: msg}
	covers, without, err := u.app.Covers(ctx, album.ID)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	v.Covers, v.Without = covers, without
	v.OfferDeezer = u.app.DeezerCatalogEnabled() &&
		(len(covers) != 1 || len(without) > 0 || min(covers[0].Width, covers[0].Height) < deezerCoverSide)
	return v
}

// coverChanged re-renders the cover section and tells the placement panel,
// which checks the cover, to refresh.
func (u *UI) coverChanged(w http.ResponseWriter, r *http.Request, album app.Album, c app.Cover) {
	w.Header().Set("HX-Trigger", "tagschange")
	msg := fmt.Sprintf("Cover set on every track: %d×%d %s.", c.Width, c.Height, strings.ToUpper(strings.TrimPrefix(c.MIME, "image/")))
	u.render(w, http.StatusOK, "cover", u.coverView(r.Context(), album, msg))
}

func (u *UI) uploadCover(w http.ResponseWriter, r *http.Request) {
	album, err := u.app.Album(r.PathValue("id"))
	if err != nil {
		u.fail(w, err, "#cover-error")
		return
	}
	data, err := coverUpload(r)
	if err != nil {
		u.fail(w, err, "#cover-error")
		return
	}
	c, err := u.app.SetCover(r.Context(), album.ID, data)
	if err != nil {
		u.fail(w, err, "#cover-error")
		return
	}
	u.coverChanged(w, r, album, c)
}

// coverUpload reads the uploaded image of a cover form.
func coverUpload(r *http.Request) ([]byte, error) {
	file, _, err := r.FormFile("cover")
	if err != nil {
		return nil, &app.Error{Kind: app.Invalid, Msg: "choose an image file"}
	}
	defer func() { _ = file.Close() }()
	return io.ReadAll(io.LimitReader(file, app.MaxCoverBytes+1))
}

func (u *UI) useCover(w http.ResponseWriter, r *http.Request) {
	album, err := u.app.Album(r.PathValue("id"))
	if err != nil {
		u.fail(w, err, "#cover-error")
		return
	}
	c, err := u.app.UseCover(r.Context(), album.ID, r.FormValue("cover"))
	if err != nil {
		u.fail(w, err, "#cover-error")
		return
	}
	u.coverChanged(w, r, album, c)
}

type mbView struct {
	Album      app.Album
	Enabled    bool // a MusicBrainz contact is configured
	Loaded     bool
	Candidates []mbCandidate
	Error      string
}

type mbCandidate struct {
	app.MBCandidate
	URL       string
	Rows      []mbRow
	Same      int // album fields that already match
	Tracks    []mbTrackRow
	Unmatched []string
	Extras    int // proposed tags that are not table columns
}

type mbRow struct {
	Tag, Label, Now, New string
	Checked              bool
}

type mbTrackRow struct {
	File                  string
	Number                string // the track's current number, for display
	NowTitle, NewTitle    string
	NowNumber, NewNumber  string
	TitleDiff, NumberDiff bool
	LengthDiff            string
}

// mbFields are the album-wide tags a lookup can propose, in display order.
var mbFields = []struct{ Tag, Label string }{
	{"ALBUM", "Album"}, {"ALBUMARTIST", "Album artist"}, {"ARTIST", "Artist"},
	{"DATE", "Year"}, {"ORIGINALDATE", "Original date"}, {"PUBLISHER", "Label"}, {"GENRE", "Genre"},
	{"BARCODE", "Barcode"}, {"MUSICBRAINZ_ALBUMID", "MusicBrainz release ID"},
	{"MUSICBRAINZ_RELEASEGROUPID", "MusicBrainz release group ID"}, {"MUSICBRAINZ_ALBUMARTISTID", "MusicBrainz artist ID"},
}

func (u *UI) musicbrainz(w http.ResponseWriter, r *http.Request) {
	album, err := u.app.Album(r.PathValue("id"))
	if err != nil {
		u.fail(w, err, "")
		return
	}
	v := mbView{Album: album, Enabled: u.app.MusicBrainzEnabled(), Loaded: true}
	cands, err := u.app.LookupMusicBrainz(r.Context(), album.ID)
	if err != nil {
		v.Error = err.Error()
		u.render(w, http.StatusOK, "musicbrainz", v)
		return
	}
	tracks, err := u.app.Tracks(r.Context(), album.ID)
	if err != nil {
		v.Error = err.Error()
		u.render(w, http.StatusOK, "musicbrainz", v)
		return
	}
	for _, c := range cands {
		v.Candidates = append(v.Candidates, compareMB(c, tracks))
	}
	u.render(w, http.StatusOK, "musicbrainz", v)
}

// compareMB lines a candidate's proposals up against the album's saved tags.
// Only differences are listed; the genre is proposed but not preselected,
// since genres are a matter of taste.
func compareMB(c app.MBCandidate, tracks []app.Track) mbCandidate {
	out := mbCandidate{MBCandidate: c, URL: "https://musicbrainz.org/release/" + c.ReleaseID}
	current := func(tag string) string {
		v := tracks[0].Tag(tag)
		for _, t := range tracks[1:] {
			if t.Tag(tag) != v {
				return "(varies)"
			}
		}
		return v
	}
	proposals := maps.Clone(c.AlbumTags)
	if c.Genre != "" {
		proposals["GENRE"] = c.Genre
	}
	for _, f := range mbFields {
		next, ok := proposals[f.Tag]
		if !ok {
			continue
		}
		now := current(f.Tag)
		if now == next {
			out.Same++
			continue
		}
		out.Rows = append(out.Rows, mbRow{Tag: f.Tag, Label: f.Label, Now: now, New: next, Checked: f.Tag != "GENRE"})
		if !slices.ContainsFunc(albumColumns, func(col albumColumn) bool { return col.Tag == f.Tag }) {
			out.Extras++
		}
	}

	byFile := map[string]app.TrackInfo{}
	for _, t := range tracks {
		byFile[t.File] = t.Info()
	}
	for _, p := range c.Tracks {
		info := byFile[p.File]
		if !p.Matched {
			out.Unmatched = append(out.Unmatched, path.Base(p.File))
			continue
		}
		row := mbTrackRow{
			File: p.File, Number: numberString(info.Number),
			NowTitle: info.Title, NewTitle: p.Title, NowNumber: numberString(info.Number), NewNumber: numberString(p.Number),
		}
		row.TitleDiff, row.NumberDiff = row.NowTitle != row.NewTitle, row.NowNumber != row.NewNumber
		if d := p.LengthDiff.Round(time.Second); d.Abs() >= 2*time.Second {
			row.LengthDiff = fmt.Sprintf("%+ds", int(d.Seconds()))
		}
		if row.TitleDiff || row.NumberDiff || row.LengthDiff != "" {
			out.Tracks = append(out.Tracks, row)
		}
	}
	return out
}

type rulesView struct {
	Rules   app.Rules
	Message string
}

// GenresText and ArtistsText render aliases one per line, "From => To".
func (v rulesView) GenresText() string  { return aliasText(v.Rules.Genres) }
func (v rulesView) ArtistsText() string { return aliasText(v.Rules.Artists) }

func aliasText(aliases []app.Alias) string {
	var b strings.Builder
	for _, a := range aliases {
		fmt.Fprintf(&b, "%s => %s\n", a.From, a.To)
	}
	return b.String()
}

// parseAliases reads "From => To" lines; blank lines and lines starting
// with # are skipped.
func parseAliases(kind, text string) ([]app.Alias, error) {
	var out []app.Alias
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		from, to, ok := strings.Cut(line, "=>")
		if !ok {
			from, to, ok = strings.Cut(line, "→")
		}
		if !ok {
			return nil, &app.Error{Kind: app.Invalid, Msg: fmt.Sprintf("%s rules, line %d: write it as “From => To”", kind, i+1)}
		}
		out = append(out, app.Alias{From: strings.TrimSpace(from), To: strings.TrimSpace(to)})
	}
	return out, nil
}

// downloadOptionsView is the settings' section of one-click downloads.
type downloadOptionsView struct {
	Options app.DownloadOptions
	Message string
}

func (u *UI) setDownloadOptions(w http.ResponseWriter, r *http.Request) {
	opts := app.DownloadOptions{Genre: r.FormValue("genre") != "", BPM: r.FormValue("bpm") != ""}
	if err := u.app.SetDownloadDefaults(r.Context(), opts); err != nil {
		u.fail(w, err, "#download-options-error")
		return
	}
	u.render(w, http.StatusOK, "download-options", downloadOptionsView{Options: u.app.DownloadDefaults(), Message: "Saved."})
}

func (u *UI) setRules(w http.ResponseWriter, r *http.Request) {
	genres, err := parseAliases("Genre", r.FormValue("genres"))
	if err != nil {
		u.fail(w, err, "#rules-error")
		return
	}
	artists, err := parseAliases("Artist", r.FormValue("artists"))
	if err != nil {
		u.fail(w, err, "#rules-error")
		return
	}
	rules := app.Rules{Genres: genres, Artists: artists, NormalizeFeat: r.FormValue("normalizeFeat") != "", AutoApply: r.FormValue("autoApply") != ""}
	if err := u.app.SetRules(r.Context(), rules); err != nil {
		u.fail(w, err, "#rules-error")
		return
	}
	u.render(w, http.StatusOK, "rules", rulesView{Rules: u.app.Rules(), Message: "Rules saved."})
}

// trackList formats track numbers compactly, e.g. "1–4, 7, 9–10".
func trackList(tracks []app.TrackInfo) string {
	nums := make([]int, 0, len(tracks))
	for _, t := range tracks {
		nums = append(nums, t.Disc*10000+t.Number)
	}
	slices.Sort(nums)
	label := func(n int) string {
		if multi := slices.ContainsFunc(tracks, func(t app.TrackInfo) bool { return t.Disc != tracks[0].Disc }); multi {
			return fmt.Sprintf("%d-%d", n/10000, n%10000)
		}
		return strconv.Itoa(n % 10000)
	}
	var parts []string
	for i := 0; i < len(nums); {
		j := i
		for j+1 < len(nums) && nums[j+1] == nums[j]+1 {
			j++
		}
		if j > i {
			parts = append(parts, label(nums[i])+"–"+label(nums[j]))
		} else {
			parts = append(parts, label(nums[i]))
		}
		i = j + 1
	}
	return strings.Join(parts, ", ")
}

// relTime describes t relative to now, e.g. "5 min ago" or "in 11 h".
func relTime(t time.Time) string {
	d := time.Until(t)
	future := d > 0
	d = d.Abs()
	var s string
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		s = fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		s = fmt.Sprintf("%d h", int(d.Hours()))
	default:
		s = fmt.Sprintf("%d days", int(d.Hours()/24))
	}
	if future {
		return "in " + s
	}
	return s + " ago"
}

func humanBytes(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

func (u *UI) settings(w http.ResponseWriter, r *http.Request) {
	u.render(w, http.StatusOK, "settings", map[string]any{
		"ARL":       u.arlView(""),
		"Rules":     rulesView{Rules: u.app.Rules()},
		"Downloads": downloadOptionsView{Options: u.app.DownloadDefaults()},
		"Ignored":   u.ignoredView(""),
	})
}

type arlView struct {
	Status  credentials.Status
	Health  app.ARLHealth
	Message string
}

func (u *UI) arlView(msg string) arlView {
	return arlView{Status: u.app.ARLStatus(), Health: u.app.ARLHealth(), Message: msg}
}

// arlChanged re-renders the ARL settings and refreshes the banner on the page.
func (u *UI) arlChanged(w http.ResponseWriter, msg string) {
	w.Header().Set("HX-Trigger", "arl-changed")
	u.render(w, http.StatusOK, "arl", u.arlView(msg))
}

func (u *UI) checkARL(w http.ResponseWriter, r *http.Request) {
	u.app.CheckARLNow(r.Context())
	u.arlChanged(w, "")
}

// arlBanner is shown on every page while the ARL needs renewing.
func (u *UI) arlBanner(w http.ResponseWriter, r *http.Request) {
	u.render(w, http.StatusOK, "arl-banner", u.app.ARLHealth())
}

func (u *UI) setARL(w http.ResponseWriter, r *http.Request) {
	// Pasted cookies often carry stray whitespace.
	if _, err := u.app.SetARL(r.Context(), strings.TrimSpace(r.FormValue("arl"))); err != nil {
		u.fail(w, err, "#arl-error")
		return
	}
	u.arlChanged(w, "ARL saved.")
}

func (u *UI) deleteARL(w http.ResponseWriter, r *http.Request) {
	if _, err := u.app.DeleteARL(r.Context()); err != nil {
		u.fail(w, err, "#arl-error")
		return
	}
	u.arlChanged(w, "Saved ARL removed.")
}

// fail renders err as an error message. If target is set, htmx is told to put
// the message there instead of where the request's fragment would have gone.
func (u *UI) fail(w http.ResponseWriter, err error, target string) {
	status := http.StatusInternalServerError
	switch app.KindOf(err) {
	case app.Invalid:
		status = http.StatusUnprocessableEntity
	case app.NotFound:
		status = http.StatusNotFound
	case app.Conflict:
		status = http.StatusConflict
	case app.Rejected:
		status = http.StatusUnprocessableEntity
	case app.Upstream:
		status = http.StatusBadGateway
	default:
		log.Printf("ui: %v", err)
	}
	if target != "" {
		w.Header().Set("HX-Retarget", target)
		w.Header().Set("HX-Reswap", "innerHTML")
	}
	u.render(w, status, "error", err.Error())
}

// render executes into a buffer first, so a template error does not leave a
// half-written page behind a 200.
func (u *UI) render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := u.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("ui: render %s: %v", name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	out := buf.Bytes()
	if u.base != "" {
		out = linkAttr.ReplaceAll(out, []byte("${1}"+u.base+"${2}"))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(out)
}

// linkAttr matches an attribute linking to a path of taki's, as
// html/template writes it, up to the path's first character. Templates and
// handlers build links from /, and render puts the base path in front.
// html/template escapes quotes in text, so only real attributes match.
var linkAttr = regexp.MustCompile(`(\s(?:href|src|action|hx-get|hx-post|hx-put|hx-patch|hx-delete)=")(/[^/])`)

// brief joins the first three names and counts the rest.
func brief(names []string) string {
	if len(names) <= 3 {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:3], ", "), len(names)-3)
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
