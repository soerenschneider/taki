package ui

import (
	"cmp"
	"encoding/json"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/soerenschneider/taki/internal/app"
	"github.com/soerenschneider/taki/internal/audit"
)

// logPageSize is the number of audit log entries per page.
const logPageSize = 50

// logKinds are the filters of the log page, by the action prefixes they
// match.
var logKinds = []struct {
	Key, Label string
	Actions    []string
}{
	{"", "Everything", nil},
	{"downloads", "Downloads", []string{"download."}},
	{"tags", "Tag edits", []string{"tags.", "tracks.", "rules.applied"}},
	{"covers", "Covers", []string{"cover."}},
	{"moves", "Moves", []string{"album.moved"}},
	{"library", "Library changes", []string{"library."}},
	{"settings", "Settings", []string{"rules.changed", "arl.", "download-options."}},
}

type logView struct {
	Kinds   []logKind
	AlbumID string
	Album   string // the filtered album's folder, when known
	Days    []logDay
	Offset  int
	Older   string // URL of the next page; empty on the last
	Newer   string // URL of the previous page; empty on the first
	Error   string
}

type logKind struct {
	Key, Label, URL string
	Selected        bool
}

// logDay is the entries of one day, newest first.
type logDay struct {
	Label   string // "Today", "Yesterday" or the date
	Entries []logEntry
}

type logEntry struct {
	Time      time.Time
	Title     string
	Icon      string // download, tag, image, rename, move, rules or key
	Via       string
	Remote    string
	User      string
	AlbumID   string
	Album     string
	AlbumLink bool // the album is still among the downloads
	JobID     string
	Error     string
	// Alert marks a problem that is not a failed action, e.g. Deezer
	// rejecting the ARL.
	Alert bool
	// Routine entries, such as a passed ARL check, are shown small, and
	// several in a row as one with Count and Times.
	Routine bool
	Count   int
	Times   []time.Time
	Lines   []string      // a summary, one line each
	Changes []changeGroup // tag changes, grouped across files
	Renames []app.Rename
	MovedTo string // the library folder an album was moved to
	// UndoAt identifies the change for Undo, when it can be undone; Undone
	// is set when a later entry on the page undid it, and Undoes, on such
	// an entry, is when the change it undid was made.
	UndoAt string
	Undone bool
	Undoes time.Time
}

// ViaLabel says in words how the change came in.
func (e logEntry) ViaLabel() string {
	switch e.Via {
	case "ui":
		return "in the browser"
	case "api":
		return "through the API"
	case "system", "worker", "":
		return "automatically"
	}
	return "via " + e.Via
}

// LibraryAlbum reports whether Album is a folder of the library.
func (e logEntry) LibraryAlbum() bool {
	return e.AlbumID == "" && strings.Contains(e.Album, "/")
}

// AlbumTitleOrDir names the entry's album in a sentence.
func (e logEntry) AlbumTitleOrDir() string {
	if e.LibraryAlbum() {
		return e.AlbumTitle()
	}
	return e.Album
}

// AlbumTitle and AlbumSub name a library album by its folders: the album,
// and its artist and year.
func (e logEntry) AlbumTitle() string {
	title := path.Base(e.Album)
	if m := yearFolder.FindStringSubmatch(title); m != nil {
		return m[2]
	}
	return title
}

func (e logEntry) AlbumSub() string {
	parts := strings.Split(e.Album, "/")
	if len(parts) != 3 {
		return path.Dir(e.Album)
	}
	sub := parts[1]
	if m := yearFolder.FindStringSubmatch(parts[2]); m != nil {
		sub += " · " + m[1]
	}
	return sub
}

// changeGroup is one tag change made to one or more files.
type changeGroup struct {
	Tag, From, To string
	Files         []string
}

// Label names the tag as the pages do, e.g. "Album artist" for
// ALBUMARTIST.
func (c changeGroup) Label() string {
	if l, ok := tagLabels[c.Tag]; ok {
		return l
	}
	return c.Tag
}

