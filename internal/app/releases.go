package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/soerenschneider/taki/internal/collection"
	"github.com/soerenschneider/taki/internal/deezer"
)

// releaseWindow is how long after its release date an album counts as new.
const releaseWindow = 90 * 24 * time.Hour

// newReleaseTypes are the record types looked for; singles and
// compilations are left out.
var newReleaseTypes = []string{"album", "ep"}

// NewRelease is a recent album of a library artist that the library does
// not hold.
type NewRelease struct {
	Release
	Artist string `json:"artist"` // as the library names it
}

// releaseState is what the last check found, kept across restarts.
type releaseState struct {
	CheckedAt time.Time    `json:"checkedAt"`
	Err       string       `json:"error,omitempty"`
	Releases  []NewRelease `json:"releases"`
	// Dismissed are the IDs of the releases the user ignores, and Ignored
	// what they were, kept for the settings to list them; releases ignored
	// before Ignored existed have only their ID.
	Dismissed []int64                  `json:"dismissed,omitempty"`
	Ignored   map[int64]IgnoredRelease `json:"ignored,omitempty"`
}

// IgnoredRelease is a new release the user ignores, and since when.
type IgnoredRelease struct {
	NewRelease
	IgnoredAt time.Time `json:"ignoredAt"`
}

type releaseWatch struct {
	mu       sync.Mutex
	state    releaseState
	loaded   bool
	checking bool
	interval time.Duration
	trigger  chan struct{}
	// startDelay and poll are releaseStartDelay and how often the index is
	// looked at while waiting for it; tests shorten them.
	startDelay, poll time.Duration
}

// NewReleases is the new releases as the downloads page shows them.
type NewReleases struct {
	Enabled, Checking bool
	CheckedAt         time.Time
	Err               string
	// Releases leaves out dismissed ones and those the library holds by
	// now, newest first; their Status is current.
	Releases []NewRelease
}

// NewReleases returns what the last check found.
func (a *App) NewReleases() NewReleases {
	w := &a.releases
	w.mu.Lock()
	a.loadReleases()
	v := NewReleases{Enabled: a.releasesEnabled(), Checking: w.checking, CheckedAt: w.state.CheckedAt, Err: w.state.Err}
	found, dismissed := slices.Clone(w.state.Releases), w.state.Dismissed
	w.mu.Unlock()

	byArtist := map[string]holdings{}
	for _, r := range found {
		if slices.Contains(dismissed, r.ID) {
			continue
		}
		key := collection.Key(r.Artist)
		h, ok := byArtist[key]
		if !ok {
			h = a.holdings(r.Artist)
			byArtist[key] = h
		}
		r.Release = h.release(r.Album)
		if r.Status != "library" {
			v.Releases = append(v.Releases, r)
		}
	}
	return v
}

func (a *App) releasesEnabled() bool {
	return a.deezer != nil && a.catalog != nil && a.releases.interval > 0
}

// CheckNewReleases asks for a check soon, without waiting for it.
func (a *App) CheckNewReleases() error {
	if !a.releasesEnabled() {
		return errorf(Conflict, "new release checks are off; set newReleasesInterval in the config")
	}
	select {
	case a.releases.trigger <- struct{}{}:
	default: // a check is pending
	}
	return nil
}

// DismissRelease ignores a new release for good, until RestoreRelease.
func (a *App) DismissRelease(id int64) error {
	w := &a.releases
	w.mu.Lock()
	defer w.mu.Unlock()
	a.loadReleases()
	i := slices.IndexFunc(w.state.Releases, func(r NewRelease) bool { return r.ID == id })
	if i < 0 {
		return errorf(NotFound, "no such new release")
	}
	if !slices.Contains(w.state.Dismissed, id) {
		w.state.Dismissed = append(w.state.Dismissed, id)
	}
	if w.state.Ignored == nil {
		w.state.Ignored = map[int64]IgnoredRelease{}
	}
	w.state.Ignored[id] = IgnoredRelease{NewRelease: w.state.Releases[i], IgnoredAt: time.Now().UTC()}
	a.saveReleases()
	return nil
}

// IgnoredReleases lists the releases the user ignores, most recently
// ignored first. One ignored before taki kept what it was has only its
// ID and a link to it.
func (a *App) IgnoredReleases() []IgnoredRelease {
	w := &a.releases
	w.mu.Lock()
	defer w.mu.Unlock()
	a.loadReleases()
	out := make([]IgnoredRelease, 0, len(w.state.Dismissed))
	for _, id := range w.state.Dismissed {
		r, ok := w.state.Ignored[id]
		if !ok {
			r.ID, r.Link = id, fmt.Sprintf("https://www.deezer.com/album/%d", id)
		}
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(x, y IgnoredRelease) int { return y.IgnoredAt.Compare(x.IgnoredAt) })
	return out
}

