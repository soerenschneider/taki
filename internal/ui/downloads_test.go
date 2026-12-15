package ui

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/soerenschneider/taki/internal/app"
)

func TestJobProblem(t *testing.T) {
	for out, want := range map[string]string{
		"Downloading track 3/12 ...\nError: track 3 is not available in FLAC": "track 3 is not available in FLAC",
		"Downloaded: 11\nSkipped: 0\nFailed: 1\nTrack 7 failed: no FLAC":      "Track 7 failed: no FLAC",
		"Downloaded: 12\nSkipped: 0\nFailed: 0":                               "the files did not pass flac --test",
		"":                                                                    "the files did not pass flac --test",
	} {
		j := app.Job{Output: out, Error: "the files did not pass flac --test"}
		if got := jobProblem(j); got != want {
			t.Errorf("jobProblem(%q) = %q, want %q", out, got, want)
		}
	}
}

func TestRenderAddsBasePath(t *testing.T) {
	u := &UI{tmpl: template.Must(template.New("t").Parse(
		`<a href="/ui/x">{{.}}</a><img src="/albums/1/covers/2"><b hx-post="/ui/y" hx-target="#z"></b><a href="https://www.deezer.com/album/1"></a><a href="//cdn/x"></a>`)),
		base: "/taki"}
	rec := httptest.NewRecorder()
	u.render(rec, http.StatusOK, "t", ` href="/ui/text"`)
	want := `<a href="/taki/ui/x"> href=&#34;/ui/text&#34;</a><img src="/taki/albums/1/covers/2"><b hx-post="/taki/ui/y" hx-target="#z"></b><a href="https://www.deezer.com/album/1"></a><a href="//cdn/x"></a>`
	if got := rec.Body.String(); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestGroupJobs(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	day := 24 * time.Hour
	job := func(id string, s app.JobStatus, created time.Duration, finished *time.Time) app.Job {
		return app.Job{ID: id, Status: s, CreatedAt: now.Add(-created), FinishedAt: finished}
	}
	// Newest first, as App.Jobs returns them.
	jobs := []app.Job{
		job("waiting", app.Waiting, time.Minute, nil),
		job("queued-new", app.Queued, 2*time.Minute, nil),
		job("queued-old", app.Queued, 3*time.Minute, nil),
		job("running", app.Running, 4*time.Minute, nil),
		job("done", app.Succeeded, day, at(day)),
		job("failed-old", app.Failed, 30*day, at(30*day)),
		job("done-old", app.Succeeded, 8*day, at(8*day)),
	}
	upcoming, recent, older := groupJobs(jobs, now)

	ids := func(js []app.Job) (out []string) {
		for _, j := range js {
			out = append(out, j.ID)
		}
		return out
	}
	// In the order they start.
	if got, want := ids(upcoming), []string{"running", "queued-old", "queued-new", "waiting"}; !slices.Equal(got, want) {
		t.Errorf("upcoming %v, want %v", got, want)
	}
	// A failure stays until dealt with; a download leaves after a week.
	if got, want := ids(recent), []string{"done", "failed-old"}; !slices.Equal(got, want) {
		t.Errorf("recent %v, want %v", got, want)
	}
	if older != 1 {
		t.Errorf("older %d, want 1", older)
	}
}
