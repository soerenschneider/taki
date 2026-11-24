package ui

import (
	"testing"

	"github.com/soerenschneider/taki/internal/app"
	"github.com/soerenschneider/taki/internal/catalog"
	"github.com/soerenschneider/taki/internal/collection"
)

func TestArtistHits(t *testing.T) {
	album := func(genre, artist, folder string) app.LibraryAlbum {
		return app.LibraryAlbum{Album: catalog.Album{Path: genre + "/" + artist + "/" + folder}, Genre: genre, Artist: artist, Folder: folder}
	}
	albums := []app.LibraryAlbum{
		album("Metal", "Gojira", "2016 - Magma"),
		album("Metal", "Gojira", "2021 - Fortitude"),
		album("Progressive Metal", "Gojira", "2005 - From Mars to Sirius"),
		album("Pop", "Björk", "1995 - Post"),
		album("Rock", "Bjorn Again", "1999 - X"),
		album("Metal", "Mastodon", "2009 - Crack the Skye"),
		{Album: catalog.Album{Path: "Loose/Thing"}}, // not at genre/artist/album
	}
	hits := artistHits(albums, collection.Key("goj"))
	if len(hits) != 1 || hits[0].Name != "Gojira" || hits[0].Albums != 3 || len(hits[0].Genres) != 2 {
		t.Fatalf("goj: %+v", hits)
	}
	// Accents and case do not matter; names starting with the search first.
	var names []string
	for _, h := range artistHits(albums, collection.Key("BJ")) {
		names = append(names, h.Name)
	}
	if len(names) != 2 || names[0] != "Bjorn Again" || names[1] != "Björk" {
		t.Fatalf("bj: %v", names)
	}
	if hits := artistHits(albums, collection.Key("don")); len(hits) != 1 || hits[0].Name != "Mastodon" {
		t.Fatalf("don: %+v", hits)
	}
}

func TestGainLabels(t *testing.T) {
	for in, want := range map[string]string{
		"-4.35 dB": "−4.3 dB", "-4.36 dB": "−4.4 dB", "+2.1 dB": "+2.1 dB", "0.00 dB": "+0.0 dB",
		"3": "+3.0 dB", "": "", "loud": "loud",
	} {
		if got := gainLabel(in); got != want {
			t.Errorf("gainLabel(%q) = %q, want %q", in, got, want)
		}
	}
	track := func(gain string) catalog.Track {
		return catalog.Track{Tags: map[string][]string{"REPLAYGAIN_ALBUM_GAIN": {gain}}}
	}
	same := app.LibraryAlbum{Album: catalog.Album{Tracks: []catalog.Track{track("-10.37 dB"), track("-10.37 dB")}}}
	if got := albumGain(same); got != "−10.4 dB" {
		t.Errorf("album gain %q", got)
	}
	differ := app.LibraryAlbum{Album: catalog.Album{Tracks: []catalog.Track{track("-10.37 dB"), track("-2 dB")}}}
	missing := app.LibraryAlbum{Album: catalog.Album{Tracks: []catalog.Track{track("-10.37 dB"), {}}}}
	if albumGain(differ) != "" || albumGain(missing) != "" {
		t.Error("an album gain for tracks that do not agree")
	}
}

func TestAlbumArtistHint(t *testing.T) {
	track := func(artist, albumArtist string) app.Track {
		tags := map[string][]string{"ARTIST": {artist}}
		if albumArtist != "" {
			tags["ALBUMARTIST"] = []string{albumArtist}
		}
		return app.Track{Tags: tags}
	}
	h := albumArtistHintFor([]app.Track{track("Bonobo", ""), track("Bonobo feat. Andreya Triana", ""), track("Floating Points", "")})
	if h == nil || h.Name != "Bonobo" || h.Count != 2 || h.Total != 3 {
		t.Fatalf("hint %+v", h)
	}
	// Not with an album artist on any track, nor without a majority.
	if h := albumArtistHintFor([]app.Track{track("Bonobo", "Bonobo"), track("Bonobo", "")}); h != nil {
		t.Errorf("proposed although set: %+v", h)
	}
	if h := albumArtistHintFor([]app.Track{track("A", ""), track("B", "")}); h != nil {
		t.Errorf("proposed without a majority: %+v", h)
	}
}
