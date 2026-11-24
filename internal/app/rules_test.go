package app

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
)

func TestRulesApply(t *testing.T) {
	r := Rules{
		Genres:        []Alias{{"Prog Metal", "Progressive Metal"}, {"hip-hop", "Hip Hop"}},
		Artists:       []Alias{{"Bjork", "Björk"}},
		NormalizeFeat: true,
	}
	for _, c := range []struct{ tag, in, want string }{
		{"GENRE", "prog metal", "Progressive Metal"},
		{"GENRE", "Prog-Metal", "Progressive Metal"},
		{"GENRE", "HIP HOP", "Hip Hop"},
		{"GENRE", "Progressive Metal", "Progressive Metal"},
		{"GENRE", "Metal", "Metal"},
		{"ALBUMARTIST", "björk", "Björk"},
		{"ARTIST", "A ft. B", "A feat. B"},
		{"ARTIST", "A Featuring B", "A feat. B"},
		{"ARTIST", "A (Ft B)", "A (feat. B)"},
		{"ARTIST", "Daft Punk", "Daft Punk"},
		{"ARTIST", "Craft Beer", "Craft Beer"}, // "ft" inside a word is left alone
		{"ALBUM", "prog metal", "prog metal"},  // rules only touch genre and artists
	} {
		if got := r.Apply(c.tag, c.in); got != c.want {
			t.Errorf("Apply(%s, %q) = %q, want %q", c.tag, c.in, got, c.want)
		}
	}
}

func TestRulesValidate(t *testing.T) {
	for name, r := range map[string]Rules{
		"empty target": {Genres: []Alias{{"A", ""}}},
		"duplicate":    {Genres: []Alias{{"Prog Metal", "X"}, {"prog-metal", "Y"}}},
		"chain":        {Artists: []Alias{{"A", "B"}, {"B", "C"}}},
		"no letters":   {Genres: []Alias{{"--", "X"}}},
	} {
		if err := r.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := (Rules{Genres: []Alias{{"metal", "Metal"}}}).Validate(); err != nil {
		t.Errorf("a respelling rule is fine: %v", err)
	}
	if err := (Rules{Genres: []Alias{{"heavy metal", "Metal"}, {"Metal", "Metal"}}}).Validate(); err != nil {
		t.Errorf("a rule leading into one that keeps the name is fine: %v", err)
	}
	if err := (Rules{Genres: []Alias{{"heavy metal", "metal"}, {"Metal", "Metal"}}}).Validate(); err == nil {
		t.Error("a rule whose result another rule respells was accepted")
	}
}

func TestRulesPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".taki", "rules.json")
	a := &App{rulesPath: path}
	want := Rules{Genres: []Alias{{"Prog Metal", "Progressive Metal"}}, AutoApply: true}
	if err := a.SetRules(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadRules(path)
	if err != nil || len(got.Genres) != 1 || got.Genres[0] != want.Genres[0] || !got.AutoApply {
		t.Fatalf("got %+v %v", got, err)
	}
	if err := a.SetRules(context.Background(), Rules{Artists: []Alias{{"A", "B"}, {"B", "C"}}}); err == nil {
		t.Fatal("saved invalid rules")
	}
	if got := a.Rules(); len(got.Genres) != 1 {
		t.Fatal("invalid rules replaced the valid ones")
	}
}

func TestUseSpelling(t *testing.T) {
	ctx := context.Background()
	a := &App{rulesPath: filepath.Join(t.TempDir(), "rules.json")}
	a.rules = Rules{
		Genres:  []Alias{{"heavy metal", "Metal"}, {"METAL", "Heavy Metal"}, {"Prog", "Progressive Rock"}},
		Artists: []Alias{{"Bjork", "Björk"}},
	}
	if err := a.UseSpelling(ctx, "genre", "Metal"); err != nil {
		t.Fatal(err)
	}
	got := a.Rules()
	// The rule for "METAL" is replaced, and "heavy metal" now leads to the
	// chosen spelling.
	want := []Alias{{"heavy metal", "Metal"}, {"Prog", "Progressive Rock"}, {"Metal", "Metal"}}
	if !slices.Equal(got.Genres, want) {
		t.Fatalf("genres: %v", got.Genres)
	}
	if got.Apply("GENRE", "metal") != "Metal" || got.Apply("GENRE", "Heavy Metal") != "Metal" {
		t.Fatalf("rules do not spell metal as Metal: %v", got.Genres)
	}
	if len(got.Artists) != 1 {
		t.Fatalf("artists changed: %v", got.Artists)
	}

	if err := a.UseSpelling(ctx, "artist", "Björk"); err != nil {
		t.Fatal(err)
	}
	if got := a.Rules().Artists; !slices.Equal(got, []Alias{{"Björk", "Björk"}}) {
		t.Fatalf("artists: %v", got)
	}
	if err := a.UseSpelling(ctx, "album", "X"); KindOf(err) != Invalid {
		t.Fatalf("unknown kind: %v", err)
	}
}

func TestPlaceSuggestsRules(t *testing.T) {
	a := testApp(t, "Progressive Metal/Leprous")
	a.rules = Rules{Genres: []Alias{{"Prog Metal", "Progressive Metal"}}}
	p := mustPlace(t, a, AlbumValues{Genre: "Prog Metal", AlbumArtist: "Leprous", Date: "2024", Album: "X"})
	if fix := p.FixAll(); fix["GENRE"] != "Progressive Metal" {
		t.Fatalf("rule not suggested: %+v", p.Suggestions)
	}
}
