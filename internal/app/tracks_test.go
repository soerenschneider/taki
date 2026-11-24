package app

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/soerenschneider/taki/internal/library"
)

func TestPlanNames(t *testing.T) {
	t.Run("single disc", func(t *testing.T) {
		got, err := PlanNames([]TrackInfo{
			{File: "A/01. X - Inferna.flac", Artist: "Orbit Culture", Title: "Inferna", Number: 1, Disc: 1},
			{File: "A/02 - Orbit Culture - Bloodhound.flac", Artist: "Orbit Culture", Title: "Bloodhound", Number: 2, Disc: 1},
			{File: "A/x.flac", Artist: "AC/DC feat. X", Title: "Live?", Number: 3, Disc: 1},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := []Rename{{"A/01. X - Inferna.flac", "A/01 - Orbit Culture - Inferna.flac"}, {"A/x.flac", "A/03 - AC-DC feat. X - Live.flac"}}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v", got)
		}
	})

	t.Run("multi disc and wide numbers", func(t *testing.T) {
		got, err := PlanNames([]TrackInfo{
			{File: "A/a.flac", Artist: "X", Title: "One", Number: 1, Disc: 1},
			{File: "A/b.flac", Artist: "X", Title: "Hundred", Number: 100, Disc: 2},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got[0].To != "A/1-001 - X - One.flac" || got[1].To != "A/2-100 - X - Hundred.flac" {
			t.Fatalf("got %v", got)
		}
	})

	for name, tracks := range map[string][]TrackInfo{
		"missing number":   {{File: "A/a.flac", Artist: "X", Title: "One"}},
		"duplicate number": {{File: "A/a.flac", Artist: "X", Title: "One", Number: 1}, {File: "A/b.flac", Artist: "X", Title: "Two", Number: 1}},
		"empty title":      {{File: "A/a.flac", Artist: "X", Title: " ", Number: 1}},
		"empty artist":     {{File: "A/a.flac", Title: "One", Number: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := PlanNames(tracks); err == nil {
				t.Fatal("accepted")
			}
		})
	}

	t.Run("same number on different discs", func(t *testing.T) {
		if _, err := PlanNames([]TrackInfo{{File: "A/a.flac", Artist: "X", Title: "X", Number: 1, Disc: 1}, {File: "A/b.flac", Artist: "X", Title: "X", Number: 1, Disc: 2}}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("long names stay within 255 bytes", func(t *testing.T) {
		long := strings.Repeat("ä", 120) // 240 bytes: each fits, both do not
		got, err := PlanNames([]TrackInfo{{File: "A/a.flac", Artist: long, Title: long, Number: 1}})
		if err != nil {
			t.Fatal(err)
		}
		name := path.Base(got[0].To)
		if len(name) > 255 || !utf8.ValidString(name) || !strings.HasSuffix(name, ".flac") {
			t.Fatalf("%d bytes: %q", len(name), name)
		}
		// The title gets at least half the room, however long the artist.
		if _, title, _ := strings.Cut(strings.TrimPrefix(name, "01 - "), " - "); len(title) < 115 {
			t.Fatalf("title cut to %d bytes", len(title))
		}
	})
}

func TestTrackInfoArtist(t *testing.T) {
	track := Track{Tags: map[string][]string{"ARTIST": {"Bonobo feat. Andreya Triana"}, "ALBUMARTIST": {"Bonobo"}}}
	if got := track.Info().Artist; got != "Bonobo" {
		t.Errorf("the album artist names it, without featured artists: %q", got)
	}
	delete(track.Tags, "ALBUMARTIST")
	if got := track.Info().Artist; got != "Bonobo feat. Andreya Triana" {
		t.Errorf("without one, the track's own artist does: %q", got)
	}
}

func TestRenamesAfter(t *testing.T) {
	tracks := []Track{
		{File: "A/01 - Bonobo - Prelude.flac", Tags: map[string][]string{"TITLE": {"Prelude"}, "TRACKNUMBER": {"1"}, "ARTIST": {"Bonobo"}}},
		{File: "A/02 - Bonobo feat. X - Kiara.flac", Tags: map[string][]string{"TITLE": {"Kiara"}, "TRACKNUMBER": {"2"}, "ARTIST": {"Bonobo feat. X"}}},
	}
	if got := renamesAfter(tracks, map[string]string{"GENRE": "Electronic"}); got != nil {
		t.Errorf("a genre renamed files: %v", got)
	}
	got := renamesAfter(tracks, map[string]string{"ARTIST": "Simon Green"})
	want := []Rename{{"A/01 - Bonobo - Prelude.flac", "A/01 - Simon Green - Prelude.flac"}, {"A/02 - Bonobo feat. X - Kiara.flac", "A/02 - Simon Green - Kiara.flac"}}
	if !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
	// An album artist names every track, whatever its own artist.
	got = renamesAfter(tracks, map[string]string{"ALBUMARTIST": "Simon Green"})
	if !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
	named := []Track{{File: "A/02 - Bonobo - Kiara.flac", Tags: map[string][]string{"TITLE": {"Kiara"}, "TRACKNUMBER": {"2"}, "ALBUMARTIST": {"Bonobo"}}}}
	if got := renamesAfter(named, map[string]string{"ARTIST": "Bonobo feat. X"}); got != nil {
		t.Errorf("a track artist renamed a file named by the album artist: %v", got)
	}
	delete(tracks[0].Tags, "TRACKNUMBER")
	if got := renamesAfter(tracks, map[string]string{"ARTIST": "Simon Green"}); got != nil {
		t.Errorf("names planned without a track number: %v", got)
	}
}

func TestRenameFiles(t *testing.T) {
	dir := t.TempDir()
	lib, err := library.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{library: lib}
	write := func(name, data string) {
		if err := os.MkdirAll(filepath.Join(dir, "A"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "A", name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, "A", name))
		if err != nil {
			return "<missing>"
		}
		return string(b)
	}

	// Swapping two tracks' names must not overwrite either.
	write("01 - One.flac", "one")
	write("02 - Two.flac", "two")
	if err := a.renameFiles([]Rename{{"A/01 - One.flac", "A/02 - Two.flac"}, {"A/02 - Two.flac", "A/01 - One.flac"}}); err != nil {
		t.Fatal(err)
	}
	if read("01 - One.flac") != "two" || read("02 - Two.flac") != "one" {
		t.Fatalf("swap went wrong: %q %q", read("01 - One.flac"), read("02 - Two.flac"))
	}

	// A target taken by a file outside the plan is refused, and nothing moves.
	write("stray.flac", "stray")
	err = a.renameFiles([]Rename{{"A/01 - One.flac", "A/03 - Three.flac"}, {"A/02 - Two.flac", "A/stray.flac"}})
	if err == nil {
		t.Fatal("overwrote a file outside the plan")
	}
	if read("01 - One.flac") != "two" || read("02 - Two.flac") != "one" || read("stray.flac") != "stray" {
		t.Fatal("files changed although the rename was refused")
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "A"))
	for _, e := range entries {
		if e.Name()[0] == '.' {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

// ReplayGain's tags are measured, never typed in or set for a whole album.
func TestAlbumTagsRefuseMeasured(t *testing.T) {
	for _, tag := range measuredTags {
		for _, name := range []string{tag, strings.ToLower(tag)} {
			_, err := albumTags(map[string]string{name: "-3 dB"})
			if KindOf(err) != Invalid || !strings.Contains(err.Error(), "measured from the audio") {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	if _, err := albumTags(map[string]string{"GENRE": "Metal"}); err != nil {
		t.Fatal(err)
	}
}
