package deezer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// reply writes a fake answer, failing the test if it cannot.
func reply(t *testing.T, w http.ResponseWriter, format string, args ...any) {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		t.Error(err)
	}
}

func TestArtistAlbumsPagesAndQuota(t *testing.T) {
	var calls atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The first request is over quota, which is retried.
		if calls.Add(1) == 1 {
			reply(t, w, `{"error":{"type":"Exception","message":"Quota limit exceeded","code":4}}`)
			return
		}
		if r.URL.Query().Get("index") == "" {
			reply(t, w, `{"data":[{"id":1,"title":"Magma","record_type":"album"}],"next":"%s/artist/2993/albums?limit=100&index=1"}`, srv.URL)
			return
		}
		reply(t, w, `{"data":[{"id":2,"title":"Fortitude","record_type":"album","release_date":"2021-04-30"}]}`)
	}))
	defer srv.Close()
	c := &Catalog{Base: srv.URL, HTTP: srv.Client()}

	albums, err := c.ArtistAlbums(context.Background(), 2993)
	if err != nil {
		t.Fatal(err)
	}
	if len(albums) != 2 || albums[1].Title != "Fortitude" || albums[1].ReleaseDate != "2021-04-30" {
		t.Fatalf("albums: %+v", albums)
	}
	if calls.Load() != 3 {
		t.Fatalf("%d requests", calls.Load())
	}
}

func TestCatalogError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply(t, w, `{"error":{"type":"DataException","message":"no data","code":800}}`)
	}))
	defer srv.Close()
	c := &Catalog{Base: srv.URL, HTTP: srv.Client()}
	if _, err := c.Artist(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "no data") {
		t.Fatalf("error: %v", err)
	}
}
