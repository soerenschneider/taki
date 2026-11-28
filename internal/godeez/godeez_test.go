package godeez

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseSummary(t *testing.T) {
	r := &Runner{home: "/srv/music/.taki/home"}
	root := filepath.Join(r.home, "Music", "GoDeez")
	summary := func(lines ...string) string { return strings.Join(lines, "\n") }

	t.Run("complete", func(t *testing.T) {
		res := Result{Output: summary(
			"[1/2] ✔ Downloaded: A - B",
			"[2/2] ↷ Skipped: A - C",
			"Downloaded:     1",
			"Skipped:        1",
			"Failed:         0",
			"Files saved to: "+root+"/A - Album: Live",
		)}
		if err := r.parseSummary(&res); err != nil {
			t.Fatal(err)
		}
		if res.Downloaded != 1 || res.Skipped != 1 || res.Failed != 0 || res.AlbumDir != "A - Album: Live" {
			t.Fatalf("got %+v", res)
		}
	})

	for name, out := range map[string]string{
		"no summary":      "Error: failed to authenticate",
		"missing failed":  summary("Downloaded: 1", "Skipped: 0", "Files saved to: "+root+"/X"),
		"missing dir":     summary("Downloaded: 1", "Skipped: 0", "Failed: 0"),
		"non-numeric":     summary("Downloaded: many", "Skipped: 0", "Failed: 0", "Files saved to: "+root+"/X"),
		"outside library": summary("Downloaded: 1", "Skipped: 0", "Failed: 0", "Files saved to: /etc"),
		"nested dir":      summary("Downloaded: 1", "Skipped: 0", "Failed: 0", "Files saved to: "+root+"/X/Y"),
	} {
		t.Run(name, func(t *testing.T) {
			res := Result{Output: out}
			if err := r.parseSummary(&res); err == nil {
				t.Fatalf("accepted %q as %+v", out, res)
			}
		})
	}
}

func TestNewRunnerBuiltIn(t *testing.T) {
	r, err := NewRunner("", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if r.bin != self || !slices.Equal(r.args, []string{Subcommand}) {
		t.Fatalf("built-in runner runs %s %v", r.bin, r.args)
	}

	r, err = NewRunner("/usr/local/bin/godeez", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if r.bin != "/usr/local/bin/godeez" || len(r.args) != 0 {
		t.Fatalf("binary runner runs %s %v", r.bin, r.args)
	}
}

func TestRealPaths(t *testing.T) {
	r := &Runner{home: "/srv/dl/.taki/home", outputDir: "/srv/dl"}
	got := r.realPaths("Files saved to: /srv/dl/.taki/home/Music/GoDeez/A - B")
	if want := "Files saved to: /srv/dl/A - B"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
