package app

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/soerenschneider/taki/internal/audit"
	"github.com/soerenschneider/taki/internal/credentials"
	"github.com/soerenschneider/taki/internal/library"
)

func TestMetrics(t *testing.T) {
	a, _ := fixApp(t) // one library album, with issues
	dl := t.TempDir()
	lib, err := library.Open(dl)
	if err != nil {
		t.Fatal(err)
	}
	for id, dir := range map[string]string{"1": "A - One", "2": "B - Two"} {
		if err := os.MkdirAll(filepath.Join(dl, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := lib.Record(id, dir); err != nil {
			t.Fatal(err)
		}
	}
	finished := time.Now().Add(-2 * time.Hour)
	a.library = lib
	if a.creds, err = credentials.Open(filepath.Join(t.TempDir(), "arl.json"), ""); err != nil {
		t.Fatal(err)
	}
	a.jobs = map[string]*Job{
		"j1": {ID: "j1", AlbumID: "1", Status: Succeeded, FinishedAt: &finished},
		"j2": {ID: "j2", AlbumID: "3", Status: Queued},
	}
	mon := &recorder{}
	a.monitor = mon
	a.record(context.Background(), audit.Event{Action: "library.moved"}, errors.New("in the way"))
	a.record(context.Background(), audit.Event{Action: "tags.set"}, nil)

	m := a.Metrics()
	if m.Pending != 2 || m.OldestPending < 2*time.Hour || m.OldestPending > 3*time.Hour {
		t.Errorf("pending %d, oldest %s", m.Pending, m.OldestPending)
	}
	if m.Jobs[Queued] != 1 || m.Jobs[Running] != 0 {
		t.Errorf("jobs %v", m.Jobs)
	}
	// Only failed changes reach the monitor.
	if !slices.Equal(mon.failed, []string{"library.moved"}) {
		t.Errorf("failed changes %v", mon.failed)
	}
	l := m.Library
	if l == nil || l.Albums != 1 || l.Tracks != 2 || l.WithIssues != 1 || l.Issues["names"] != 1 || l.Issues["cover"] != 1 || l.ScannedAt.IsZero() {
		t.Fatalf("library %+v", l)
	}
	if _, ok := l.Issues["duplicate"]; !ok {
		t.Error("kinds without issues are left out")
	}
	if m.ARL != ARLUnchecked {
		t.Errorf("ARL %q", m.ARL)
	}
	if m.NewReleases != nil {
		t.Error("new release metrics without checks")
	}
}

// Metrics reuse the latest library check instead of checking the whole
// library on every scrape.
func TestMetricsReuseLibraryCheck(t *testing.T) {
	a, _ := fixApp(t)
	if a.creds, _ = credentials.Open(filepath.Join(t.TempDir(), "arl.json"), ""); a.creds == nil {
		t.Fatal("no credentials store")
	}
	a.jobs = map[string]*Job{}

	// Without a check so far, the first scrape checks once.
	if m := a.Metrics(); m.Library == nil || m.Library.Albums != 1 {
		t.Fatalf("first scrape: %+v", m.Library)
	}

	// The library grows; scrapes keep the counts of the latest check.
	d := filepath.Join(a.catalog.Root(), "Jazz", "X", "2000 - Y")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTaggedFLAC(t, filepath.Join(d, "01.flac"), map[string]string{"TITLE": "x"}, nil)
	scanLibrary(t, a)
	m := a.Metrics()
	if m.Library.Albums != 1 {
		t.Fatalf("a scrape checked the library again: %d albums", m.Library.Albums)
	}
	// The index's scan time is read at once all the same.
	if m.Library.ScannedAt != a.catalog.State().ScannedAt {
		t.Error("stale scan time")
	}

	// The next check, e.g. when a library page is shown, updates them.
	if _, err := a.LibraryReport(); err != nil {
		t.Fatal(err)
	}
	if m := a.Metrics(); m.Library.Albums != 2 {
		t.Fatalf("after a check: %d albums", m.Library.Albums)
	}
}

// recorder is a Monitor that records what it is told.
type recorder struct {
	downloads []bool
	failed    []string
}

func (r *recorder) DownloadFinished(ok bool)   { r.downloads = append(r.downloads, ok) }
func (r *recorder) ChangeFailed(action string) { r.failed = append(r.failed, action) }

// Every action the code records is in Actions, so that metrics count its
// failures from the start: Action fields of audit events, and the actions
// of albumFiles.event, which have a "library." form too.
func TestActionsComplete(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.KeyValueExpr:
				if k, ok := n.Key.(*ast.Ident); ok && k.Name == "Action" {
					if lit, ok := n.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						v, _ := strconv.Unquote(lit.Value)
						found[v] = true
					}
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "event" && len(n.Args) > 0 {
					if lit, ok := n.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						v, _ := strconv.Unquote(lit.Value)
						found[v], found["library."+v] = true, true
					}
				}
			}
			return true
		})
	}
	delete(found, "library.") // the prefix albumFiles.event adds
	if len(found) < 10 {
		t.Fatalf("found only %v; does the test still find the actions?", found)
	}
	for action := range found {
		if !slices.Contains(Actions, action) {
			t.Errorf("%q is recorded but not in Actions", action)
		}
	}
}

// With metrics on, the library is checked after every index, so the counts
// follow it without a library page being shown.
func TestMetricsFollowIndex(t *testing.T) {
	a, _ := fixApp(t)
	if a.creds, _ = credentials.Open(filepath.Join(t.TempDir(), "arl.json"), ""); a.creds == nil {
		t.Fatal("no credentials store")
	}
	a.jobs = map[string]*Job{}
	a.followIndex()
	if m := a.Metrics(); m.Library.Albums != 1 {
		t.Fatalf("%d albums", m.Library.Albums)
	}
	d := filepath.Join(a.catalog.Root(), "Jazz", "X", "2000 - Y")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTaggedFLAC(t, filepath.Join(d, "01.flac"), map[string]string{"TITLE": "x"}, nil)
	scanLibrary(t, a)
	if m := a.Metrics(); m.Library.Albums != 2 {
		t.Fatalf("after an index: %d albums", m.Library.Albums)
	}
}
