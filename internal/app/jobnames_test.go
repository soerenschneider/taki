package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/soerenschneider/taki/internal/audit"
	"github.com/soerenschneider/taki/internal/deezer"
)

// A queued job is named by Deezer, so it keeps a name once its album has
// left the downloads.
func TestNameJob(t *testing.T) {
	a := &App{jobs: map[string]*Job{"j": {ID: "j", AlbumID: "13304751"}}}
	a.deezer = fakeAlbums(t, []deezer.Album{{ID: 13304751, Title: "Magma", Link: "https://www.deezer.com/album/13304751",
		Cover: "https://e.example/m.jpg", Artist: deezer.AlbumArtist{Name: "Gojira"}}}, nil)
	a.nameJob("j", "13304751")
	j := a.jobs["j"]
	if j.Artist != "Gojira" || j.Title != "Magma" || j.Cover == "" || j.Name() != "Gojira - Magma" {
		t.Fatalf("job %+v", j)
	}
	// Without a name from Deezer: the folder, else the ID.
	if n := (Job{AlbumID: "1", Dir: "A - B"}).Name(); n != "A - B" {
		t.Errorf("by folder: %q", n)
	}
	if n := (Job{AlbumID: "1"}).Name(); n != "Deezer album 1" {
		t.Errorf("by ID: %q", n)
	}
}

// Jobs kept from before they had names get them from the audit log, once.
func TestNameJobsFromAudit(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "jobs.json")
	a := &App{jobsPath: path, jobs: map[string]*Job{}, queue: make(chan string, 4)}
	withAudit(t, a)
	a.audit.Write(ctx, audit.Event{Action: "download.finished", AlbumID: "1", Album: "Gojira - Magma", Data: map[string]any{"dir": "Gojira - Magma"}})
	a.audit.Write(ctx, audit.Event{Action: "album.moved", AlbumID: "1", Album: "Gojira - Magma", Data: map[string]any{"from": "Gojira - Magma", "to": "Metal/Gojira/2016 - Magma"}})
	a.audit.Write(ctx, audit.Event{Action: "album.moved", AlbumID: "2", Album: "X - Y", Error: "in the way", Data: map[string]any{"to": "Metal/X/Y"}})
	a.jobs["old"] = &Job{ID: "old", AlbumID: "1", Status: Succeeded}
	a.jobs["failed"] = &Job{ID: "failed", AlbumID: "2", Status: Succeeded}
	a.saveJobs()

	b := &App{jobsPath: path, jobs: map[string]*Job{}, queue: make(chan string, 4), audit: a.audit}
	b.loadJobs()
	if j := b.jobs["old"]; j.Dir != "Gojira - Magma" || j.MovedTo != "Metal/Gojira/2016 - Magma" {
		t.Fatalf("named from the audit log: %+v", j)
	}
	// A move that failed did not move it anywhere.
	if j := b.jobs["failed"]; j.Dir != "X - Y" || j.MovedTo != "" {
		t.Fatalf("after a failed move: %+v", j)
	}
}