// tagLabels name the tags the pages show.
var tagLabels = func() map[string]string {
	m := map[string]string{"TITLE": "Title", "TRACKNUMBER": "Track number", "DISCNUMBER": "Disc number"}
	for _, c := range albumColumns {
		m[c.Tag] = c.Label
	}
	for _, f := range mbFields {
		if _, ok := m[f.Tag]; !ok {
			m[f.Tag] = f.Label
		}
	}
	return m
}()

// logDays groups entries by day and merges routine entries in a row with
// the same title into one.
func logDays(entries []logEntry, now time.Time) []logDay {
	var days []logDay
	today := now.Format("2006-01-02")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	for _, e := range entries {
		label := e.Time.Format("Monday, 2 January 2006")
		switch e.Time.Format("2006-01-02") {
		case today:
			label = "Today"
		case yesterday:
			label = "Yesterday"
		}
		if len(days) == 0 || days[len(days)-1].Label != label {
			days = append(days, logDay{Label: label})
		}
		d := &days[len(days)-1]
		if n := len(d.Entries); e.Routine && n > 0 && d.Entries[n-1].Routine && d.Entries[n-1].Title == e.Title {
			prev := &d.Entries[n-1]
			prev.Count++
			prev.Times = append(prev.Times, e.Time)
			continue
		}
		e.Count, e.Times = 1, []time.Time{e.Time}
		d.Entries = append(d.Entries, e)
	}
	return days
}

func (u *UI) auditLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v := logView{AlbumID: q.Get("album")}
	v.Offset, _ = strconv.Atoi(q.Get("offset"))
	v.Offset = max(v.Offset, 0)

	query := audit.Query{AlbumID: v.AlbumID, Offset: v.Offset, Limit: logPageSize}
	link := func(kind string, offset int) string {
		p := url.Values{}
		if kind != "" {
			p.Set("kind", kind)
		}
		if v.AlbumID != "" {
			p.Set("album", v.AlbumID)
		}
		if offset > 0 {
			p.Set("offset", strconv.Itoa(offset))
		}
		if len(p) == 0 {
			return "/ui/log"
		}
		return "/ui/log?" + p.Encode()
	}
	kind := q.Get("kind")
	for _, k := range logKinds {
		if k.Key == kind {
			query.Actions = k.Actions
		}
		v.Kinds = append(v.Kinds, logKind{Key: k.Key, Label: k.Label, URL: link(k.Key, 0), Selected: k.Key == kind})
	}

	records, more, err := u.app.AuditLog(query)
	if err != nil {
		v.Error = err.Error()
	}
	// Albums still among the downloads are linked, and named even in events
	// from before their folder existed, such as a queued download.
	downloaded := map[string]string{}
	for _, a := range u.app.Albums() {
		downloaded[a.ID] = a.Dir
	}
	// Albums that have left the downloads are named by their jobs.
	jobNames := map[string]string{}
	for _, j := range u.app.Jobs() {
		if _, ok := jobNames[j.AlbumID]; !ok && (j.Title != "" || j.Dir != "") {
			jobNames[j.AlbumID] = j.Name()
		}
	}
	var entries []logEntry
	undone := map[string]bool{}
	for _, rec := range records {
		e := logEntryOf(rec)
		if !e.Undoes.IsZero() {
			undone[e.Undoes.UTC().Format(time.RFC3339Nano)] = true
		}
		if strings.HasPrefix(rec.Action, "library.") && u.app.LibraryReadOnly() {
			e.UndoAt = ""
		}
		dir, ok := downloaded[e.AlbumID]
		e.AlbumLink = ok
		if e.Album == "" {
			e.Album = cmp.Or(dir, jobNames[e.AlbumID])
		}
		entries = append(entries, e)
		if v.Album == "" && e.AlbumID == v.AlbumID {
			v.Album = e.Album
		}
	}
	for i := range entries {
		entries[i].Undone = undone[entries[i].UndoAt]
	}
	v.Days = logDays(entries, time.Now())
	if more {
		v.Older = link(kind, v.Offset+logPageSize)
	}
	if v.Offset > 0 {
		v.Newer = link(kind, max(v.Offset-logPageSize, 0))
	}
	u.render(w, http.StatusOK, "log", v)
}

