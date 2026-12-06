package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soerenschneider/taki/internal/deezer"
)

func TestTitleKey(t *testing.T) {
	for a, b := range map[string]string{
		"Fortitude (Deluxe Edition)":       "Fortitude",
		"From Mars to Sirius [Remastered]": "From Mars To Sirius",
		"Mea Culpa (Ah! Ça ira!)":          "Mea Culpa",
		"The Link - EP":                    "The Link",
		"(Untitled)":                       "(untitled)",
	} {
		if titleKey(a) != titleKey(b) {
			t.Errorf("%q and %q do not match", a, b)
		}
	}
	if titleKey("Magma") == titleKey("Fortitude") {
		t.Error("different titles match")
	}
	got := uniqueAlbums([]deezer.Album{{ID: 1, Title: "Magma"}, {ID: 2, Title: "Magma (Deluxe)", Explicit: true}, {ID: 3, Title: "Fortitude"}})
	if len(got) != 2 || got[0].ID != 2 {
		t.Errorf("unique albums: %+v", got)
	}
}

// fakeCatalog serves artists and discographies like Deezer's API.
func fakeCatalog(t *testing.T, artists []deezer.Artist, albums map[string][]deezer.Album) *deezer.Catalog {
	t.Helper()
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Error(err)
		}
	}
	mux.HandleFunc("GET /search/artist", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"data": artists})
	})
	mux.HandleFunc("GET /artist/{id}/albums", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"data": albums[r.PathValue("id")]})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &deezer.Catalog{Base: srv.URL, HTTP: srv.Client()}
}

func TestArtistDiscography(t *testing.T) {
	ctx := context.Background()
	a, _ := fixApp(t) // Bonobo's Black Sands, in the library
	a.deezerDir = t.TempDir()
	a.deezer = fakeCatalog(t,
		[]deezer.Artist{{ID: 9, Name: "Bonobo", Fans: 10}, {ID: 7, Name: "Bonobo", Fans: 900}, {ID: 8, Name: "Bonobo Live Band"}},
		map[string][]deezer.Album{
			"7": {
				{ID: 100, Title: "Black Sands (Remastered)", ReleaseDate: "2010-03-29", RecordType: "album"},
				{ID: 101, Title: "Migration", ReleaseDate: "2017-01-13", RecordType: "album"},
				{ID: 102, Title: "Migration", ReleaseDate: "2017-01-13", RecordType: "album", Explicit: true},
				{ID: 103, Title: "Fragments", ReleaseDate: "2022-01-14", RecordType: "album"},
			},
			"9": {{ID: 200, Title: "Other", ReleaseDate: "2001-01-01", RecordType: "single"}},
		})
	a.jobs, a.moving = map[string]*Job{"j": {ID: "j", AlbumID: "103", Status: Queued}}, map[string]bool{}

	d, err := a.ArtistDiscography(ctx, "Bonobo", 0)
	if err != nil {
		t.Fatal(err)
	}
	// The artist of that name with the most fans; the other one can be
	// picked instead.
	if d.Artist.ID != 7 || len(d.Others) != 1 || d.Others[0].ID != 9 {
		t.Fatalf("artist %+v, others %+v", d.Artist, d.Others)
	}
	var got []string
	for _, r := range d.Releases {
		got = append(got, r.Title+": "+r.Status)
	}
	want := []string{"Fragments: queued", "Migration: missing", "Black Sands (Remastered): library"}
	if !slices.Equal(got, want) {
		t.Fatalf("releases %q", got)
	}
	if d.Releases[1].ID != 102 || d.Releases[2].LibraryPath != fixAlbum {
		t.Fatalf("releases %+v", d.Releases)
	}

	// A pick is kept, and wins over the most fans.
	if d, err = a.ArtistDiscography(ctx, "Bonobo", 9); err != nil || d.Artist.ID != 9 {
		t.Fatalf("picked: %+v %v", d.Artist, err)
	}
	a.artistRefs = nil // read the kept matches again
	if ref, err := a.deezerArtist(ctx, "bonobo"); err != nil || ref.ID != 9 || !ref.Picked {
		t.Fatalf("kept match: %+v %v", ref, err)
	}
	if _, err := a.ArtistDiscography(ctx, "Nobody", 0); KindOf(err) != NotFound {
		t.Fatalf("unknown artist: %v", err)
	}
}

