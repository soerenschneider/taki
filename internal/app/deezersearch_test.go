package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/soerenschneider/taki/internal/deezer"
	"github.com/soerenschneider/taki/internal/flac"
)

// fakeAlbums serves album searches, albums and their covers like Deezer.
// Covers are served at /img/, which the catalog takes for Deezer's image
// server.
func fakeAlbums(t *testing.T, albums []deezer.Album, image []byte) *deezer.Catalog {
	t.Helper()
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Error(err)
		}
	}
	mux.HandleFunc("GET /search/artist", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"data": []deezer.Artist{{ID: 7, Name: "Bonobo", Fans: 900}}})
	})
	mux.HandleFunc("GET /search/album", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"data": albums})
	})
	mux.HandleFunc("GET /album/{id}", func(w http.ResponseWriter, r *http.Request) {
		for _, al := range albums {
			if r.PathValue("id") == strings.TrimSpace(strings.Split(al.Link, "/")[len(strings.Split(al.Link, "/"))-1]) {
				reply(w, al)
				return
			}
		}
		reply(w, map[string]any{"error": map[string]any{"message": "no data", "code": 800}})
	})
	mux.HandleFunc("GET /img/", func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write(image); err != nil {
			t.Error(err)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	for i := range albums {
		albums[i].CoverXL = strings.ReplaceAll(albums[i].CoverXL, "IMG", srv.URL+"/img")
	}
	return &deezer.Catalog{Base: srv.URL, HTTP: srv.Client(), Images: srv.URL + "/img/"}
}

func TestSearchDeezer(t *testing.T) {
	a, _ := fixApp(t) // Bonobo's Black Sands
	a.jobs, a.moving = map[string]*Job{}, map[string]bool{}
	bonobo := deezer.AlbumArtist{ID: 7, Name: "Bonobo"}
	a.deezer = fakeAlbums(t, []deezer.Album{
		{ID: 1, Title: "Black Sands", Artist: bonobo},
		{ID: 2, Title: "Black Sands (Remixed)", Artist: bonobo},
		{ID: 3, Title: "Black Sands", Artist: deezer.AlbumArtist{Name: "Other"}},
		{ID: 4, Title: "Black Sands", Artist: bonobo, Explicit: true}, // a second listing
	}, nil)
	s, err := a.SearchDeezer(context.Background(), "black sands")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range s.Albums {
		got = append(got, r.Artist.Name+" "+r.Title+": "+r.Status)
	}
	// Remixed counts as the same album, as in discographies.
	if strings.Join(got, ", ") != "Bonobo Black Sands: library, Other Black Sands: missing" || len(s.Artists) != 1 {
		t.Fatalf("search: %q, artists %+v", got, s.Artists)
	}
	if _, err := a.SearchDeezer(context.Background(), "  "); KindOf(err) != Invalid {
		t.Fatalf("empty search: %v", err)
	}
}

func TestLibraryCoverOffer(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)
	withMetaflac(t, a)
	png := squarePNG(t, 120)
	a.deezer = fakeAlbums(t, []deezer.Album{
		{ID: 1, Title: "Black Sands (Deluxe)", Artist: deezer.AlbumArtist{Name: "Other"}, CoverXL: "IMG/other.jpg"},
		{ID: 2, Title: "Black Sands (Deluxe)", Artist: deezer.AlbumArtist{Name: "Bonobo"}, CoverXL: "IMG/bonobo.jpg"},
	}, png)

	offer, err := a.LibraryCoverOffer(ctx, fixAlbum)
	if err != nil {
		t.Fatal(err)
	}
	if offer.Album.ID != 2 {
		t.Fatalf("offered the cover of %+v", offer.Album)
	}
	// The album has issues (file names), so its cover can be set. Without
	// a flac binary, the test after writing fails; the tracks carry
	// Deezer's image by then.
	if _, err := a.UseLibraryCoverOffer(ctx, fixAlbum); err == nil || !strings.Contains(err.Error(), "failed verification") {
		t.Fatalf("expected the flac test to fail without flac: %v", err)
	}
	p, err := flac.FrontCover(filepath.Join(dir, "track1.flac"))
	if err != nil || p == nil || !bytes.Equal(p.Data, png) {
		t.Fatalf("the track's cover is not Deezer's: %v", err)
	}
}

func TestCoverOfferRefusesOtherHosts(t *testing.T) {
	a, _ := fixApp(t)
	a.deezer = fakeAlbums(t, []deezer.Album{
		{ID: 2, Title: "Black Sands", Artist: deezer.AlbumArtist{Name: "Bonobo"}, CoverXL: "https://example.com/evil.jpg"},
	}, nil)
	if _, err := a.UseLibraryCoverOffer(context.Background(), fixAlbum); err == nil || !strings.Contains(err.Error(), "not a Deezer image") {
		t.Fatalf("fetched an image from elsewhere: %v", err)
	}
}

// A single of the title track shares the album's title, with other
// artwork: the cover offer takes the album, though Deezer lists the single
// first, as for Currents' The Death We Seek.
func TestLibraryCoverOfferPrefersTheAlbum(t *testing.T) {
	a, _ := fixApp(t) // Bonobo's Black Sands, 2 tracks
	bonobo := deezer.AlbumArtist{Name: "Bonobo"}
	a.deezer = fakeAlbums(t, []deezer.Album{
		{ID: 1, Title: "Black Sands", Artist: bonobo, RecordType: "single", Tracks: 1, CoverXL: "IMG/single.jpg"},
		{ID: 2, Title: "Black Sands", Artist: bonobo, RecordType: "album", Tracks: 2, CoverXL: "IMG/album.jpg"},
		{ID: 3, Title: "Black Sands", Artist: bonobo, RecordType: "album", Tracks: 14, CoverXL: "IMG/deluxe.jpg"},
	}, nil)
	offer, err := a.LibraryCoverOffer(context.Background(), fixAlbum)
	if err != nil {
		t.Fatal(err)
	}
	if offer.Album.ID != 2 {
		t.Fatalf("offered %d, want the album with as many tracks", offer.Album.ID)
	}
}

func TestReleaseLikeness(t *testing.T) {
	album := deezer.Album{RecordType: "album", Tracks: 10, ReleaseDate: "2023-05-05"}
	single := deezer.Album{RecordType: "single", Tracks: 1, ReleaseDate: "2022-08-31"}
	if releaseLikeness(album, 10, "2023") <= releaseLikeness(single, 10, "2023") {
		t.Error("a single is as like the album as the album")
	}
	// An album beats a single even when the single's track count matches.
	if releaseLikeness(deezer.Album{RecordType: "album", Tracks: 12}, 1, "") <= releaseLikeness(deezer.Album{RecordType: "single", Tracks: 1}, 1, "") {
		t.Error("track count outweighs being an album")
	}
	// Two listings of the album: the same year wins.
	if releaseLikeness(album, 10, "2023") <= releaseLikeness(deezer.Album{RecordType: "album", Tracks: 10, ReleaseDate: "2024-01-01"}, 10, "2023") {
		t.Error("the year does not count")
	}
}