// RestoreRelease stops ignoring a release: it shows among the new releases
// again while it is new, and is not left out of later checks.
func (a *App) RestoreRelease(id int64) error {
	w := &a.releases
	w.mu.Lock()
	defer w.mu.Unlock()
	a.loadReleases()
	i := slices.Index(w.state.Dismissed, id)
	if i < 0 {
		return errorf(NotFound, "the release is not ignored")
	}
	w.state.Dismissed = slices.Delete(w.state.Dismissed, i, i+1)
	delete(w.state.Ignored, id)
	a.saveReleases()
	return nil
}

// releaseStartDelay is how long after a start a due check waits, so that
// a service restarting again and again does not ask Deezer every time.
const releaseStartDelay = 10 * time.Minute

// watchReleases checks for new releases every interval, and when asked.
// A check due at the start waits for startDelay first. Each check waits
// for this run's library index, as the one kept from the last run may miss
// artists, but not for longer than 10 minutes after the start.
func (a *App) watchReleases(ctx context.Context) {
	w := &a.releases
	started := time.Now()
	for {
		w.mu.Lock()
		a.loadReleases()
		due := w.state.CheckedAt.Add(w.interval)
		w.mu.Unlock()
		if earliest := started.Add(w.startDelay); due.Before(earliest) {
			due = earliest
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(due)):
		case <-w.trigger:
		}
		for a.catalog.State().ScannedAt.Before(started) && time.Since(started) < 10*time.Minute {
			select {
			case <-ctx.Done():
				return
			case <-time.After(w.poll):
			}
		}
		if err := a.checkReleases(ctx); err != nil && ctx.Err() != nil {
			return
		}
	}
}

// checkReleases looks up every artist of the library on Deezer and keeps
// their albums and EPs of the last releaseWindow that the library does not
// hold. An artist that cannot be looked up is skipped.
func (a *App) checkReleases(ctx context.Context) error {
	w := &a.releases
	w.mu.Lock()
	if w.checking {
		w.mu.Unlock()
		return nil
	}
	w.checking = true
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.checking = false
		w.mu.Unlock()
	}()

	start := time.Now()
	since := start.Add(-releaseWindow).Format("2006-01-02")
	var found []NewRelease
	var failed []string
	artists := a.libraryArtists()
	for _, name := range artists {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ref, err := a.deezerArtist(ctx, name)
		if errors.Is(err, deezer.ErrNoArtist) {
			continue
		}
		var albums []deezer.Album
		if err == nil {
			albums, err = a.deezer.ArtistAlbums(ctx, ref.ID)
		}
		if err != nil {
			failed = append(failed, name)
			continue
		}
		h := a.holdings(name)
		for _, al := range uniqueAlbums(albums) {
			if al.ReleaseDate < since || !slices.Contains(newReleaseTypes, al.RecordType) {
				continue
			}
			if r := h.release(al); r.Status != "library" {
				found = append(found, NewRelease{Release: r, Artist: name})
			}
		}
	}
	slices.SortStableFunc(found, func(x, y NewRelease) int { return cmp.Compare(y.ReleaseDate, x.ReleaseDate) })

	w.mu.Lock()
	defer w.mu.Unlock()
	a.loadReleases()
	w.state.CheckedAt, w.state.Releases, w.state.Err = time.Now().UTC(), found, ""
	if len(failed) > 0 {
		w.state.Err = "could not look up " + plural(len(failed), "artist") + ": " + strings.Join(failed, ", ")
	}
	a.saveReleases()
	log.Printf("new releases: %d found for %d artists in %s", len(found), len(artists), time.Since(start).Round(time.Second))
	return nil
}

// libraryArtists are the artist folders of the library, once each.
func (a *App) libraryArtists() []string {
	var out []string
	seen := map[string]bool{}
	for _, al := range a.catalog.State().Albums {
		parts := strings.Split(al.Path, "/")
		if len(parts) != 3 {
			continue
		}
		if key := collection.Key(parts[1]); key != "" && !seen[key] {
			seen[key] = true
			out = append(out, parts[1])
		}
	}
	return out
}

// loadReleases reads the kept state once; w.mu is held.
func (a *App) loadReleases() {
	w := &a.releases
	if w.loaded {
		return
	}
	w.loaded = true
	if a.deezerDir == "" {
		return
	}
	p := filepath.Join(a.deezerDir, "new-releases.json")
	data, err := os.ReadFile(p)
	if err == nil {
		err = json.Unmarshal(data, &w.state)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("new releases: ignoring %s: %v", p, err)
	}
}

// saveReleases writes the state; w.mu is held.
func (a *App) saveReleases() {
	if a.deezerDir == "" {
		return
	}
	if err := writeJSON(filepath.Join(a.deezerDir, "new-releases.json"), a.releases.state); err != nil {
		log.Printf("new releases: %v", err)
	}
}
