package ui

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/soerenschneider/taki/internal/app"
)

// The views of the whole library. By artist is the default: a large
// library has far fewer artists than albums to scan.
const (
	viewArtists = "artists"
	viewAlbums  = "albums"
)

// viewCookie remembers the view last chosen, so the library opens that way.
const viewCookie = "library-view"

// recentAlbums caps the recently added row.
const recentAlbums = 12

// artistCard is an artist of a genre, for the view by artist.
type artistCard struct {
	Name           string
	Albums, Issues int       // Issues counts albums with issues
	Art            albumCard // the newest album with a cover, for its art
}

// browse fills the view of the whole library: by artist or by album, one
// genre or all, with the albums taki added last.
func (u *UI) browse(w http.ResponseWriter, r *http.Request, v *libraryView, albums []app.LibraryAlbum) {
	q := r.URL.Query()
	v.View = q.Get("view")
	switch v.View {
	case viewArtists, viewAlbums:
		http.SetCookie(w, &http.Cookie{Name: viewCookie, Value: v.View, Path: u.base + "/ui/library", MaxAge: 365 * 24 * 60 * 60,
			HttpOnly: true, SameSite: http.SameSiteLaxMode})
	default:
		v.View = viewArtists
		if c, err := r.Cookie(viewCookie); err == nil && c.Value == viewAlbums {
			v.View = viewAlbums
		}
	}

	groups := libraryTree(albums)
	genre := q.Get("genre")
	if !containsGroup(groups, genre) {
		genre = "" // all, also for a genre gone since the link was made
	}
	link := func(view, genre string) string {
		p := url.Values{"view": {view}}
		if genre != "" {
			p.Set("genre", genre)
		}
		return "/ui/library?" + p.Encode()
	}
	v.ViewURLs = map[string]string{viewArtists: link(viewArtists, genre), viewAlbums: link(viewAlbums, genre)}
	if len(groups) > 1 {
		v.GenreChips = append(v.GenreChips, libraryKind{Label: "All", URL: link(v.View, ""), Count: len(albums), Selected: genre == ""})
		for _, g := range groups {
			v.GenreChips = append(v.GenreChips, libraryKind{Key: g.Name, Label: g.Name, URL: link(v.View, g.Name), Count: len(g.Albums), Selected: g.Name == genre})
		}
	}
	if genre != "" {
		for _, g := range groups {
			if g.Name == genre {
				groups = []genreGroup{g}
				break
			}
		}
	}
	v.Genres = groups
	v.Recent = recentCards(albums, u.app.RecentlyAdded(len(albums)), genre)
}

func containsGroup(groups []genreGroup, name string) bool {
	for _, g := range groups {
		if g.Name == name {
			return true
		}
	}
	return false
}

// recentCards are the cards of the albums added last, of one genre or all.
func recentCards(albums []app.LibraryAlbum, added []app.AddedAlbum, genre string) []albumCard {
	byPath := make(map[string]app.LibraryAlbum, len(albums))
	for _, a := range albums {
		byPath[a.Path] = a
	}
	var out []albumCard
	for _, ad := range added {
		a, ok := byPath[ad.Path]
		if !ok || genre != "" && groupOf(a) != genre {
			continue
		}
		c := cardOf(a)
		c.Added = ad.At
		if out = append(out, c); len(out) == recentAlbums {
			break
		}
	}
	return out
}

// groupOf is the genre an album is listed under: its genre folder, or for
// an album elsewhere in the library, its first folder.
func groupOf(a app.LibraryAlbum) string {
	if a.Folder != "" {
		return a.Genre
	}
	first, _, _ := strings.Cut(a.Path, "/")
	return first
}

// libraryTree groups albums by genre folder, sorted by artist and year as
// the index lists them, and each group's albums by artist; albums elsewhere
// in the library are grouped under their first folder.
func libraryTree(albums []app.LibraryAlbum) []genreGroup {
	var out []genreGroup
	lastArtist := ""
	for _, a := range albums {
		genre := groupOf(a)
		if len(out) == 0 || out[len(out)-1].Name != genre {
			out = append(out, genreGroup{Name: genre})
			lastArtist = ""
		}
		g := &out[len(out)-1]
		c := cardOf(a)
		if c.Artist != lastArtist {
			g.Artists++
			lastArtist = c.Artist
		}
		g.Albums = append(g.Albums, c)
		if c.Issues > 0 {
			g.Issues++
		}

		if a.Folder == "" {
			g.Loose = append(g.Loose, c)
			continue
		}
		if n := len(g.ArtistCards); n == 0 || g.ArtistCards[n-1].Name != a.Artist {
			g.ArtistCards = append(g.ArtistCards, artistCard{Name: a.Artist, Art: c})
		}
		ac := &g.ArtistCards[len(g.ArtistCards)-1]
		ac.Albums++
		if c.Issues > 0 {
			ac.Issues++
		}
		if c.Cover != "" || ac.Art.Cover == "" {
			ac.Art = c // the index lists an artist's albums oldest first
		}
	}
	return out
}
