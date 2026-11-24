// Package musicbrainz is a small client for the MusicBrainz web service
// (https://musicbrainz.org/doc/MusicBrainz_API). It follows the service's
// rules: a User-Agent with contact details and at most one request per
// second.
package musicbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	baseURL  = "https://musicbrainz.org/ws/2/"
	minGap   = 1100 * time.Millisecond
	maxISRCs = 40 // per search query, to keep URLs short
)

// backoff is how long to wait before retrying after a 503, which
// MusicBrainz answers when a client is too fast or the service is busy.
var backoff = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}

// ErrUnavailable means MusicBrainz could not be reached or refused service.
var ErrUnavailable = errors.New("MusicBrainz is unavailable")

type Client struct {
	http      *http.Client
	userAgent string

	mu   sync.Mutex // serialises requests to honour the rate limit
	last time.Time
}

// New returns a client identifying itself with contact, an email address or
// URL, as MusicBrainz requires.
func New(version, contact string) *Client {
	return &Client{
		http:      &http.Client{Timeout: 20 * time.Second},
		userAgent: fmt.Sprintf("taki/%s ( %s )", version, contact),
	}
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	q.Set("fmt", "json")
	u := baseURL + path + "?" + q.Encode()

	c.mu.Lock()
	defer c.mu.Unlock()
	for attempt := 0; ; attempt++ {
		if wait := minGap - time.Since(c.last); wait > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		c.last = time.Now()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", "application/json")
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnavailable, err)
		}

		switch {
		case resp.StatusCode == http.StatusOK:
			if err := json.Unmarshal(body, out); err != nil {
				return fmt.Errorf("MusicBrainz: decode %s: %w", path, err)
			}
			return nil
		case resp.StatusCode == http.StatusServiceUnavailable && attempt < len(backoff):
			// Rate limited or overloaded: back off, as MusicBrainz asks.
			c.last = time.Now().Add(backoff[attempt] - minGap)
			continue
		case resp.StatusCode == http.StatusNotFound:
			return fmt.Errorf("MusicBrainz: %s not found", path)
		default:
			return fmt.Errorf("%w: %s for %s", ErrUnavailable, resp.Status, path)
		}
	}
}

type Credit struct {
	Name       string `json:"name"`
	JoinPhrase string `json:"joinphrase"`
	Artist     struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"artist"`
}

// CreditString renders an artist credit the way MusicBrainz displays it,
// e.g. "Simon & Garfunkel" or "A feat. B".
func CreditString(cs []Credit) string {
	var b strings.Builder
	for _, c := range cs {
		b.WriteString(c.Name)
		b.WriteString(c.JoinPhrase)
	}
	return strings.TrimSpace(b.String())
}

type Genre struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// ReleaseRef is a release as search results describe it.
type ReleaseRef struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Date         string `json:"date"`
	Country      string `json:"country"`
	Status       string `json:"status"`
	TrackCount   int    `json:"track-count"`
	Score        int    `json:"score"`
	ReleaseGroup struct {
		PrimaryType string `json:"primary-type"`
	} `json:"release-group"`
}

type Recording struct {
	ID       string       `json:"id"`
	Title    string       `json:"title"`
	ISRCs    []string     `json:"isrcs"`
	Releases []ReleaseRef `json:"releases"`
}

// RecordingsByISRC finds the recordings with any of the ISRCs, together with
// the releases they appear on.
func (c *Client) RecordingsByISRC(ctx context.Context, isrcs []string) ([]Recording, error) {
	var all []Recording
	for start := 0; start < len(isrcs); start += maxISRCs {
		chunk := isrcs[start:min(start+maxISRCs, len(isrcs))]
		terms := make([]string, len(chunk))
		for i, isrc := range chunk {
			terms[i] = "isrc:" + quote(isrc)
		}
		var res struct {
			Recordings []Recording `json:"recordings"`
		}
		q := url.Values{"query": {strings.Join(terms, " OR ")}, "limit": {"100"}}
		if err := c.get(ctx, "recording", q, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Recordings...)
	}
	return all, nil
}

// SearchReleases finds releases by album title and artist.
func (c *Client) SearchReleases(ctx context.Context, artist, album string) ([]ReleaseRef, error) {
	query := "release:" + quote(album)
	if artist != "" {
		query += " AND artist:" + quote(artist)
	}
	var res struct {
		Releases []ReleaseRef `json:"releases"`
	}
	if err := c.get(ctx, "release", url.Values{"query": {query}, "limit": {"10"}}, &res); err != nil {
		return nil, err
	}
	return res.Releases, nil
}

type Track struct {
	ID           string   `json:"id"`
	Number       string   `json:"number"`
	Position     int      `json:"position"`
	Title        string   `json:"title"`
	Length       int      `json:"length"` // milliseconds; 0 if unknown
	ArtistCredit []Credit `json:"artist-credit"`
	Recording    struct {
		ID     string   `json:"id"`
		Title  string   `json:"title"`
		Length int      `json:"length"`
		ISRCs  []string `json:"isrcs"`
	} `json:"recording"`
}

type Medium struct {
	Position int     `json:"position"`
	Format   string  `json:"format"`
	Tracks   []Track `json:"tracks"`
}

type Release struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Date         string   `json:"date"`
	Country      string   `json:"country"`
	Status       string   `json:"status"`
	Barcode      string   `json:"barcode"`
	ArtistCredit []Credit `json:"artist-credit"`
	LabelInfo    []struct {
		Label *struct {
			Name string `json:"name"`
		} `json:"label"`
	} `json:"label-info"`
	ReleaseGroup struct {
		ID               string  `json:"id"`
		FirstReleaseDate string  `json:"first-release-date"`
		PrimaryType      string  `json:"primary-type"`
		Genres           []Genre `json:"genres"`
	} `json:"release-group"`
	Genres []Genre  `json:"genres"`
	Media  []Medium `json:"media"`
}

// Release looks up a release with its tracks, recordings, labels and genres.
func (c *Client) Release(ctx context.Context, id string) (*Release, error) {
	var r Release
	q := url.Values{"inc": {"recordings artist-credits labels release-groups genres isrcs"}}
	if err := c.get(ctx, "release/"+url.PathEscape(id), q, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// quote makes s a phrase in a Lucene query.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
