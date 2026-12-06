package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/soerenschneider/taki/internal/collection"
	"github.com/soerenschneider/taki/internal/deezer"
)

// Release is an album of an artist's Deezer discography and whether the
// library or the downloads hold it.
type Release struct {
	deezer.Album
	Year string `json:"year"`
	// Status is "library", "downloaded", "queued", "waiting" (for a usable
	// ARL), "upcoming" (released after today, so not downloadable yet) or
	// "missing".
	Status string `json:"status"`
	// LibraryPath is the library album, DownloadID the downloaded one.
	LibraryPath string `json:"libraryPath,omitempty"`
	DownloadID  string `json:"downloadId,omitempty"`
}

// Discography is an artist's Deezer discography compared with the library.
type Discography struct {
	Artist deezer.Artist
	// Others are other Deezer artists of the same name, to pick instead
	// when the match is wrong.
	Others   []deezer.Artist
	Releases []Release // newest first
}

// artistRef is the Deezer artist a library artist is matched to. Picked
// marks a match the user chose, which is never replaced.
type artistRef struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Picked bool   `json:"picked,omitempty"`
}

// DeezerCatalogEnabled reports whether discographies can be looked up.
func (a *App) DeezerCatalogEnabled() bool { return a.deezer != nil }

// ArtistDiscography looks the library artist name up on Deezer and
// compares the discography with the library and the downloads. pick, when
// not 0, chooses the Deezer artist, and the choice is kept.
func (a *App) ArtistDiscography(ctx context.Context, name string, pick int64) (Discography, error) {
	if a.deezer == nil {
		return Discography{}, errorf(Conflict, "Deezer lookups are off")
	}
	name = strings.TrimSpace(name)
	if collection.Key(name) == "" {
		return Discography{}, errorf(Invalid, "no artist name given")
	}
	found, err := a.deezer.SearchArtists(ctx, name)
	if err != nil {
		return Discography{}, errorf(Upstream, "%v", err)
	}
	same := sameName(found, name)

	var d Discography
	ref, known := a.artistRef(name)
	switch {
	case pick != 0:
		i := slices.IndexFunc(found, func(x deezer.Artist) bool { return x.ID == pick })
		if i >= 0 {
			d.Artist = found[i]
		} else if d.Artist, err = a.deezer.Artist(ctx, pick); err != nil {
			return Discography{}, errorf(Upstream, "%v", err)
		}
		a.setArtistRef(name, artistRef{ID: d.Artist.ID, Name: d.Artist.Name, Picked: true})
	case known:
		if i := slices.IndexFunc(found, func(x deezer.Artist) bool { return x.ID == ref.ID }); i >= 0 {
			d.Artist = found[i]
		} else if d.Artist, err = a.deezer.Artist(ctx, ref.ID); err != nil {
			return Discography{}, errorf(Upstream, "%v", err)
		}
	case len(same) > 0:
		d.Artist = same[0]
		a.setArtistRef(name, artistRef{ID: d.Artist.ID, Name: d.Artist.Name})
	default:
		return Discography{}, errorf(NotFound, "%v: %q", deezer.ErrNoArtist, name)
	}
	for _, x := range same {
		if x.ID != d.Artist.ID {
			d.Others = append(d.Others, x)
		}
	}

	albums, err := a.deezer.ArtistAlbums(ctx, d.Artist.ID)
	if err != nil {
		return Discography{}, errorf(Upstream, "%v", err)
	}
	h := a.holdings(name)
	for _, al := range uniqueAlbums(albums) {
		d.Releases = append(d.Releases, h.release(al))
	}
	slices.SortStableFunc(d.Releases, func(x, y Release) int { return cmp.Compare(y.ReleaseDate, x.ReleaseDate) })
	return d, nil
}

// sameName returns the artists named name, as library folders are matched,
// most fans first.
func sameName(artists []deezer.Artist, name string) []deezer.Artist {
	key := collection.Key(name)
	var out []deezer.Artist
	for _, x := range artists {
		if collection.Key(x.Name) == key {
			out = append(out, x)
		}
	}
	slices.SortStableFunc(out, func(x, y deezer.Artist) int { return y.Fans - x.Fans })
	return out
}

// deezerArtist returns the Deezer artist of a library artist: the kept
// match, or else the artist of that name with the most fans, which is then
// kept.
func (a *App) deezerArtist(ctx context.Context, name string) (artistRef, error) {
	if ref, ok := a.artistRef(name); ok {
		return ref, nil
	}
	found, err := a.deezer.SearchArtists(ctx, name)
	if err != nil {
		return artistRef{}, err
	}
	same := sameName(found, name)
	if len(same) == 0 {
		return artistRef{}, deezer.ErrNoArtist
	}
	ref := artistRef{ID: same[0].ID, Name: same[0].Name}
	a.setArtistRef(name, ref)
	return ref, nil
}

// uniqueAlbums merges the listings of one album, such as a clean and an
// explicit version or a deluxe edition, keeping the explicit, else the
// first, listing. A single stays apart from an album of the same title, as
// singles of a title track often are.
func uniqueAlbums(albums []deezer.Album) []deezer.Album {
	var out []deezer.Album
	index := map[string]int{}
	for _, al := range albums {
		key := titleKey(al.Title) + "\x00" + al.RecordType
		i, ok := index[key]
		if !ok {
			index[key] = len(out)
			out = append(out, al)
			continue
		}
		if al.Explicit && !out[i].Explicit {
			out[i] = al
		}
	}
	return out
}

