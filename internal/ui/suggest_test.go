package ui

import (
	"testing"

	"github.com/soerenschneider/taki/internal/app"
	"github.com/soerenschneider/taki/internal/catalog"
)

func TestSuggest(t *testing.T) {
	album := func(genre, artist, folder string) app.LibraryAlbum {
		return app.LibraryAlbum{Album: catalog.Album{Path: genre + "/" + artist + "/" + folder}, Genre: genre, Artist: artist, Folder: folder}
	}
	albums := []app.LibraryAlbum{
		album("Metal", "Gojira", "2016 - Magma"),
		album("Metal", "Gojira", "2021 - Fortitude"),
		album("Metal", "Mastodon", "2009 - Crack the Skye"),
		album("Metal", "Magmakoder", "2020 - Lava"),
		album("Pop", "Björk", "1995 - Post"),
		album("Post-Rock", "Mogwai", "1997 - Young Team"),
	}
	titles := func(s suggestions) []string {
		var out []string
		for _, a := range s.Albums {
			out = append(out, a.Title)
		}
		return out
	}

	s := suggest(albums, "mag")
	if len(s.Artists) != 1 || s.Artists[0].Name != "Magmakoder" {
		t.Errorf("mag artists: %+v", s.Artists)
	}
	if got := titles(s); len(got) != 1 || got[0] != "Magma" {
		t.Errorf("mag albums: %v", got)
	}

	// Titles starting with the search before those containing it; genres too.
	s = suggest(albums, "post")
	if got := titles(s); len(got) != 1 || got[0] != "Post" {
		t.Errorf("post albums: %v", got)
	}
	if len(s.Genres) != 1 || s.Genres[0].Name != "Post-Rock" || s.Genres[0].Albums != 1 {
		t.Errorf("post genres: %+v", s.Genres)
	}

	// Artist and title together, after title matches.
	if got := titles(suggest(albums, "gojira fort")); len(got) != 1 || got[0] != "Fortitude" {
		t.Errorf("gojira fort: %v", got)
	}
	// An artist's name alone suggests the artist, not each album.
	if s := suggest(albums, "BJORK"); len(s.Artists) != 1 || s.Artists[0].Name != "Björk" || len(s.Albums) != 0 {
		t.Errorf("BJORK: %+v", s)
	}
	if !suggest(albums, "  ").Empty() || !suggest(albums, "zzz").Empty() {
		t.Error("expected no suggestions")
	}
}

func TestHighlight(t *testing.T) {
	for _, c := range []struct{ name, query, want string }{
		{"Gojira", "goj", "<mark>Goj</mark>ira"},
		{"Crack the Skye", "SKY", "Crack the <mark>Sky</mark>e"},
		{"Björk", "bjork", "Björk"},
		{"<b>", "b", "&lt;<mark>b</mark>&gt;"},
	} {
		if got := string(highlight(c.name, c.query)); got != c.want {
			t.Errorf("highlight(%q, %q) = %q, want %q", c.name, c.query, got, c.want)
		}
	}
}
