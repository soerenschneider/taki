package ui

import (
	"testing"
	"time"

	"github.com/soerenschneider/taki/internal/app"
	"github.com/soerenschneider/taki/internal/catalog"
)

func TestLibraryTreeArtists(t *testing.T) {
	album := func(genre, artist, folder string, issues int, cover bool) app.LibraryAlbum {
		a := app.LibraryAlbum{Album: catalog.Album{Path: genre + "/" + artist + "/" + folder}, Genre: genre, Artist: artist, Folder: folder,
			Issues: make([]app.LibraryIssue, issues)}
		if cover {
			a.CoverFile = &catalog.CoverFile{ID: folder}
		}
		return a
	}
	albums := []app.LibraryAlbum{
		album("Metal", "Gojira", "2005 - From Mars to Sirius", 1, true),
		album("Metal", "Gojira", "2016 - Magma", 0, true),
		album("Metal", "Gojira", "2021 - Fortitude", 2, false),
		album("Metal", "Mastodon", "2009 - Crack the Skye", 0, false),
		{Album: catalog.Album{Path: "Metal/Loose Album"}},
		album("Pop", "Björk", "1995 - Post", 0, true),
	}
	groups := libraryTree(albums)
	if len(groups) != 2 || groups[0].Name != "Metal" || groups[1].Name != "Pop" {
		t.Fatalf("groups: %+v", groups)
	}
	metal := groups[0]
	if len(metal.Albums) != 5 || len(metal.Loose) != 1 || len(metal.ArtistCards) != 2 {
		t.Fatalf("metal: %d albums, %d loose, %+v", len(metal.Albums), len(metal.Loose), metal.ArtistCards)
	}
	gojira := metal.ArtistCards[0]
	// The newest album with a cover lends the artist its art.
	if gojira.Name != "Gojira" || gojira.Albums != 3 || gojira.Issues != 2 || gojira.Art.Title != "Magma" {
		t.Errorf("gojira: %+v", gojira)
	}
	if m := metal.ArtistCards[1]; m.Name != "Mastodon" || m.Albums != 1 || m.Art.Title != "Crack the Skye" {
		t.Errorf("mastodon: %+v", m)
	}

	at := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	added := []app.AddedAlbum{
		{Path: "Pop/Björk/1995 - Post", At: at},
		{Path: "Metal/Gojira/2016 - Magma", At: at.Add(-time.Hour)},
		{Path: "Metal/Gone/2000 - Deleted", At: at.Add(-2 * time.Hour)},
	}
	if r := recentCards(albums, added, ""); len(r) != 2 || r[0].Title != "Post" || !r[0].Added.Equal(at) || r[1].Title != "Magma" {
		t.Errorf("recent: %+v", r)
	}
	if r := recentCards(albums, added, "Metal"); len(r) != 1 || r[0].Title != "Magma" {
		t.Errorf("recent metal: %+v", r)
	}
}
