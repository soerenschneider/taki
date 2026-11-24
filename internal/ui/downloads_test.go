package ui

import (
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