func TestCheckReleases(t *testing.T) {
	ctx := context.Background()
	a, _ := fixApp(t)
	a.deezerDir = t.TempDir()
	a.jobs, a.moving = map[string]*Job{}, map[string]bool{}
	a.releases.interval = 24 * time.Hour
	recent := time.Now().AddDate(0, 0, -10).Format("2006-01-02")
	a.deezer = fakeCatalog(t, []deezer.Artist{{ID: 7, Name: "Bonobo", Fans: 900}}, map[string][]deezer.Album{
		"7": {
			{ID: 103, Title: "Fragments", ReleaseDate: recent, RecordType: "album"},
			{ID: 104, Title: "Rosewood", ReleaseDate: recent, RecordType: "single"},
			{ID: 105, Title: "Black Sands", ReleaseDate: recent, RecordType: "album"}, // in the library
			{ID: 106, Title: "Old", ReleaseDate: "2001-01-01", RecordType: "album"},
		},
	})
	if err := a.checkReleases(ctx); err != nil {
		t.Fatal(err)
	}
	nr := a.NewReleases()
	if len(nr.Releases) != 1 || nr.Releases[0].ID != 103 || nr.Releases[0].Artist != "Bonobo" || nr.CheckedAt.IsZero() || nr.Err != "" {
		t.Fatalf("new releases: %+v", nr)
	}
	if _, err := os.Stat(filepath.Join(a.deezerDir, "new-releases.json")); err != nil {
		t.Fatal(err)
	}
	if err := a.DismissRelease(103); err != nil {
		t.Fatal(err)
	}
	if nr := a.NewReleases(); len(nr.Releases) != 0 {
		t.Fatalf("dismissed release shown: %+v", nr.Releases)
	}
	// Kept across restarts, dismissals too.
	b := &App{deezerDir: a.deezerDir, catalog: a.catalog, jobs: map[string]*Job{}}
	if nr := b.NewReleases(); len(nr.Releases) != 0 || nr.CheckedAt.IsZero() {
		t.Fatalf("after a restart: %+v", nr)
	}
	data, _ := os.ReadFile(filepath.Join(a.deezerDir, "new-releases.json"))
	if !strings.Contains(string(data), `"dismissed": [`) {
		t.Fatalf("state file: %s", data)
	}
}

