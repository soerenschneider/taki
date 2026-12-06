package musicbrainz

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testClient talks to handler and records waits instead of sleeping.
func testClient(t *testing.T, handler http.HandlerFunc) (*Client, *[]time.Duration) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c := New("test", "test@example.com")
	c.base = srv.URL + "/"
	var waits []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		c.last = time.Time{} // no real time passes
		return nil
	}
	return c, &waits
}

func TestRetriesOn503(t *testing.T) {
	var calls atomic.Int32
	c, waits := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"id":"r1","title":"Album"}`))
	})
	rel, err := c.Release(context.Background(), "r1")
	if err != nil {
		t.Fatal(err)
	}
	if rel.Title != "Album" || calls.Load() != 3 {
		t.Fatalf("got %q after %d calls", rel.Title, calls.Load())
	}
	if len(*waits) != 2 {
		t.Fatalf("waits = %v", *waits)
	}
	for i, w := range *waits {
		if lo, hi := backoff[i]*3/4, backoff[i]*5/4; w < lo || w > hi {
			t.Errorf("wait %d = %s, want within [%s, %s]", i, w, lo, hi)
		}
	}
}

func TestHonoursRetryAfter(t *testing.T) {
	var calls atomic.Int32
	c, waits := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	if _, err := c.Release(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 1 || (*waits)[0] != 7*time.Second {
		t.Fatalf("waits = %v, want [7s]", *waits)
	}
}

func TestGivesUp(t *testing.T) {
	var calls atomic.Int32
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	_, err := c.Release(context.Background(), "r1")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if want := int32(len(backoff) + 1); calls.Load() != want {
		t.Fatalf("calls = %d, want %d", calls.Load(), want)
	}
}

func TestCachesResponses(t *testing.T) {
	var calls atomic.Int32
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"id":"r1"}`))
	})
	for range 3 {
		if _, err := c.Release(context.Background(), "r1"); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}

	// Expired entries are fetched again.
	c.cacheMu.Lock()
	for k, e := range c.cache {
		e.expires = time.Now().Add(-time.Second)
		c.cache[k] = e
	}
	c.cacheMu.Unlock()
	if _, err := c.Release(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestErrorsAreNotCached(t *testing.T) {
	var calls atomic.Int32
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	if _, err := c.Release(context.Background(), "r1"); err == nil {
		t.Fatal("want an error")
	}
	if _, err := c.Release(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
}

func TestCacheIsBounded(t *testing.T) {
	c := New("test", "x")
	for i := range cacheSize + 10 {
		c.store(strings.Repeat("u", i+1), nil, time.Hour)
	}
	if len(c.cache) > cacheSize {
		t.Fatalf("cache has %d entries", len(c.cache))
	}
}

func TestRecordingsByISRCSamples(t *testing.T) {
	var query string
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query().Get("query")
		_, _ = w.Write([]byte(`{"recordings":[]}`))
	})
	isrcs := make([]string, 25)
	for i := range isrcs {
		isrcs[i] = "ISRC" + string(rune('A'+i))
	}
	if _, err := c.RecordingsByISRC(context.Background(), isrcs); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(query, "isrc:"); n != maxISRCs {
		t.Fatalf("query has %d ISRCs, want %d: %s", n, maxISRCs, query)
	}
	// Spread over the list: first and a late one are both included.
	if !strings.Contains(query, `"ISRCA"`) || !strings.Contains(query, `"ISRCW"`) {
		t.Fatalf("not spread over the list: %s", query)
	}
}

func TestRetryAfter(t *testing.T) {
	for h, want := range map[string]time.Duration{
		"":      0,
		"3":     3 * time.Second,
		"-1":    0,
		"9999":  maxRetryAfter,
		"bogus": 0,
	} {
		if got := retryAfter(h); got != want {
			t.Errorf("retryAfter(%q) = %s, want %s", h, got, want)
		}
	}
}
