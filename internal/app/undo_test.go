package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soerenschneider/taki/internal/audit"
	"github.com/soerenschneider/taki/internal/library"
)

// withAudit gives a an audit log, which Undo reads.
func withAudit(t *testing.T, a *App) {
	t.Helper()
	l, err := audit.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	})
	a.audit = l
}

// lastChange is the time of the newest log record of action.
func lastChange(t *testing.T, a *App, action string) time.Time {
	t.Helper()
	records, _, err := a.audit.Read(audit.Query{Actions: []string{action}, Limit: 1})
	if err != nil || len(records) == 0 {
		t.Fatalf("no %s in the log: %v", action, err)
	}
	return records[0].Time
}

func TestUndoLibraryTags(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)
	withMetaflac(t, a)
	withAudit(t, a)
	tags := func() []Track {
		t.Helper()
		tracks, err := a.LibraryTracks(ctx, fixAlbum)
		if err != nil {
			t.Fatal(err)
		}
		return tracks
	}
	before := names(t, dir)

	// A new artist renames the files, too.
	if _, err := a.UpdateLibraryMetadata(ctx, fixAlbum, map[string]string{"ARTIST": "Simon Green", "ALBUMARTIST": "Simon Green"}); err != nil {
		t.Fatal(err)
	}
	if slices.Equal(names(t, dir), before) {
		t.Fatal("the change renamed nothing")
	}
	at := lastChange(t, a, "library.tags.set")
	msg, err := a.Undo(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "back") {
		t.Errorf("message: %q", msg)
	}
	if got := names(t, dir); !slices.Equal(got, before) {
		t.Fatalf("files after the undo: %v", got)
	}
	if got := tags(); got[0].Tag("ARTIST") != "Bonobo" || got[1].Tag("ALBUMARTIST") != "Bonobo" {
		t.Fatalf("tags after the undo: %+v", got)
	}
	// The undo is logged, naming the change it undid.
	records, _, _ := a.audit.Read(audit.Query{Limit: 1})
	if !strings.Contains(string(records[0].Data), `"undoes":"`+at.Format(time.RFC3339Nano)) {
		t.Fatalf("undo record: %s", records[0].Data)
	}
	// Twice is refused: the files no longer hold what the change set.
	if _, err := a.Undo(ctx, at); KindOf(err) != Conflict {
		t.Fatalf("undid twice: %v", err)
	}

	// A later edit is never overwritten.
	if _, err := a.UpdateLibraryMetadata(ctx, fixAlbum, map[string]string{"GENRE": "Downtempo"}); err != nil {
		t.Fatal(err)
	}
	at = lastChange(t, a, "library.tags.set")
	if _, err := a.UpdateLibraryMetadata(ctx, fixAlbum, map[string]string{"GENRE": "Jazz"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Undo(ctx, at); KindOf(err) != Conflict || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("undid a change edited since: %v", err)
	}
	if got := tags(); got[0].Tag("GENRE") != "Jazz" {
		t.Fatalf("a refused undo changed the genre to %q", got[0].Tag("GENRE"))
	}

	a.readOnly = true
	if _, err := a.Undo(ctx, lastChange(t, a, "library.tags.set")); KindOf(err) != Conflict || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("undid in a read-only library: %v", err)
	}
}

func TestUndoFolderMove(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)
	withCollection(t, a)
	withMetaflac(t, a)
	withAudit(t, a)
	if _, err := a.UpdateLibraryMetadata(ctx, fixAlbum, map[string]string{"GENRE": "Downtempo"}); err != nil {
		t.Fatal(err)
	}
	scanLibrary(t, a)
	if _, err := a.FixLibraryAlbum(ctx, fixAlbum, FixFolder); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the folder was not moved")
	}
	if _, err := a.Undo(ctx, lastChange(t, a, "library.moved")); err != nil {
		t.Fatal(err)
	}
	if got := names(t, dir); len(got) != 2 {
		t.Fatalf("moved back: %v", got)
	}
	if _, err := os.Stat(filepath.Join(a.catalog.Root(), "Downtempo")); !os.IsNotExist(err) {
		t.Fatal("the emptied folders are left")
	}
}

func TestUndoDownloadTags(t *testing.T) {
	ctx := context.Background()
	dl := t.TempDir()
	lib, err := library.Open(dl)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dl, "Bonobo - Black Sands"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTaggedFLAC(t, filepath.Join(dl, "Bonobo - Black Sands", "01 - Bonobo - Prelude.flac"),
		map[string]string{"TRACKNUMBER": "1", "TITLE": "Prelude", "ALBUMARTIST": "Bonobo", "GENRE": "Electronic"}, nil)
	if err := lib.Record("302127", "Bonobo - Black Sands"); err != nil {
		t.Fatal(err)
	}
	a := &App{library: lib, jobs: map[string]*Job{}, moving: map[string]bool{}}
	withMetaflac(t, a)
	withAudit(t, a)
	if _, err := a.UpdateMetadata(ctx, "302127", map[string]string{"GENRE": "Downtempo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Undo(ctx, lastChange(t, a, "tags.set")); err != nil {
		t.Fatal(err)
	}
	tracks, err := a.Tracks(ctx, "302127")
	if err != nil || tracks[0].Tag("GENRE") != "Electronic" {
		t.Fatalf("after the undo: %+v %v", tracks, err)
	}
	if _, err := a.Undo(ctx, time.Now()); KindOf(err) != NotFound {
		t.Fatalf("undid a change that is not in the log: %v", err)
	}
}
