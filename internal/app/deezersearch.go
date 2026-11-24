package app

import (
	"context"
	"strconv"
	"strings"

	"github.com/soerenschneider/taki/internal/collection"
	"github.com/soerenschneider/taki/internal/deezer"
)

// DeezerSearch is a search on Deezer, compared with the library and the
// downloads.
type DeezerSearch struct {
	Query   string
	Artists []deezer.Artist
	Albums  []Release // best matches first
}

// searchArtists caps the artists a search shows; the albums are what one
// usually looks for.
const searchArtists = 4

// SearchDeezer finds artists and albums on Deezer, each album with whether
// the library or the downloads hold it.
func (a *App) SearchDeezer(ctx context.Context, query string) (DeezerSearch, error) {
	if a.deezer == nil {
		return DeezerSearch{}, errorf(Conflict, "Deezer lookups are off")
	}
	s := DeezerSearch{Query: strings.TrimSpace(query)}
	if s.Query == "" {
		return s, errorf(Invalid, "nothing to search for")
	}
	artists, err := a.deezer.SearchArtists(ctx, s.Query)
	if err != nil {
		return s, errorf(Upstream, "%v", err)
	}
	s.Artists = artists[:min(len(artists), searchArtists)]
	albums, err := a.deezer.SearchAlbums(ctx, s.Query, 30)
	if err != nil {
		return s, errorf(Upstream, "%v", err)
	}

	// One listing per album of an artist, as in a discography; a single
	// stays apart from its album.
	seen := map[string]bool{}
	byArtist := map[string]holdings{}
	for _, al := range albums {
		artistKey := collection.Key(al.Artist.Name)
		key := artistKey + "\x00" + titleKey(al.Title) + "\x00" + al.RecordType
		if seen[key] {
			continue
		}
		seen[key] = true
		h, ok := byArtist[artistKey]
		if !ok {
			h = a.holdings(al.Artist.Name)
			byArtist[artistKey] = h
		}
		s.Albums = append(s.Albums, h.release(al))
	}
	return s, nil
}

// CoverOffer is the cover Deezer has for an album, 1000×1000 as a rule.
type CoverOffer struct {
	Album deezer.Album
}

// goodCoverSide is the size a cover should have at least: smaller ones look
// blurred on large screens, and the check reports them. Uploads need only
// minCoverSide.
const goodCoverSide = 500

// LibraryCoverOffer finds the album on Deezer by its artist and title, and
// returns its cover.
func (a *App) LibraryCoverOffer(ctx context.Context, albumPath string) (CoverOffer, error) {
	if a.deezer == nil {
		return CoverOffer{}, errorf(Conflict, "Deezer lookups are off")
	}
	la, err := a.LibraryAlbum(albumPath)
	if err != nil {
		return CoverOffer{}, err
	}
	v := la.Values
	artist := v.AlbumArtist
	if artist == "" {
		if artist = v.Artist; artist == "" {
			artist, _ = MainArtist(v.Artists)
		}
	}
	if artist == "" || v.Album == "" {
		return CoverOffer{}, errorf(NotFound, "the album's artist and title are needed to find it on Deezer")
	}
	clean := func(s string) string { return strings.ReplaceAll(s, `"`, "") }
	found, err := a.deezer.SearchAlbums(ctx, `artist:"`+clean(artist)+`" album:"`+clean(titleOnly(v.Album))+`"`, 10)
	if err != nil {
		return CoverOffer{}, errorf(Upstream, "%v", err)
	}
	// Of the releases of that artist and title, the one most like the
	// album: a single of the title track often shares its title, with
	// other artwork.
	year := ""
	if m := yearPattern.FindStringSubmatch(v.Date); m != nil {
		year = m[1]
	}
	best, bestScore := deezer.Album{}, -1
	for _, al := range found {
		if collection.Key(al.Artist.Name) != collection.Key(artist) || titleKey(al.Title) != titleKey(v.Album) || al.CoverXL == "" {
			continue
		}
		if score := releaseLikeness(al, len(la.Tracks), year); score > bestScore {
			best, bestScore = al, score
		}
	}
	if bestScore < 0 {
		return CoverOffer{}, errorf(NotFound, "Deezer has no album “%s” by %s", v.Album, artist)
	}
	return CoverOffer{Album: best}, nil
}

// releaseLikeness scores how much a Deezer release is like a library
// album of that many tracks from that year: an album or EP rather than a
// single, the same number of tracks, the same year where Deezer says.
func releaseLikeness(al deezer.Album, tracks int, year string) int {
	score := 0
	if al.RecordType != "single" {
		score += 4
	}
	if al.Tracks > 0 && al.Tracks == tracks {
		score += 2
	}
	if year != "" && strings.HasPrefix(al.ReleaseDate, year) {
		score++
	}
	return score
}

// titleOnly leaves out of a title what Deezer's search might not have,
// such as "(Deluxe Edition)".
func titleOnly(title string) string {
	if t := strings.TrimSpace(bracketed.ReplaceAllString(title, "")); t != "" {
		return t
	}
	return title
}

// UseLibraryCoverOffer sets Deezer's cover on a library album, as
// SetLibraryCover would. The album is looked up again rather than trusting
// a URL from the page.
func (a *App) UseLibraryCoverOffer(ctx context.Context, albumPath string) (Cover, error) {
	offer, err := a.LibraryCoverOffer(ctx, albumPath)
	if err != nil {
		return Cover{}, err
	}
	data, err := a.deezer.Image(ctx, offer.Album.CoverXL, MaxCoverBytes)
	if err != nil {
		return Cover{}, errorf(Upstream, "%v", err)
	}
	return a.SetLibraryCover(ctx, albumPath, data)
}

// DownloadCoverOffer returns the cover of a downloaded album on Deezer,
// where its ID comes from.
func (a *App) DownloadCoverOffer(ctx context.Context, albumID string) (CoverOffer, error) {
	if a.deezer == nil {
		return CoverOffer{}, errorf(Conflict, "Deezer lookups are off")
	}
	if err := validateAlbumID(albumID); err != nil {
		return CoverOffer{}, err
	}
	id, _ := strconv.ParseInt(albumID, 10, 64)
	al, err := a.deezer.Album(ctx, id)
	if err != nil {
		return CoverOffer{}, errorf(Upstream, "%v", err)
	}
	if al.CoverXL == "" {
		return CoverOffer{}, errorf(NotFound, "Deezer has no cover for this album")
	}
	return CoverOffer{Album: al}, nil
}

// UseDownloadCoverOffer sets Deezer's cover on a downloaded album, as
// SetCover would.
func (a *App) UseDownloadCoverOffer(ctx context.Context, albumID string) (Cover, error) {
	offer, err := a.DownloadCoverOffer(ctx, albumID)
	if err != nil {
		return Cover{}, err
	}
	data, err := a.deezer.Image(ctx, offer.Album.CoverXL, MaxCoverBytes)
	if err != nil {
		return Cover{}, errorf(Upstream, "%v", err)
	}
	return a.SetCover(ctx, albumID, data)
}
