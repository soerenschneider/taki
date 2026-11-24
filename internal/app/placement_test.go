package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/soerenschneider/taki/internal/collection"
)

func testApp(t *testing.T, dirs ...string) *App {
	t.Helper()
	root := t.TempDir()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c, err := collection.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return &App{collection: c}
}

func TestPlace(t *testing.T) {
	a := testApp(t,
		"Metal/Orbit Culture/2020 - Nija",
		"Metal/Gojira",
		"Death Metal/Björk Tribute",
		"Jazz/The Miles Davis Quintet",
	)
	base := AlbumValues{Genre: "Metal", AlbumArtist: "Orbit Culture", Artist: "Orbit Culture", Date: "2024-02-02", Album: "Death Above Life"}

	t.Run("existing genre and artist", func(t *testing.T) {
		p := mustPlace(t, a, base)
		if p.Destination != "Metal/Orbit Culture/2024 - Death Above Life" || len(p.Problems) > 0 {
			t.Fatalf("got %q %v", p.Destination, p.Problems)
		}
	})

	t.Run("genre spelling variant", func(t *testing.T) {
		v := base
		v.Genre = "metal"
		p := mustPlace(t, a, v)
		if p.Destination != "" || len(p.Problems) != 1 || p.FixAll()["GENRE"] != "Metal" {
			t.Fatalf("got %q %v %v", p.Destination, p.Problems, p.FixAll())
		}
	})

	t.Run("artist spelling variant also fixes ARTIST", func(t *testing.T) {
		v := base
		v.AlbumArtist, v.Artist = "orbit-culture", "orbit-culture"
		fix := mustPlace(t, a, v).FixAll()
		if fix["ALBUMARTIST"] != "Orbit Culture" || fix["ARTIST"] != "Orbit Culture" {
			t.Fatalf("got %v", fix)
		}
	})

	t.Run("artist variant with leading The and accents", func(t *testing.T) {
		v := base
		v.Genre, v.AlbumArtist = "Jazz", "Miles Davis Quintet"
		if fix := mustPlace(t, a, v).FixAll(); fix["ALBUMARTIST"] != "The Miles Davis Quintet" {
			t.Fatalf("got %v", fix)
		}
	})

	t.Run("missing genre is taken from the artist's only folder", func(t *testing.T) {
		v := base
		v.Genre, v.AlbumArtist, v.Artist = "", "orbit culture", "orbit culture"
		p := mustPlace(t, a, v)
		if fix := p.FixAll(); fix["GENRE"] != "Metal" || fix["ALBUMARTIST"] != "Orbit Culture" {
			t.Fatalf("got %v", fix)
		}
		if f := p.Suggestions[len(p.Suggestions)-1].Filing; f == nil || f.Genre != "Metal" || len(f.Albums) != 1 || f.Albums[0] != "2020 - Nija" {
			t.Fatalf("got %+v", f)
		}
	})

	t.Run("artist in several genres is a choice", func(t *testing.T) {
		a := testApp(t, "Metal/Nirvana/1991 - Nevermind", "Progressive Rock/Nirvana/1968 - All of Us")
		v := base
		v.Genre, v.AlbumArtist, v.Artist = "", "Nirvana", "Nirvana"
		p := mustPlace(t, a, v)
		if len(p.Suggestions) != 2 || !p.Suggestions[0].Alternative || !p.Suggestions[1].Alternative {
			t.Fatalf("got %+v", p.Suggestions)
		}
		if len(p.FixAll()) != 0 {
			t.Fatalf("a choice between namesakes is not a fix: %v", p.FixAll())
		}
	})

	t.Run("artist filed under another genre", func(t *testing.T) {
		v := base
		v.Genre, v.AlbumArtist = "Jazz", "Gojira"
		p := mustPlace(t, a, v)
		if p.Destination != "Jazz/Gojira/2024 - Death Above Life" {
			t.Fatalf("an alternative must not block the move: %v", p.Problems)
		}
		if len(p.Suggestions) != 1 || !p.Suggestions[0].Alternative || p.Suggestions[0].Tags["GENRE"] != "Metal" {
			t.Fatalf("got %+v", p.Suggestions)
		}
		if len(p.FixAll()) != 0 {
			t.Fatalf("alternatives are not fixes: %v", p.FixAll())
		}
	})

	t.Run("falls back to ARTIST", func(t *testing.T) {
		v := base
		v.AlbumArtist = ""
		p := mustPlace(t, a, v)
		if p.ArtistTag != "ARTIST" || p.Destination == "" {
			t.Fatalf("got %+v", p)
		}
	})

	t.Run("blocking problems", func(t *testing.T) {
		for name, v := range map[string]AlbumValues{
			"no year":     {Genre: "Metal", AlbumArtist: "X", Date: "", Album: "A"},
			"bad year":    {Genre: "Metal", AlbumArtist: "X", Date: "'24", Album: "A"},
			"no artist":   {Genre: "Metal", Date: "2024", Album: "A"},
			"no genre":    {AlbumArtist: "X", Date: "2024", Album: "A"},
			"no album":    {Genre: "Metal", AlbumArtist: "X", Date: "2024"},
			"non-uniform": {Genre: "Metal", AlbumArtist: "X", Date: "2024", NonUniform: []string{"ALBUM"}},
			"exists":      {Genre: "Metal", AlbumArtist: "Orbit Culture", Date: "2020", Album: "Nija"},
		} {
			if p := mustPlace(t, a, v); len(p.Problems) == 0 || p.Destination != "" {
				t.Errorf("%s: want a problem, got %q", name, p.Destination)
			}
		}
	})

	t.Run("separators in names", func(t *testing.T) {
		v := base
		v.AlbumArtist, v.Album = "AC/DC", "Back in Black / Live"
		p := mustPlace(t, a, v)
		if p.Destination != "Metal/AC-DC/2024 - Back in Black - Live" {
			t.Fatalf("got %q", p.Destination)
		}
		if strings.Count(p.Destination, "/") != 2 {
			t.Fatal("a tag value added a path level")
		}
	})
}

