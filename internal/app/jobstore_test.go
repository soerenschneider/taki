package app

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/soerenschneider/taki/internal/audit"
)

func TestJobsSurviveRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.json")
	newApp := func() *App {
		return &App{jobsPath: path, jobs: map[string]*Job{}, queue: make(chan string, 8)}
	}
	t0 := time.Date(2026, 10, 21, 20, 0, 0, 0, time.UTC)
	done := t0.Add(time.Minute)

	a := newApp()
	a.jobs["A"] = &Job{ID: "A", AlbumID: "1", Status: Succeeded, CreatedAt: t0, FinishedAt: &done, VerifiedFiles: 12, Output: "all 12 passed",
		Artist: "Gojira", Title: "Magma", Dir: "Gojira - Magma", MovedTo: "Metal/Gojira/2016 - Magma"}
	a.jobs["B"] = &Job{ID: "B", AlbumID: "2", Status: Running, CreatedAt: t0.Add(time.Second), StartedAt: &done}
	a.jobs["C"] = &Job{ID: "C", AlbumID: "3", Status: Queued, CreatedAt: t0.Add(2 * time.Second), actor: audit.Actor{Via: "ui", Remote: "10.0.0.2"}}
	a.jobs["D"] = &Job{ID: "D", AlbumID: "4", Status: Queued, CreatedAt: t0.Add(3 * time.Second)}
	a.saveJobs()

	b := newApp()
	b.loadJobs()
	if j := b.jobs["A"]; j == nil || j.Status != Succeeded || j.VerifiedFiles != 12 || j.Output != "all 12 passed" ||
		j.Name() != "Gojira - Magma" || j.Dir != "Gojira - Magma" || j.MovedTo != "Metal/Gojira/2016 - Magma" {
		t.Errorf("finished job: %+v", j)
	}
	if j := b.jobs["B"]; j == nil || j.Status != Failed || j.Error != interrupted || j.FinishedAt == nil {
		t.Errorf("running job: %+v", j)
	}
	if j := b.jobs["C"]; j == nil || j.Status != Queued || j.actor.Remote != "10.0.0.2" {
		t.Errorf("queued job: %+v", j)
	}
	// Queued again, oldest first.
	if first, second := <-b.queue, <-b.queue; first != "C" || second != "D" {
		t.Errorf("queue: %s, %s", first, second)
	}

	// Only the newest finished jobs are kept.
	c := newApp()
	for i := range keptJobs + 5 {
		at := t0.Add(time.Duration(i) * time.Minute)
		id := string(rune('a'+i%26)) + time.Duration(i).String()
		c.jobs[id] = &Job{ID: id, Status: Succeeded, CreatedAt: at, FinishedAt: &at}
	}
	c.saveJobs()
	d := newApp()
	d.loadJobs()
	if len(d.jobs) != keptJobs {
		t.Errorf("kept %d jobs", len(d.jobs))
	}
}
