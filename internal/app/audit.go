package app

import (
	"context"
	"slices"

	"github.com/soerenschneider/taki/internal/audit"
)

// TagChange is one tag of one file as recorded in the audit log, with the
// value before and after, so that a change can be traced and undone.
type TagChange struct {
	File string `json:"file"`
	Tag  string `json:"tag"`
	From string `json:"from"`
	To   string `json:"to"`
}

// Actions are the actions the audit log records, e.g. for metrics to
// count their failures from the start; a test keeps the list complete.
var Actions = []string{
	"album.moved", "arl.deleted", "arl.set", "arl.verdict", "cover.set",
	"download-options.changed", "download.cancelled", "download.dismissed", "download.finished", "download.queued",
	"library.cover-saved", "library.cover.set", "library.folder-removed", "library.moved",
	"library.renamed", "library.replaygain", "library.tags.set", "library.tracks.set",
	"rules.applied", "rules.changed", "tags.set", "tracks.set",
}

// Monitor is told about events as they happen, e.g. to count them as
// metrics. The app works without one.
type Monitor interface {
	// DownloadFinished is called once per finished download.
	DownloadFinished(succeeded bool)
	// ChangeFailed is called for each change recorded with an error, by
	// its audit action.
	ChangeFailed(action string)
}

// tagChanges lists the writes, keyed by file, that change a value of tracks.
func tagChanges(tracks []Track, writes map[string]map[string]string) []TagChange {
	var out []TagChange
	for _, t := range tracks {
		tags := writes[t.File]
		names := make([]string, 0, len(tags))
		for name := range tags {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if from := t.Tag(name); from != tags[name] {
				out = append(out, TagChange{File: t.File, Tag: name, From: from, To: tags[name]})
			}
		}
	}
	return out
}

// record appends e to the audit log, naming the album's folder and the
// error, if any.
func (a *App) record(ctx context.Context, e audit.Event, err error) {
	if e.AlbumID != "" && e.Album == "" && a.library != nil {
		if album, ok := a.library.Album(e.AlbumID); ok {
			e.Album = album.Dir
		}
	}
	if err != nil {
		e.Error = err.Error()
		if a.monitor != nil {
			a.monitor.ChangeFailed(e.Action)
		}
	}
	a.audit.Write(ctx, e)
}

// AuditLog returns records of the audit log, newest first, and whether there
// are more.
func (a *App) AuditLog(q audit.Query) ([]audit.Record, bool, error) {
	return a.audit.Read(q)
}