// bracketed matches parts of a title in brackets, and the " - EP" and
// " - Single" Deezer sometimes appends.
var bracketed = regexp.MustCompile(`\s*(\([^)]*\)|\[[^\]]*\])|\s+-\s+(EP|Single)$`)

// titleKey reduces an album title for matching across listings and with
// the library: "(Deluxe Edition)", "[Remastered]" and the like are left
// out, and so are case, accents and punctuation.
func titleKey(title string) string {
	if k := collection.Key(bracketed.ReplaceAllString(title, "")); k != "" {
		return k
	}
	return collection.Key(title)
}

// holdings are an artist's albums in the library and the downloads.
type holdings struct {
	library   map[string]string // title key → library album path
	downloads map[string]string // title key → album ID
	ids       map[string]bool   // IDs of downloaded albums
	queued    map[string]bool   // IDs of albums being downloaded
	waiting   map[string]bool   // IDs of albums waiting for a usable ARL
}

// holdings collects what the library and the downloads hold of an artist.
func (a *App) holdings(artist string) holdings {
	h := holdings{library: map[string]string{}, downloads: map[string]string{}, ids: map[string]bool{}, queued: map[string]bool{}, waiting: map[string]bool{}}
	key := collection.Key(artist)
	if a.catalog != nil {
		for _, al := range a.catalog.State().Albums {
			parts := strings.Split(al.Path, "/")
			byFolder := len(parts) == 3 && collection.Key(parts[1]) == key
			byTags := false
			titles := []string{path.Base(al.Path)}
			if m := albumFolderPattern.FindStringSubmatch(titles[0]); m != nil {
				titles[0] = m[2]
			}
			for _, t := range al.Tracks {
				if t.Error != "" {
					continue
				}
				byTags = collection.Key(t.Tag("ALBUMARTIST")) == key || collection.Key(t.Tag("ARTIST")) == key
				titles = append(titles, t.Tag("ALBUM"))
				break
			}
			if byFolder || byTags {
				for _, t := range titles {
					if t != "" {
						h.library[titleKey(t)] = al.Path
					}
				}
			}
		}
	}
	if a.library != nil {
		for _, al := range a.library.Albums() {
			h.ids[al.ID] = true
			if artistPart, title, ok := strings.Cut(al.Dir, " - "); ok && collection.Key(artistPart) == key {
				h.downloads[titleKey(title)] = al.ID
			}
		}
	}
	a.mu.Lock()
	for _, j := range a.jobs {
		switch {
		case j.Status == Waiting:
			h.waiting[j.AlbumID] = true
		case !j.Done():
			h.queued[j.AlbumID] = true
		}
	}
	a.mu.Unlock()
	return h
}

// release says whether the library or the downloads hold an album.
func (h holdings) release(al deezer.Album) Release {
	r := Release{Album: al, Status: "missing"}
	if len(al.ReleaseDate) >= 4 {
		r.Year = al.ReleaseDate[:4]
	}
	id := strconv.FormatInt(al.ID, 10)
	key := titleKey(al.Title)
	switch {
	case h.queued[id]:
		r.Status = "queued"
	case h.waiting[id]:
		r.Status = "waiting"
	case h.library[key] != "":
		r.Status, r.LibraryPath = "library", h.library[key]
	case h.ids[id]:
		r.Status, r.DownloadID = "downloaded", id
	case h.downloads[key] != "":
		r.Status, r.DownloadID = "downloaded", h.downloads[key]
	case upcoming(al.ReleaseDate, time.Now()):
		r.Status = "upcoming"
	}
	return r
}

// upcoming reports whether a release date, YYYY-MM-DD, is after now's
// day: Deezer lists albums before their release, but cannot stream them
// yet.
func upcoming(releaseDate string, now time.Time) bool {
	return releaseDate > now.Format(time.DateOnly)
}

// artistRef returns the kept Deezer match of a library artist.
func (a *App) artistRef(name string) (artistRef, bool) {
	a.deezerMu.Lock()
	defer a.deezerMu.Unlock()
	a.loadArtistRefs()
	ref, ok := a.artistRefs[collection.Key(name)]
	return ref, ok
}

// setArtistRef keeps a match, unless the user picked another one.
func (a *App) setArtistRef(name string, ref artistRef) {
	a.deezerMu.Lock()
	defer a.deezerMu.Unlock()
	a.loadArtistRefs()
	key := collection.Key(name)
	if old, ok := a.artistRefs[key]; ok && old.Picked && !ref.Picked {
		return
	}
	a.artistRefs[key] = ref
	if a.deezerDir == "" {
		return
	}
	if err := writeJSON(filepath.Join(a.deezerDir, "deezer-artists.json"), a.artistRefs); err != nil {
		log.Printf("deezer artists: %v", err)
	}
}

// loadArtistRefs reads the kept matches once; a.deezerMu is held.
func (a *App) loadArtistRefs() {
	if a.artistRefs != nil {
		return
	}
	a.artistRefs = map[string]artistRef{}
	if a.deezerDir == "" {
		return
	}
	p := filepath.Join(a.deezerDir, "deezer-artists.json")
	data, err := os.ReadFile(p)
	if err == nil {
		err = json.Unmarshal(data, &a.artistRefs)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("deezer artists: ignoring %s: %v", p, err)
	}
}

// writeJSON writes v to path as indented JSON, replacing the file at once.
func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
