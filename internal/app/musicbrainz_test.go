package app

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/soerenschneider/taki/internal/musicbrainz"
)

// The fixture is a real MusicBrainz response: Orbit Culture, "Death Above
// Life", the 10-track digital release.
func loadRelease(t *testing.T) *musicbrainz.Release {
	t.Helper()
	data, err := os.ReadFile("testdata/musicbrainz-release.json")
	if err != nil {
		t.Fatal(err)
	}
	var r musicbrainz.Release
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

func track(file, title, number, isrc string) Track {
	tags := map[string][]string{"TITLE": {title}, "TRACKNUMBER": {number}, "DISCNUMBER": {"1"}}
	if isrc != "" {
		tags["ISRC"] = []string{isrc}
	}
	return Track{File: file, Tags: tags}
}

func TestCandidate(t *testing.T) {
	a := testApp(t, "Melodic Death Metal/Orbit Culture")
	a.rules = Rules{Genres: []Alias{{"groove metal", "Melodic Death Metal"}}}
	rel := loadRelease(t)

	tracks := []Track{
		// Matched by ISRC although the number is wrong locally.
		track("A/01.flac", "inferna (live)", "5", "GBDHC2554901"),
		// No ISRC: matched by disc and position.
		track("A/02.flac", "Bloodhound", "2", ""),
		// Not on the release.
		track("A/99.flac", "Bonus", "99", ""),
	}
	lengths := []time.Duration{402 * time.Second, 0, 0}
	c := a.candidate(rel, tracks, lengths, "isrc")

	if c.Matched != 2 || c.TrackCount != 10 {
		t.Fatalf("matched %d of %d", c.Matched, c.TrackCount)
	}
	if p := c.Tracks[0]; !p.Matched || p.Title != "Inferna" || p.Number != 1 || p.Recording == "" || p.LengthDiff != time.Second {
		t.Fatalf("ISRC match: %+v", p)
	}
	if p := c.Tracks[1]; !p.Matched || p.Number != 2 {
		t.Fatalf("position match: %+v", p)
	}
	if c.Tracks[2].Matched {
		t.Fatal("matched a track that is not on the release")
	}

	for tag, want := range map[string]string{
		"ALBUM": "Death Above Life", "ALBUMARTIST": "Orbit Culture", "ARTIST": "Orbit Culture",
		"DATE": "2025-10-03", "ORIGINALDATE": "2025-10-03", "PUBLISHER": "Century Media",
		"MUSICBRAINZ_ALBUMID": "ccfbfc22-a488-41fa-bdc9-22d642776202", "BARCODE": "196873118383",
	} {
		if got := c.AlbumTags[tag]; got != want {
			t.Errorf("%s = %q, want %q", tag, got, want)
		}
	}
	// "groove metal" has the most votes and a rule maps it onto a genre the
	// library already has.
	if c.Genre != "Melodic Death Metal" || c.Genres[0] != "groove metal" {
		t.Fatalf("genre %q from %v", c.Genre, c.Genres)
	}
}

func TestGenreSuggestionFallsBackToTitleCase(t *testing.T) {
	a := testApp(t)
	_, g := a.genreSuggestion(loadRelease(t), Rules{})
	if g != "Groove Metal" {
		t.Fatalf("got %q", g)
	}
}
