package app

import (
	"maps"
	"os"
	"slices"
	"sync"
	"time"
)

// counts keeps what the latest library check counted, for metrics.
type counts struct {
	mu sync.Mutex
	// library is what the latest library check counted, kept so that
	// metrics do not check the whole library on every scrape.
	library *LibraryMetrics
}

// keepLibrary keeps what a library check counted.
func (c *counts) keepLibrary(r LibraryReport) {
	lm := &LibraryMetrics{Albums: len(r.Albums), Issues: r.IssueCounts()}
	for _, al := range r.Albums {
		lm.Tracks += len(al.Tracks)
		if len(al.Issues) > 0 {
			lm.WithIssues++
		}
	}
	c.mu.Lock()
	c.library = lm
	c.mu.Unlock()
}

// Metrics is a snapshot of taki's state for monitoring.
// Events, such as downloads and failed changes, are counted as they
// happen by the Monitor.
type Metrics struct {
	// Jobs counts the unfinished jobs by status.
	Jobs map[JobStatus]int
	// Pending is the number of downloaded albums not yet moved into the
	// library, and OldestPending how long the longest-waiting one waits.
	Pending       int
	OldestPending time.Duration
	ARL           ARLVerdict
	// Library is nil without a library.
	Library *LibraryMetrics
	// NewReleases is nil while new release checks are off.
	NewReleases *ReleaseMetrics
}

// LibraryMetrics describe the library and its check.
type LibraryMetrics struct {
	Albums, Tracks, WithIssues int
	// Issues counts by kind as the library page does: albums with an
	// issue of the kind, or for issues across albums, the issues.
	Issues map[string]int
	// ScannedAt and ScanFailing are read from the index at once; the
	// counts above are those of the latest check.
	ScannedAt   time.Time
	ScanFailing bool
}

// ReleaseMetrics describe the last check for new releases.
type ReleaseMetrics struct {
	Found     int
	CheckedAt time.Time
	Failing   bool
}

// Metrics takes a snapshot for monitoring. The library's counts are those
// of the latest library check: the library pages run one whenever they
// are shown, and with a Monitor, one runs after every index. Only when
// there has been none yet, the library is checked once here.
func (a *App) Metrics() Metrics {
	var m Metrics

	// Downloaded albums wait since their download, or, when its job is no
	// longer kept, since their folder last changed.
	downloaded := map[string]time.Time{}
	m.Jobs = map[JobStatus]int{Waiting: 0, Queued: 0, Running: 0}
	a.mu.Lock()
	for _, j := range a.jobs {
		if !j.Done() {
			m.Jobs[j.Status]++
		}
		if j.Status == Succeeded && j.FinishedAt != nil && j.FinishedAt.After(downloaded[j.AlbumID]) {
			downloaded[j.AlbumID] = *j.FinishedAt
		}
	}
	a.mu.Unlock()
	if m.ARL = a.ARLHealth().Verdict; m.ARL == "" {
		m.ARL = ARLUnchecked
	}

	now := time.Now()
	var pending []Album
	if a.library != nil {
		pending = a.library.Albums()
	}
	for _, al := range pending {
		m.Pending++
		since, ok := downloaded[al.ID]
		if !ok {
			info, err := os.Stat(a.library.Path(al.Dir))
			if err != nil {
				continue
			}
			since = info.ModTime()
		}
		m.OldestPending = max(m.OldestPending, now.Sub(since))
	}

	if a.catalog != nil {
		a.counts.mu.Lock()
		kept := a.counts.library
		a.counts.mu.Unlock()
		if kept == nil {
			if _, err := a.LibraryReport(); err == nil {
				a.counts.mu.Lock()
				kept = a.counts.library
				a.counts.mu.Unlock()
			}
		}
		if kept != nil {
			lm := *kept
			lm.Issues = maps.Clone(kept.Issues)
			s := a.catalog.State()
			lm.ScannedAt, lm.ScanFailing = s.ScannedAt, s.Err != ""
			m.Library = &lm
		}
	}
	if a.releasesEnabled() {
		nr := a.NewReleases()
		m.NewReleases = &ReleaseMetrics{Found: len(nr.Releases), CheckedAt: nr.CheckedAt, Failing: nr.Err != ""}
	}
	return m
}

// IssueCounts counts the issues by kind as the library page shows them:
// albums with an issue of the kind, and for issues across albums or about
// folders, the issues. Every kind is present, with 0 when there is none.
func (r LibraryReport) IssueCounts() map[string]int {
	count := map[string]int{}
	for _, k := range IssueKinds {
		count[k.Key] = 0
	}
	for _, al := range r.Albums {
		var kinds []string
		for _, is := range al.Issues {
			if !slices.Contains(kinds, is.Kind) {
				kinds = append(kinds, is.Kind)
				count[is.Kind]++
			}
		}
	}
	for _, is := range r.Issues {
		count[is.Kind]++
	}
	return count
}
