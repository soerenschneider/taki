package collection

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKey(t *testing.T) {
	for a, b := range map[string]string{
		"Björk":             "bjork",
		"The Beatles":       "Beatles",
		"Simon & Garfunkel": "simon and garfunkel",
		"Orbit-Culture":     "orbit culture",
	} {
		if Key(a) != Key(b) {
			t.Errorf("Key(%q)=%q, Key(%q)=%q", a, Key(a), b, Key(b))
		}
	}
	if Key("Metal") == Key("Death Metal") {
		t.Error("different names must not match")
	}
}

func TestComponent(t *testing.T) {
	for in, want := range map[string]string{
		"Life // Lost":                "Life - Lost",
		"A Plea: A Promise":           "A Plea - A Promise",
		"Live | Loud":                 "Live - Loud",
		"AC/DC":                       "AC-DC",
		"12:00":                       "12-00",
		"Do You Dream of Armageddon?": "Do You Dream of Armageddon",
		"Hold* <Intro>":               "Hold Intro",
		`"Heroes"`:                    "'Heroes'",
		"Mea Culpa (Ah! Ça ira!)":     "Mea Culpa (Ah Ca ira)",
		"Rock ’n’ Roll Train":         "Rock 'n' Roll Train",
		"Sigur Rós – Ágætis byrjun":   "Sigur Ros - Agaetis byrjun",
		"Straße":                      "Straße",
		"Ärzte, Öl, Übel":             "Ärzte, Öl, Übel",
		"Motörhead":                   "Motörhead",
		"Beyoncé, Mötley Crüe":        "Beyonce, Mötley Crüe",
		"Hello!!! #1 50% Off":         "Hello 1 50 Off",
		"Song (!)":                    "Song",
		"[Live] {Demo}":               "(Live) (Demo)",
		"( Remix )":                   "(Remix)",
		"Simon & Garfunkel, Live":     "Simon Garfunkel, Live",
		"Rock&Roll":                   "RockRoll",
		"Wait…":                       "Wait",
		"Кино":                        "Кино",
		"Te Rā":                       "Te Ra",
		"Zero\u200bWidth":             "ZeroWidth",
		"Non\u00a0breaking  space":    "Non breaking space",
		"Björk":                       "Björk",
		"Sigur Rós":                   "Sigur Ros",
		"Ca\u0300 va":                 "Ca va",
		"Bjo\u0308rk":                 "Björk", // decomposed, as macOS stores names
		"  Trailing dots...  ":        "Trailing dots",
		"-273.15":                     "-273.15",
	} {
		if got, err := Component(in); err != nil || got != want {
			t.Errorf("Component(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "  ", "?", "...", "\u200b", "!!!"} {
		if got, err := Component(in); err == nil {
			t.Errorf("Component(%q) = %q, want an error", in, got)
		}
	}
	// A name made under the old rules still counts as right.
	for _, old := range []string{"Life -- Lost", "Armageddon?", "Prelude: Intro?", "Mea Culpa (Ah! Ça ira!)", "Björk", "Wait…", "Simon & Garfunkel", "Straße"} {
		if name, _ := Component(old); !SameName(old, name) {
			t.Errorf("%q and %q do not match", old, name)
		}
	}
}

func TestSameName(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"Life // Lost", "Life Lost", true},
		{"Lost Forever // Lost Together", "Lost Forever - Lost Together", true},
		{"Lost Forever // Lost Together", "Lost Forever -- Lost Together", true},
		{"Do You Dream of Armageddon?", "Do You Dream of Armageddon_", true},
		{"A Plea: A Promise", "A Plea- A Promise", true},
		{"I'm Not Waiting", "Im Not Waiting", true},
		{"AC/DC", "AC-DC", true},
		{"Te Rā", "Te Ra", true},
		{"Björk", "Bjork", true},
		{"Ça ira", "Ca ira", true},
		{"Te Rā", "Te Rā", true}, // composed in the tags, decomposed on disk
		{"Te Rā", "te ra", false},
		{"Mea Culpa (Ah! Ça ira!)", "Mea Culpa (Ah Ca ira)", true},
		{"Simon & Garfunkel", "Simon Garfunkel", true},
		{"Straße", "Strasse", true},
		{"Mea Culpa (Ah! Ça ira!)", "Mea Culpa Ah Ca ira", false},
		{"Te Rā", "Te Ro", false},
		{"Black Sands", "black sands", false},
		{"01 - Gojira - Mea Culpa.flac", "01. Gojira - Mea Culpa.flac", false},
	} {
		if got := SameName(c.a, c.b); got != c.same {
			t.Errorf("SameName(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestCopyVerified(t *testing.T) {
	src := t.TempDir()
	for name, data := range map[string]string{"01.flac": "one", "02.flac": "two", ".godeez-x.part": "leftover"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dest := filepath.Join(t.TempDir(), "Metal", "X", "2024 - A")
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := copyVerified(src, dest); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"01.flac": "one", "02.flac": "two"} {
		got, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, ".godeez-x.part")); !os.IsNotExist(err) {
		t.Fatal("hidden leftovers must not be copied")
	}
	if _, err := os.Stat(filepath.Join(src, "01.flac")); !os.IsNotExist(err) {
		t.Fatal("source files must be removed after a verified copy")
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatal("a source folder with leftovers must be kept")
	}

	// A second move to the same destination must refuse, not merge.
	if err := copyVerified(t.TempDir(), dest); err == nil {
		t.Fatal("moved onto an existing folder")
	}
}
