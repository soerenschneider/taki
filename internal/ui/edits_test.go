package ui

import (
	"net/url"
	"testing"

	"github.com/soerenschneider/taki/internal/app"
)

func TestParseEditsPerTrackArtist(t *testing.T) {
	tracks := []app.Track{
		{File: "A/01 - One.flac", Tags: map[string][]string{"TITLE": {"One"}, "TRACKNUMBER": {"1"}, "ARTIST": {"Bonobo"}, "GENRE": {"Electronic"}}},
		{File: "A/02 - Two.flac", Tags: map[string][]string{"TITLE": {"Two"}, "TRACKNUMBER": {"2"}, "ARTIST": {"Bonobo"}, "GENRE": {"Electronic"}}},
	}
	form := func(artist1, artist2, genre1, genre2 string) url.Values {
		f := url.Values{
			"file":   {"A/01 - One.flac", "A/02 - Two.flac"},
			"title":  {"One", "Two"},
			"number": {"1", "2"},
		}
		for _, c := range albumColumns {
			f["tag."+c.Tag] = []string{"", ""}
		}
		f["tag.ARTIST"] = []string{artist1, artist2}
		f["tag.GENRE"] = []string{genre1, genre2}
		return f
	}

	t.Run("one track's artist", func(t *testing.T) {
		edits, tags, err := parseEdits(form("Bonobo", "Bonobo feat. Andreya Triana", "Electronic", "Electronic"), tracks)
		if err != nil {
			t.Fatal(err)
		}
		if len(tags) != 0 || len(edits) != 1 {
			t.Fatalf("got edits %v, tags %v", edits, tags)
		}
		e := edits["A/02 - Two.flac"]
		if e.Artist == nil || *e.Artist != "Bonobo feat. Andreya Triana" || e.Title != nil || e.Number != nil {
			t.Fatalf("got %+v", e)
		}
	})

	t.Run("the same artist on every track is album-wide", func(t *testing.T) {
		edits, tags, err := parseEdits(form("Floating Points", "Floating Points", "Electronic", "Electronic"), tracks)
		if err != nil || len(edits) != 0 || tags["ARTIST"] != "Floating Points" {
			t.Fatalf("got edits %v, tags %v, %v", edits, tags, err)
		}
	})

	t.Run("album-wide columns still refuse partial edits", func(t *testing.T) {
		if _, _, err := parseEdits(form("Bonobo", "Bonobo", "Electronic", "Downtempo"), tracks); err == nil {
			t.Fatal("a genre changed on one track only was accepted")
		}
	})
}
