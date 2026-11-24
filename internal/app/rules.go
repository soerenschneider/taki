package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/soerenschneider/taki/internal/audit"
	"github.com/soerenschneider/taki/internal/collection"
)

// Alias renames a genre or artist. From is matched loosely, like library
// folders: ignoring case, accents, punctuation, a leading "The" and "&"
// versus "and".
type Alias struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Rules normalise genre and artist names.
type Rules struct {
	Genres  []Alias `json:"genres"`
	Artists []Alias `json:"artists"`
	// NormalizeFeat rewrites "ft.", "Ft", "featuring" and the like in artist
	// names to "feat.".
	NormalizeFeat bool `json:"normalizeFeat"`
	// AutoApply applies the rules right after a download is verified.
	AutoApply bool `json:"autoApply"`
}

var featPattern = regexp.MustCompile(`(?i)(^|[\s(\[])(?:ft\.?|feat\.?|featuring)(\s)`)

// Validate refuses empty names, a From listed twice, and chains such as
// A → B and B → C, which would make the result depend on order. A rule
// leading into one that keeps the name, such as "heavy metal" → "Metal"
// next to "metal" → "Metal", is no chain.
func (r Rules) Validate() error {
	for kind, aliases := range map[string][]Alias{"genre": r.Genres, "artist": r.Artists} {
		from := map[string]string{}
		to := map[string]string{} // by the key of From
		for _, a := range aliases {
			if strings.TrimSpace(a.From) == "" || strings.TrimSpace(a.To) == "" {
				return errorf(Invalid, "%s rule %q → %q: both names are required", kind, a.From, a.To)
			}
			k := collection.Key(a.From)
			if k == "" {
				return errorf(Invalid, "%s rule %q has no letters or digits", kind, a.From)
			}
			if prev, dup := from[k]; dup {
				return errorf(Invalid, "%s rules %q and %q match the same names", kind, prev, a.From)
			}
			from[k] = a.From
			to[k] = strings.TrimSpace(a.To)
		}
		for _, a := range aliases {
			k := collection.Key(a.To)
			if other, chained := from[k]; chained && k != collection.Key(a.From) && to[k] != strings.TrimSpace(a.To) {
				return errorf(Invalid, "%s rule %q → %q leads into rule %q; point both at the final name", kind, a.From, a.To, other)
			}
		}
	}
	return nil
}

// Apply returns the value a rule gives a tag, or value unchanged.
func (r Rules) Apply(tag, value string) string {
	if value == "" {
		return value
	}
	switch tag {
	case "GENRE":
		return alias(r.Genres, value)
	case "ARTIST", "ALBUMARTIST":
		v := alias(r.Artists, value)
		if r.NormalizeFeat {
			v = featPattern.ReplaceAllString(v, "${1}feat.${2}")
		}
		return v
	}
	return value
}

func alias(aliases []Alias, value string) string {
	key := collection.Key(value)
	for _, a := range aliases {
		if collection.Key(a.From) == key {
			return strings.TrimSpace(a.To)
		}
	}
	return value
}

// suggest proposes the rules' changes to the album's tags.
func (r Rules) suggest(v AlbumValues) []Suggestion {
	var out []Suggestion
	for _, f := range []struct{ tag, value string }{{"GENRE", v.Genre}, {"ALBUMARTIST", v.AlbumArtist}, {"ARTIST", v.Artist}} {
		if to := r.Apply(f.tag, f.value); to != f.value {
			out = append(out, Suggestion{
				Message: fmt.Sprintf("Rule: %s “%s” → “%s”", tagLabel(f.tag), f.value, to),
				Tags:    map[string]string{f.tag: to},
				Rule:    true,
			})
		}
	}
	return out
}

// Rules returns the name rules.
func (a *App) Rules() Rules {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rules
}