func mustPlace(t *testing.T, a *App, v AlbumValues) Placement {
	t.Helper()
	p, err := a.Place(v)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPlaceCovers(t *testing.T) {
	a := testApp(t, "Metal")
	base := AlbumValues{Genre: "Metal", AlbumArtist: "X", Date: "2024", Album: "A",
		Tracks: []TrackInfo{{File: "A/01 - X - One.flac", Artist: "X", Title: "One", Number: 1}, {File: "A/02 - X - Two.flac", Artist: "X", Title: "Two", Number: 2}}}

	for name, c := range map[string]struct{ covers, without int }{
		"no cover at all":   {0, 2},
		"one track missing": {1, 1},
		"two covers":        {2, 0},
	} {
		v := base
		v.Covers, v.TracksWithoutCover = c.covers, c.without
		if p := mustPlace(t, a, v); p.Destination != "" {
			t.Errorf("%s: moved anyway", name)
		}
	}
	v := base
	v.Covers = 1
	if p := mustPlace(t, a, v); p.Destination == "" {
		t.Fatalf("one cover on every track must be fine: %v", p.Problems)
	}
}

func TestMainArtist(t *testing.T) {
	for _, c := range []struct {
		values []string
		want   string
		ok     bool
	}{
		{[]string{"Bonobo", "Bonobo feat. Andreya Triana", "Bonobo ft. Szjerdene"}, "Bonobo", true},
		{[]string{"Bonobo (feat. Erykah Badu)", "Bonobo [Featuring Jamila Woods]"}, "Bonobo", true},
		{[]string{"Bonobo; Andreya Triana", "Bonobo"}, "Bonobo", true},
		{[]string{"Bonobo", "Bonobo & Friends"}, "", false},
		{[]string{"Bonobo", "bonobo feat. X"}, "", false},
		{[]string{"Bonobo", "Floating Points"}, "", false},
		{[]string{"feat. X", "feat. Y"}, "", false},
		// "ft" only counts as a word of its own.
		{[]string{"Daft Punk", "Daft Punk feat. Pharrell"}, "Daft Punk", true},
	} {
		if got, ok := MainArtist(c.values); got != c.want || ok != c.ok {
			t.Errorf("%q: got %q %v", c.values, got, ok)
		}
	}
}

func TestPlaceVaryingArtist(t *testing.T) {
	a := testApp(t, "Electronic/Bonobo")
	base := AlbumValues{Genre: "Electronic", Date: "2010", Album: "Black Sands", NonUniform: []string{"ARTIST"}}

	t.Run("featured artists without album artist", func(t *testing.T) {
		v := base
		v.Artists = []string{"Bonobo", "Bonobo feat. Andreya Triana", "Bonobo"}
		p := mustPlace(t, a, v)
		if p.Destination != "Electronic/Bonobo/2010 - Black Sands" || !p.ArtistExists {
			t.Fatalf("got %q %v", p.Destination, p.Problems)
		}
		// The fix fills in the album artist; ARTIST keeps the featured artists.
		if fix := p.FixAll(); fix["ALBUMARTIST"] != "Bonobo" || fix["ARTIST"] != "" {
			t.Fatalf("got %v", fix)
		}
		if tags := p.ArtistFix("X"); tags["ARTIST"] != "" {
			t.Fatalf("an artist fix would overwrite every track's ARTIST: %v", tags)
		}
	})

	t.Run("different artists without album artist", func(t *testing.T) {
		v := base
		v.Artists = []string{"Bonobo", "Floating Points"}
		if p := mustPlace(t, a, v); p.Destination != "" || len(p.Problems) != 1 || !strings.Contains(p.Problems[0], "Album artist") {
			t.Fatalf("got %q %v", p.Destination, p.Problems)
		}
	})

	t.Run("any artists under an album artist", func(t *testing.T) {
		v := base
		v.AlbumArtist = "Bonobo"
		v.Artists = []string{"Bonobo", "Floating Points"}
		p := mustPlace(t, a, v)
		if p.Destination != "Electronic/Bonobo/2010 - Black Sands" {
			t.Fatalf("got %q %v", p.Destination, p.Problems)
		}
		if tags := p.ArtistFix("X"); tags["ARTIST"] != "" {
			t.Fatalf("got %v", tags)
		}
	})
}

// Folders named from the tags under other rules, with accents or other
// characters names now leave out, are the album's folders.
func TestPlaceUsesFoldersWithAccents(t *testing.T) {
	a := testApp(t, "Électronique/Björk")
	p := mustPlace(t, a, AlbumValues{Genre: "Électronique", AlbumArtist: "Björk", Date: "1995", Album: "Post!"})
	if len(p.Problems) != 0 {
		t.Fatalf("problems: %v", p.Problems)
	}
	if !p.GenreExists || !p.ArtistExists || p.Destination != filepath.Join("Électronique", "Björk", "1995 - Post") {
		t.Fatalf("placement: %+v", p)
	}
}

func TestPrimaryArtist(t *testing.T) {
	for _, c := range []struct {
		artists []string
		want    string
		count   int
		ok      bool
	}{
		{[]string{"Bonobo", "Bonobo feat. Andreya Triana", "Bonobo (ft. Szjerdene)"}, "Bonobo", 3, true},
		{[]string{"Bonobo", "Bonobo", "Floating Points"}, "Bonobo", 2, true},
		{[]string{"A", "B", "C", "A"}, "A", 2, false}, // half is no majority
		{[]string{"A", "B", "", ""}, "A", 1, false},
		{[]string{}, "", 0, false},
	} {
		name, count, ok := PrimaryArtist(c.artists)
		if name != c.want || count != c.count || ok != c.ok {
			t.Errorf("PrimaryArtist(%q) = %q, %d, %v", c.artists, name, count, ok)
		}
	}
}