func TestWatchReleasesWaitsAfterStart(t *testing.T) {
	newWatched := func(checkedAt time.Time) (*App, context.CancelFunc) {
		a, _ := fixApp(t)
		a.deezerDir = t.TempDir()
		a.jobs, a.moving = map[string]*Job{}, map[string]bool{}
		a.deezer = fakeCatalog(t, []deezer.Artist{{ID: 7, Name: "Bonobo"}}, nil)
		a.releases = releaseWatch{interval: 24 * time.Hour, trigger: make(chan struct{}, 1), startDelay: 300 * time.Millisecond, poll: 10 * time.Millisecond}
		a.releases.state.CheckedAt, a.releases.loaded = checkedAt, true
		ctx, cancel := context.WithCancel(context.Background())
		go a.watchReleases(ctx)
		scanLibrary(t, a) // this run's index
		return a, cancel
	}
	checked := func(a *App) time.Time { return a.NewReleases().CheckedAt }

	// Never checked: the check waits for the start delay.
	a, cancel := newWatched(time.Time{})
	defer cancel()
	time.Sleep(150 * time.Millisecond)
	if !checked(a).IsZero() {
		t.Fatal("checked right after the start")
	}
	time.Sleep(400 * time.Millisecond)
	if checked(a).IsZero() {
		t.Fatal("not checked after the start delay")
	}

	// Asked to, it checks at once, within the delay.
	b, cancelB := newWatched(time.Time{})
	defer cancelB()
	if err := b.CheckNewReleases(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if checked(b).IsZero() {
		t.Fatal("Check now waited for the start delay")
	}

	// Checked recently: a restart does not check again.
	recent := time.Now().Add(-time.Hour)
	c, cancelC := newWatched(recent)
	defer cancelC()
	time.Sleep(500 * time.Millisecond)
	if got := checked(c); !got.Equal(recent) {
		t.Fatalf("checked again after a restart: %s", got)
	}
}

func TestIgnoredReleases(t *testing.T) {
	ctx := context.Background()
	a, _ := fixApp(t)
	a.deezerDir = t.TempDir()
	a.jobs, a.moving = map[string]*Job{}, map[string]bool{}
	a.releases.interval = 24 * time.Hour
	recent := time.Now().AddDate(0, 0, -10).Format("2006-01-02")
	a.deezer = fakeCatalog(t, []deezer.Artist{{ID: 7, Name: "Bonobo", Fans: 900}}, map[string][]deezer.Album{
		"7": {
			{ID: 103, Title: "Fragments", ReleaseDate: recent, RecordType: "album", Cover: "https://example.com/f.jpg"},
			{ID: 104, Title: "Migration", ReleaseDate: recent, RecordType: "ep"},
		},
	})
	if err := a.checkReleases(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.DismissRelease(103); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := a.DismissRelease(104); err != nil {
		t.Fatal(err)
	}
	// One ignored before details were kept: its ID only.
	a.releases.state.Dismissed = append(a.releases.state.Dismissed, 999)

	ignored := a.IgnoredReleases()
	if len(ignored) != 3 || ignored[0].ID != 104 || ignored[1].ID != 103 || ignored[1].Title != "Fragments" || ignored[1].Artist != "Bonobo" || ignored[1].Cover == "" {
		t.Fatalf("ignored: %+v", ignored)
	}
	if old := ignored[2]; old.ID != 999 || old.Title != "" || old.Link != "https://www.deezer.com/album/999" {
		t.Fatalf("an old ignored release: %+v", old)
	}
	if len(a.NewReleases().Releases) != 0 {
		t.Fatal("ignored releases are shown")
	}

	// Shown again among the new releases.
	if err := a.RestoreRelease(103); err != nil {
		t.Fatal(err)
	}
	if nr := a.NewReleases().Releases; len(nr) != 1 || nr[0].ID != 103 {
		t.Fatalf("after restoring: %+v", nr)
	}
	if err := a.RestoreRelease(999); err != nil {
		t.Fatal(err)
	}
	if err := a.RestoreRelease(103); KindOf(err) != NotFound {
		t.Fatalf("restored a release that is not ignored: %v", err)
	}
	// Kept across restarts.
	b := &App{deezerDir: a.deezerDir, catalog: a.catalog, jobs: map[string]*Job{}}
	if got := b.IgnoredReleases(); len(got) != 1 || got[0].ID != 104 || got[0].Title != "Migration" {
		t.Fatalf("after a restart: %+v", got)
	}
}

func TestUniqueAlbumsKeepsSinglesApart(t *testing.T) {
	got := uniqueAlbums([]deezer.Album{
		{ID: 1, Title: "The Death We Seek", RecordType: "album"},
		{ID: 2, Title: "The Death We Seek", RecordType: "single"},
		{ID: 3, Title: "The Death We Seek (Deluxe)", RecordType: "album", Explicit: true},
	})
	if len(got) != 2 || got[0].ID != 3 || got[1].ID != 2 {
		t.Fatalf("unique albums: %+v", got)
	}
}

// Albums Deezer lists before their release cannot be downloaded yet.
func TestReleaseUpcoming(t *testing.T) {
	now := time.Now()
	day := func(d int) string { return now.AddDate(0, 0, d).Format(time.DateOnly) }
	h := holdings{library: map[string]string{"x": "Rock/A/2030 - X"}, queued: map[string]bool{"2": true}}
	for _, c := range []struct {
		al   deezer.Album
		want string
	}{
		{deezer.Album{ID: 1, Title: "Y", ReleaseDate: day(7)}, "upcoming"},
		{deezer.Album{ID: 1, Title: "Y", ReleaseDate: day(0)}, "missing"},
		{deezer.Album{ID: 1, Title: "Y", ReleaseDate: day(-1)}, "missing"},
		{deezer.Album{ID: 1, Title: "Y"}, "missing"},
		{deezer.Album{ID: 2, Title: "Y", ReleaseDate: day(7)}, "queued"},
	} {
		if got := h.release(c.al).Status; got != c.want {
			t.Errorf("%+v: %s, want %s", c.al, got, c.want)
		}
	}
}