// logEntryOf turns a record into a readable entry. Data that does not
// decode as expected, e.g. from a later version of taki, is left out
// rather than failing the page.
func logEntryOf(r audit.Record) logEntry {
	e := logEntry{
		Time: r.Time.Local(), Title: r.Action, Via: r.Via, Remote: remoteLabel(r.Remote), User: r.User,
		AlbumID: r.AlbumID, Album: r.Album, JobID: r.JobID, Error: r.Error,
	}
	line := func(format string, args ...any) { e.Lines = append(e.Lines, fmt.Sprintf(format, args...)) }
	if app.Undoable(r.Action) && r.Error == "" {
		e.UndoAt = r.Time.UTC().Format(time.RFC3339Nano)
	}
	var undo struct{ Undoes time.Time }
	if json.Unmarshal(r.Data, &undo) == nil && !undo.Undoes.IsZero() {
		e.Undoes = undo.Undoes.Local()
	}
	switch {
	case strings.HasPrefix(r.Action, "download."):
		e.Icon = "download"
	case strings.HasSuffix(r.Action, "tags.set"), strings.HasSuffix(r.Action, "tracks.set"), r.Action == "rules.applied":
		e.Icon = "tag"
	case strings.Contains(r.Action, "cover"):
		e.Icon = "image"
	case r.Action == "library.renamed":
		e.Icon = "rename"
	case r.Action == "library.folder-removed":
		e.Icon = "move"
	case r.Action == "album.moved", r.Action == "library.moved":
		e.Icon = "move"
	case r.Action == "rules.changed":
		e.Icon = "rules"
	case strings.HasPrefix(r.Action, "arl."):
		e.Icon = "key"
	default:
		e.Icon = "dot"
	}

	switch r.Action {
	case "download.queued":
		e.Title = "Download queued"
		var d struct{ BPM, Genre, Waiting bool }
		if json.Unmarshal(r.Data, &d) == nil {
			if d.Waiting {
				e.Title = "Download saved for later"
				line("Starts once the Deezer ARL can download FLAC")
			}
			var extras []string
			if d.BPM {
				extras = append(extras, "BPM")
			}
			if d.Genre {
				extras = append(extras, "genre")
			}
			if len(extras) > 0 {
				line("With %s from godeez", strings.Join(extras, " and "))
			}
		}
	case "download.cancelled":
		e.Title = "Download removed before it started"
	case "download.dismissed":
		e.Title = "Failed download dismissed"
	case "download.finished":
		e.Title = "Download finished"
		if r.Error != "" {
			e.Title = "Download failed"
		}
		var d struct {
			Dir           string
			VerifiedFiles int
			CoverFile     string
		}
		if json.Unmarshal(r.Data, &d) == nil {
			if r.Error == "" {
				line("%s passed flac --test", plural(d.VerifiedFiles, "file"))
			}
			if d.CoverFile != "" {
				line("Cover saved as %s", d.CoverFile)
			}
		}
	case "tags.set", "tracks.set", "rules.applied", "library.tags.set", "library.tracks.set":
		e.Title = map[string]string{"tags.set": "Album tags changed", "tracks.set": "Tracks changed", "rules.applied": "Name rules applied",
			"library.tags.set": "Album tags changed", "library.tracks.set": "Tracks changed"}[r.Action]
		var d struct {
			Changes []app.TagChange
			Renames []app.Rename
		}
		if json.Unmarshal(r.Data, &d) == nil {
			e.Changes = groupChanges(d.Changes)
			e.Renames = d.Renames
			if len(d.Changes) == 0 && len(d.Renames) == 0 {
				line("Nothing changed")
			}
		}
	case "cover.set", "library.cover.set":
		e.Title = "Cover replaced"
		var d struct {
			From          []string
			To            string
			MIME          string
			Width, Height int
			Size          int
			Files         int
			CoverFile     string
		}
		if json.Unmarshal(r.Data, &d) == nil {
			switch {
			case len(d.From) == 0:
				e.Title = "Cover added"
			case len(d.From) == 1 && d.From[0] == d.To:
				e.Title = "Cover set again"
			case len(d.From) > 1:
				e.Title = fmt.Sprintf("Cover unified (there were %d different ones)", len(d.From))
			}
			summary := fmt.Sprintf("%d×%d %s, %s, on %s", d.Width, d.Height, strings.ToUpper(strings.TrimPrefix(d.MIME, "image/")), humanBytes(d.Size), plural(d.Files, "track"))
			if d.CoverFile != "" {
				summary += " · saved as " + d.CoverFile
			}
			line("%s", summary)
		}
	case "album.moved":
		e.Title = "Moved to the library"
		var d struct {
			From, To   string
			Renames    []app.Rename
			CoverFile  string
			ReplayGain string
		}
		if json.Unmarshal(r.Data, &d) == nil {
			e.MovedTo = d.To
			e.Renames = d.Renames
			if d.CoverFile != "" {
				line("With %s", d.CoverFile)
			}
			switch rg := d.ReplayGain; {
			case rg == "added":
				line("ReplayGain added")
			case rg == "present":
				line("ReplayGain kept: the tracks had it already")
			case strings.HasPrefix(rg, "failed: "):
				line("ReplayGain left out: %s", strings.TrimPrefix(rg, "failed: "))
			}
		}
	case "library.replaygain":
		e.Title, e.Icon = "ReplayGain added", "tag"
		var d struct{ Tracks int }
		if json.Unmarshal(r.Data, &d) == nil && d.Tracks > 0 {
			line("To %s", plural(d.Tracks, "track"))
		}
	case "library.folder-removed":
		e.Title = "Empty folder removed"
		var d struct{ Folder string }
		if json.Unmarshal(r.Data, &d) == nil {
			line("%s", d.Folder)
		}
	case "library.moved":
		e.Title = "Folder moved"
		var d struct{ From, To string }
		if json.Unmarshal(r.Data, &d) == nil {
			line("From %s", d.From)
		}
	case "library.renamed":
		e.Title = "Files renamed"
		var d struct{ Renames []app.Rename }
		if json.Unmarshal(r.Data, &d) == nil {
			e.Renames = d.Renames
		}
	case "library.cover-saved":
		e.Title = "Cover file saved"
		var d struct {
			CoverFile string
			Size      int
		}
		if json.Unmarshal(r.Data, &d) == nil && d.CoverFile != "" {
			line("The tracks' cover saved as %s, %s", d.CoverFile, humanBytes(d.Size))
		}
	case "download-options.changed":
		e.Title, e.Icon = "Download options changed", "rules"
		var d struct{ From, To app.DownloadOptions }
		if json.Unmarshal(r.Data, &d) == nil {
			onOff := map[bool]string{true: "on", false: "off"}
			if d.From.Genre != d.To.Genre {
				line("Tagging the genre turned %s", onOff[d.To.Genre])
			}
			if d.From.BPM != d.To.BPM {
				line("Tagging BPM and key turned %s", onOff[d.To.BPM])
			}
		}
	case "rules.changed":
		e.Title = "Name rules changed"
		var d struct{ From, To app.Rules }
		if json.Unmarshal(r.Data, &d) == nil {
			e.Lines = rulesDiff(d.From, d.To)
		}
	case "arl.set":
		e.Title = "Deezer ARL saved"
		var d struct {
			AccountID   int64
			AccountName string
		}
		if json.Unmarshal(r.Data, &d) == nil {
			line("Account %s (%d)", d.AccountName, d.AccountID)
		}
	case "arl.deleted":
		e.Title = "Deezer ARL removed"
	case "arl.verdict":
		var d struct{ From, To, Message, AccountName string }
		if json.Unmarshal(r.Data, &d) != nil {
			e.Title = "Deezer login checked"
			break
		}
		switch d.To {
		case "valid":
			if d.From == "unchecked" || d.From == "" {
				e.Title, e.Routine = "Deezer login checked", true
			} else {
				e.Title = "Deezer login works again"
			}
		case "rejected":
			e.Title, e.Alert = "Deezer rejected the ARL", true
			line("It is invalid or expired; downloads are paused until it is renewed in the settings")
		case "no-premium":
			e.Title, e.Alert = "The Deezer account cannot download FLAC", true
		case "unchecked":
			e.Title, e.Routine = "Deezer login not checked yet", true
		default:
			e.Title = "Deezer login: " + d.To
		}
		if d.Message != "" && d.To != "rejected" {
			line("%s", d.Message)
		}
	}
	// An entry that changed nothing has nothing to undo.
	if e.UndoAt != "" && r.Action != "library.moved" && len(e.Changes) == 0 && len(e.Renames) == 0 {
		e.UndoAt = ""
	}
	return e
}

