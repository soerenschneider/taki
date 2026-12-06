// Package musicbrainz is a small client for the MusicBrainz web service
// (https://musicbrainz.org/doc/MusicBrainz_API). It follows the service's
// rules: a User-Agent with contact details, at most one request per
// second and backing off on 503. Responses are cached in memory.
package musicbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	baseURL  = "https://musicbrainz.org/ws/2/"
	minGap   = 1100 * time.Millisecond
	maxISRCs = 10 // per lookup: enough to find the release, light on the search server

	releaseTTL    = 24 * time.Hour // releases by MBID rarely change
	searchTTL     = time.Hour
	cacheSize     = 500
	maxRetryAfter = time.Minute
)

// backoff is how long to wait before retrying after a 503, which
// MusicBrainz answers when a client is too fast or the service is busy.
// A Retry-After header takes precedence.
var backoff = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}

// ErrUnavailable means MusicBrainz could not be reached or refused service.
var ErrUnavailable = errors.New("MusicBrainz is unavailable")

type Client struct {
	http      *http.Client
	userAgent string
	base      string
	sleep     func(context.Context, time.Duration) error

	mu   sync.Mutex // serialises requests to honour the rate limit
	last time.Time

	cacheMu sync.Mutex
	cache   map[string]cached
}

type cached struct {
	body    []byte
	expires time.Time
}

// New returns a client identifying itself with contact, an email address or
// URL, as MusicBrainz requires.
func New(version, contact string) *Client {
	return &Client{
		http:      &http.Client{Timeout: 20 * time.Second},
		userAgent: fmt.Sprintf("taki/%s ( %s )", version, contact),
		base:      baseURL,
		sleep:     sleep,
		cache:     map[string]cached{},
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) get(ctx context.Context, path string, q url.Values, ttl time.Duration, out any) error {
	q.Set("fmt", "json")
	u := c.base + path + "?" + q.Encode()

	body, ok := c.cached(u)
	if !ok {
		var err error
		if body, err = c.fetch(ctx, u, path); err != nil {
			return err
		}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("MusicBrainz: decode %s: %w", path, err)
	}
	if !ok {
		c.store(u, body, ttl)
	}
	return nil
}

func (c *Client) fetch(ctx context.Context, u, path string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Another request may have fetched it while this one waited.
	if body, ok := c.cached(u); ok {
		return body, nil
	}
	var wait time.Duration
	for attempt := 0; ; attempt++ {
		if wait = max(wait, minGap-time.Since(c.last)); wait > 0 {
			if err := c.sleep(ctx, wait); err != nil {
				return nil, err
			}
		}
		c.last = time.Now()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", "application/json")
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}

		switch {
		case resp.StatusCode == http.StatusOK:
			return body, nil
		case resp.StatusCode == http.StatusServiceUnavailable && attempt < len(backoff):
			// Rate limited or overloaded: back off, as MusicBrainz asks.
			wait = retryAfter(resp.Header.Get("Retry-After"))
			if wait == 0 {
				wait = jitter(backoff[attempt])
			}
			log.Printf("MusicBrainz: 503 for %s, retry %d/%d in %s", path, attempt+1, len(backoff), wait.Round(100*time.Millisecond))
		case resp.StatusCode == http.StatusServiceUnavailable:
			log.Printf("MusicBrainz: 503 for %s, giving up after %d retries", path, len(backoff))
			return nil, fmt.Errorf("%w: %s for %s", ErrUnavailable, resp.Status, path)
		case resp.StatusCode == http.StatusNotFound:
			return nil, fmt.Errorf("MusicBrainz: %s not found", path)
		default:
			return nil, fmt.Errorf("%w: %s for %s", ErrUnavailable, resp.Status, path)
		}
	}
}

// retryAfter parses a Retry-After header in seconds or as a date; zero if
// absent or unusable.
func retryAfter(h string) time.Duration {
	if h == "" {
		return 0
	}
	var d time.Duration
	if secs, err := strconv.Atoi(h); err == nil {
		d = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(h); err == nil {
		d = time.Until(t)
	}
	return min(max(d, 0), maxRetryAfter)
}

// jitter spreads d by ±25% so retries don't arrive in lockstep.
func jitter(d time.Duration) time.Duration {
	return d*3/4 + rand.N(d/2)
}

func (c *Client) cached(u string) ([]byte, bool) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	e, ok := c.cache[u]
	if !ok || time.Now().After(e.expires) {
		return nil, false
	}
	return e.body, true
}

func (c *Client) store(u string, body []byte, ttl time.Duration) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	now := time.Now()
	if len(c.cache) >= cacheSize {
		for k, e := range c.cache {
			if now.After(e.expires) {
				delete(c.cache, k)
			}
		}
	}
	if len(c.cache) >= cacheSize {
		var oldest string
		for k, e := range c.cache {
			if oldest == "" || e.expires.Before(c.cache[oldest].expires) {
				oldest = k
			}
		}
		delete(c.cache, oldest)
	}
	c.cache[u] = cached{body: body, expires: now.Add(ttl)}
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
// the releases they appear on. At most maxISRCs, spread over the list, are
// looked up: a few are enough to identify the release.
func (c *Client) RecordingsByISRC(ctx context.Context, isrcs []string) ([]Recording, error) {
	isrcs = sample(isrcs, maxISRCs)
	terms := make([]string, len(isrcs))
	for i, isrc := range isrcs {
		terms[i] = "isrc:" + quote(isrc)
	}
	var res struct {
		Recordings []Recording `json:"recordings"`
	}
	q := url.Values{"query": {strings.Join(terms, " OR ")}, "limit": {"100"}}
	if err := c.get(ctx, "recording", q, searchTTL, &res); err != nil {
		return nil, err
	}
	return res.Recordings, nil
}

// sample picks n items evenly spread over s, so every disc is represented.
func sample(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	out := make([]string, n)
	for i := range out {
		out[i] = s[i*len(s)/n]
	}
	return out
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
	if err := c.get(ctx, "release", url.Values{"query": {query}, "limit": {"10"}}, searchTTL, &res); err != nil {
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
	if err := c.get(ctx, "release/"+url.PathEscape(id), q, releaseTTL, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// quote makes s a phrase in a Lucene query.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
