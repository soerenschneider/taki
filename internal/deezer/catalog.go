package deezer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Catalog reads Deezer's public API: artists and their albums. It needs no
// login. Requests are spaced out to stay within Deezer's quota of 50 per
// five seconds, and a request over quota is retried.
type Catalog struct {
	// Base is the API's address, without a trailing slash.
	Base string
	HTTP *http.Client
	// Gap is the least time between two requests.
	Gap time.Duration
	// Images is where cover images are fetched from; Image refuses other
	// addresses.
	Images string

	mu   sync.Mutex
	last time.Time
}

// NewCatalog returns a Catalog of the real API.
func NewCatalog() *Catalog {
	return &Catalog{Base: "https://api.deezer.com", Images: "https://cdn-images.dzcdn.net/",
		HTTP: &http.Client{Timeout: 20 * time.Second}, Gap: 500 * time.Millisecond}
}

// Artist is an artist on Deezer.
type Artist struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Fans    int    `json:"nb_fan"`
	Albums  int    `json:"nb_album"`
	Picture string `json:"picture_medium"`
	Link    string `json:"link"`
}

// Album is an album of an artist's discography.
type Album struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	ReleaseDate string `json:"release_date"` // YYYY-MM-DD
	// RecordType is "album", "ep", "single" or "compile".
	RecordType string `json:"record_type"`
	Explicit   bool   `json:"explicit_lyrics"`
	Cover      string `json:"cover_medium"` // 250×250
	CoverXL    string `json:"cover_xl"`     // 1000×1000
	Link       string `json:"link"`
	Tracks     int    `json:"nb_tracks"`
	// Artist is set by searches and Album, not in a discography.
	Artist AlbumArtist `json:"artist"`
}

// AlbumArtist is the main artist of an album.
type AlbumArtist struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// apiError is how the API reports a failure, with status 200.
type apiError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Code    int    `json:"code"`
}

// quotaExceeded is the code of a request over quota.
const quotaExceeded = 4

// SearchArtists finds artists by name, best matches first.
func (c *Catalog) SearchArtists(ctx context.Context, name string) ([]Artist, error) {
	var res struct {
		Data []Artist `json:"data"`
	}
	err := c.get(ctx, "/search/artist?"+url.Values{"q": {name}, "limit": {"25"}}.Encode(), &res)
	return res.Data, err
}

// SearchAlbums finds albums, best matches first. The query may use
// Deezer's fields, e.g. artist:"Gojira" album:"Magma".
func (c *Catalog) SearchAlbums(ctx context.Context, query string, limit int) ([]Album, error) {
	var res struct {
		Data []Album `json:"data"`
	}
	err := c.get(ctx, "/search/album?"+url.Values{"q": {query}, "limit": {strconv.Itoa(limit)}}.Encode(), &res)
	return res.Data, err
}

// Album returns an album by ID.
func (c *Catalog) Album(ctx context.Context, id int64) (Album, error) {
	var al Album
	err := c.get(ctx, "/album/"+strconv.FormatInt(id, 10), &al)
	return al, err
}

// Image fetches a cover image of an album, at most limit bytes. Only
// Deezer's image server is asked, whatever the URL says.
func (c *Catalog) Image(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	if c.Images == "" || !strings.HasPrefix(rawURL, c.Images) {
		return nil, fmt.Errorf("not a Deezer image: %q", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch the cover from Deezer: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch the cover from Deezer: unexpected status %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("fetch the cover from Deezer: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("the cover on Deezer is larger than %d bytes", limit)
	}
	return data, nil
}

// Artist returns an artist by ID.
func (c *Catalog) Artist(ctx context.Context, id int64) (Artist, error) {
	var a Artist
	err := c.get(ctx, "/artist/"+strconv.FormatInt(id, 10), &a)
	return a, err
}

// ArtistAlbums returns an artist's whole discography, following the pages.
func (c *Catalog) ArtistAlbums(ctx context.Context, id int64) ([]Album, error) {
	var out []Album
	next := "/artist/" + strconv.FormatInt(id, 10) + "/albums?limit=100"
	for page := 0; next != "" && page < 20; page++ {
		var res struct {
			Data []Album `json:"data"`
			Next string  `json:"next"`
		}
		if err := c.get(ctx, next, &res); err != nil {
			return nil, err
		}
		out = append(out, res.Data...)
		next = ""
		if res.Next != "" {
			// Follow only pages of the same API.
			if rest, ok := strings.CutPrefix(res.Next, c.Base); ok {
				next = rest
			}
		}
	}
	return out, nil
}

// get fetches path and decodes its JSON into v.
func (c *Catalog) get(ctx context.Context, path string, v any) error {
	for attempt := 0; ; attempt++ {
		if err := c.wait(ctx); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+path, nil)
		if err != nil {
			return err
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return fmt.Errorf("contact Deezer: %w", err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if err != nil {
			return fmt.Errorf("contact Deezer: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("contact Deezer: unexpected status %s", resp.Status)
		}
		var failure struct {
			Error *apiError `json:"error"`
		}
		if json.Unmarshal(body, &failure) == nil && failure.Error != nil {
			if failure.Error.Code == quotaExceeded && attempt < 5 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(attempt+1) * time.Second):
				}
				continue
			}
			return fmt.Errorf("look up on Deezer: %s", failure.Error.Message)
		}
		if err := json.Unmarshal(body, v); err != nil {
			return fmt.Errorf("decode Deezer's answer to %s: %w", path, err)
		}
		return nil
	}
}

// wait spaces requests out by Gap.
func (c *Catalog) wait(ctx context.Context) error {
	c.mu.Lock()
	next := c.last.Add(c.Gap)
	now := time.Now()
	if next.Before(now) {
		next = now
	}
	c.last = next
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(next)):
		return nil
	}
}

// ErrNoArtist means no artist on Deezer has the name.
var ErrNoArtist = errors.New("no artist of this name on Deezer")
