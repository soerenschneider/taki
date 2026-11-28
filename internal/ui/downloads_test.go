package ui

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"testing"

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
