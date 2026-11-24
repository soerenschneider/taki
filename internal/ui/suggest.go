package ui

import (
	"cmp"
	"html/template"
	"net/http"
	"slices"
	"strings"

	"github.com/soerenschneider/taki/internal/app"
	"github.com/soerenschneider/taki/internal/collection"
)

// Caps of each group of suggestions, so the list stays short enough to
// scan while typing.
const (
	suggestGenres  = 3
	suggestArtists = 5
	suggestAlbums  = 6
)

// suggestions are what the library search proposes while one types.
type suggestions struct {
	Query   string
	Genres  []genreSuggestion
	Artists []artistHit
	Albums  []albumCard
}

type genreSuggestion struct {
	Name   string
	Albums int
}

func (s suggestions) Empty() bool {
	return len(s.Genres) == 0 && len(s.Artists) == 0 && len(s.Albums) == 0
}

// librarySuggest answers the search box as one types with the genres,
// artists and albums that match, best first; nothing for an empty search.
func (u *UI) librarySuggest(w http.ResponseWriter, r *http.Request) {
	s := suggestions{Query: strings.TrimSpace(r.URL.Query().Get("q"))}
	if s.Query != "" && u.app.LibraryEnabled() {
		if report, err := u.app.LibraryReport(); err == nil {
			s = suggest(report.Albums, s.Query)
		}
	}
	u.render(w, http.StatusOK, "library-suggest", s)
}

// suggest finds what the search query matches, ignoring case, accents and
// punctuation like the search itself. Names starting with the query come
// before names merely containing it; albums also match by artist and title
// together, as in "gojira magma", after those matching by title.
func suggest(albums []app.LibraryAlbum, query string) suggestions {
	s := suggestions{Query: query}
	key := collection.Key(query)
	if key == "" {
		return s
	}
	rank := func(name string) int {
		k := collection.Key(name)
		switch {
		case strings.HasPrefix(k, key):
			return 0
		case strings.Contains(k, key):
			return 1
		}
		return -1
	}

	genres := map[string]int{}
	type rankedAlbum struct {
		card albumCard
		rank int
	}
	var ranked []rankedAlbum
	for _, a := range albums {
		if a.Folder != "" && rank(a.Genre) >= 0 {
			genres[a.Genre]++
		}
		c := cardOf(a)
		// By artist and title together only when the query is more than the
		// artist, whose albums the artist's suggestion leads to.
		r := rank(c.Title)
		if artist := collection.Key(c.Artist); r < 0 && !strings.Contains(artist, key) && strings.Contains(artist+collection.Key(c.Title), key) {
			r = 2
		}
		if r >= 0 {
			ranked = append(ranked, rankedAlbum{c, r})
		}
	}

	for name, n := range genres {
		s.Genres = append(s.Genres, genreSuggestion{Name: name, Albums: n})
	}
	slices.SortFunc(s.Genres, func(x, y genreSuggestion) int {
		return cmp.Or(cmp.Compare(rank(x.Name), rank(y.Name)), cmp.Compare(y.Albums, x.Albums), strings.Compare(x.Name, y.Name))
	})
	s.Genres = s.Genres[:min(len(s.Genres), suggestGenres)]

	hits := artistHits(albums, key)
	s.Artists = hits[:min(len(hits), suggestArtists)]

	// The index lists albums by artist and year, which the stable sort keeps
	// within a rank.
	slices.SortStableFunc(ranked, func(x, y rankedAlbum) int { return cmp.Compare(x.rank, y.rank) })
	for _, r := range ranked[:min(len(ranked), suggestAlbums)] {
		s.Albums = append(s.Albums, r.card)
	}
	return s
}

// highlight marks where name contains query, ignoring case. Where accents
// or punctuation make them differ, name is left plain.
func highlight(name, query string) template.HTML {
	lower, q := strings.ToLower(name), strings.ToLower(strings.TrimSpace(query))
	i, n := strings.Index(lower, q), len(q)
	if i < 0 || n == 0 || len(lower) != len(name) {
		return template.HTML(template.HTMLEscapeString(name)) //nolint:gosec // escaped
	}
	esc := template.HTMLEscapeString
	return template.HTML(esc(name[:i]) + "<mark>" + esc(name[i:i+n]) + "</mark>" + esc(name[i+n:])) //nolint:gosec // escaped
}