// undo reverts a change of the log; the page then reloads to show the
// undo on top.
func (u *UI) undo(w http.ResponseWriter, r *http.Request) {
	at, err := time.Parse(time.RFC3339Nano, r.FormValue("at"))
	if err != nil {
		u.fail(w, &app.Error{Kind: app.Invalid, Msg: "invalid change time"}, "")
		return
	}
	msg, err := u.app.Undo(r.Context(), at)
	if err != nil {
		u.fail(w, err, "")
		return
	}
	w.Header().Set("HX-Refresh", "true")
	_, _ = fmt.Fprintf(w, `<span class="good">✓ %s</span>`, template.HTMLEscapeString(msg))
}

// remoteLabel is the address a change came from, or "" for this machine,
// which is not worth showing on every entry.
func remoteLabel(remote string) string {
	host := remote
	if h, _, err := net.SplitHostPort(remote); err == nil {
		host = h
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return ""
	}
	return remote
}

// groupChanges merges changes of the same tag from and to the same values,
// e.g. a genre set on every track, keeping the first-seen order.
func groupChanges(changes []app.TagChange) []changeGroup {
	var out []changeGroup
	for _, c := range changes {
		i := slices.IndexFunc(out, func(g changeGroup) bool { return g.Tag == c.Tag && g.From == c.From && g.To == c.To })
		if i < 0 {
			out = append(out, changeGroup{Tag: c.Tag, From: c.From, To: c.To})
			i = len(out) - 1
		}
		out[i].Files = append(out[i].Files, c.File)
	}
	return out
}

// rulesDiff describes how the name rules changed.
func rulesDiff(from, to app.Rules) []string {
	var out []string
	for _, list := range []struct {
		label    string
		from, to []app.Alias
	}{{"Genre", from.Genres, to.Genres}, {"Artist", from.Artists, to.Artists}} {
		for _, a := range list.to {
			if !slices.Contains(list.from, a) {
				out = append(out, fmt.Sprintf("%s rule added: %s → %s", list.label, a.From, a.To))
			}
		}
		for _, a := range list.from {
			if !slices.Contains(list.to, a) {
				out = append(out, fmt.Sprintf("%s rule removed: %s → %s", list.label, a.From, a.To))
			}
		}
	}
	onOff := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	if from.NormalizeFeat != to.NormalizeFeat {
		out = append(out, "Normalising “feat.” turned "+onOff(to.NormalizeFeat))
	}
	if from.AutoApply != to.AutoApply {
		out = append(out, "Applying rules after downloads turned "+onOff(to.AutoApply))
	}
	return out
}
