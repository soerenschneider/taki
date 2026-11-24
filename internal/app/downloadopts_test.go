package app

import (
	"context"
	"testing"

	"github.com/soerenschneider/taki/internal/audit"
)

func TestDownloadDefaults(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	a := &App{deezerDir: dir}
	withAudit(t, a)
	if got := a.DownloadDefaults(); got != (DownloadOptions{}) {
		t.Fatalf("defaults before saving: %+v", got)
	}
	want := DownloadOptions{Genre: true}
	if err := a.SetDownloadDefaults(ctx, want); err != nil {
		t.Fatal(err)
	}
	// Saving the same again records nothing.
	if err := a.SetDownloadDefaults(ctx, want); err != nil {
		t.Fatal(err)
	}
	records, _, err := a.audit.Read(audit.Query{Actions: []string{"download-options.changed"}})
	if err != nil || len(records) != 1 {
		t.Fatalf("%d records, %v", len(records), err)
	}
	// Kept across restarts.
	if got := (&App{deezerDir: dir}).DownloadDefaults(); got != want {
		t.Fatalf("after a restart: %+v", got)
	}
}