// SetRules validates and saves the name rules.
func (a *App) SetRules(ctx context.Context, r Rules) error {
	for _, list := range [][]Alias{r.Genres, r.Artists} {
		for i := range list {
			list[i].From, list[i].To = strings.TrimSpace(list[i].From), strings.TrimSpace(list[i].To)
		}
	}
	if err := r.Validate(); err != nil {
		return err
	}
	if a.rulesPath == "" {
		return errors.New("rules cannot be saved: no rules file configured")
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(a.rulesPath), 0o755); err != nil {
		return err
	}
	tmp := a.rulesPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, a.rulesPath); err != nil {
		return err
	}
	a.mu.Lock()
	old := a.rules
	a.rules = r
	a.mu.Unlock()
	if prev, _ := json.MarshalIndent(old, "", "  "); !bytes.Equal(prev, data) {
		a.record(ctx, audit.Event{Action: "rules.changed", Data: map[string]Rules{"from": old, "to": r}}, nil)
	}
	log.Printf("saved name rules: %d genre, %d artist aliases", len(r.Genres), len(r.Artists))
	return nil
}

// UseSpelling saves a name rule that makes name the spelling of every genre
// (kind "genre") or artist (kind "artist") matching it loosely, so that
// "metal" and "METAL" become "Metal". A rule for names matching it is
// replaced, and rules leading to another spelling of it are pointed at
// name, which keeps the rules free of chains.
func (a *App) UseSpelling(ctx context.Context, kind, name string) error {
	name = strings.TrimSpace(name)
	key := collection.Key(name)
	if key == "" {
		return errorf(Invalid, "%q has no letters or digits", name)
	}
	r := a.Rules()
	// SetRules trims the names in place; the current rules stay untouched.
	r.Genres, r.Artists = slices.Clone(r.Genres), slices.Clone(r.Artists)
	var list *[]Alias
	switch kind {
	case "genre":
		list = &r.Genres
	case "artist":
		list = &r.Artists
	default:
		return errorf(Invalid, "unknown kind %q; want genre or artist", kind)
	}
	aliases := []Alias{}
	for _, al := range *list {
		switch {
		case collection.Key(al.From) == key:
			continue // replaced below
		case collection.Key(al.To) == key:
			al.To = name
		}
		aliases = append(aliases, al)
	}
	*list = append(aliases, Alias{From: name, To: name})
	return a.SetRules(ctx, r)
}

// LoadRules reads the rules file; a missing file means no rules.
func LoadRules(path string) (Rules, error) {
	var r Rules
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, fmt.Errorf("read rules: %w", err)
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := r.Validate(); err != nil {
		return r, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}

// applyRules writes the rules' changes to a just-downloaded album and tests
// every file again. It runs inside the download job, which the public
// readers refuse to touch, so it reads the files directly.
func (a *App) applyRules(ctx context.Context, albumID, jobID string) (string, error) {
	files, err := a.albumFLACFiles(albumID)
	if err != nil {
		return "", err
	}
	tracks, err := a.readTracks(ctx, files)
	if err != nil {
		return "", err
	}
	tags := map[string]string{}
	var lines []string
	for _, s := range a.Rules().suggest(valuesOf(tracks)) {
		for k, v := range s.Tags {
			tags[k] = v
		}
		lines = append(lines, s.Message)
	}
	if len(tags) == 0 {
		return "\n=== Name rules ===\nnothing to change\n", nil
	}
	writes := make(map[string]map[string]string, len(tracks))
	for _, t := range tracks {
		writes[t.File] = tags
	}
	err = a.tagger.SetTags(ctx, files, tags)
	a.record(ctx, audit.Event{Action: "rules.applied", AlbumID: albumID, JobID: jobID,
		Data: map[string]any{"changes": tagChanges(tracks, writes)}}, err)
	if err != nil {
		return "", fmt.Errorf("apply name rules: %w", err)
	}
	for _, f := range files {
		if err := a.tester.Test(ctx, f); err != nil {
			return "", fmt.Errorf("%s failed verification after applying the name rules: %w", a.library.Rel(f), err)
		}
	}
	return "\n=== Name rules ===\n" + strings.Join(lines, "\n") + "\nall files passed flac --test again\n", nil
}
