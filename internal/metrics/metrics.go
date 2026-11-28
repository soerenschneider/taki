// Package metrics exposes taki as Prometheus metrics: events, such as
// downloads and failed changes, as counters incremented when they happen,
// and the state, such as the library's issues, read from the app at every
// scrape, so it cannot drift from what the pages show.
package metrics

import (
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/soerenschneider/taki/internal/app"
)

// Metrics counts the app's events, as its Monitor, and serves them with
// its state, Go's and the process's metrics.
type Metrics struct {
	reg                 *prometheus.Registry
	downloads, failures *prometheus.CounterVec
	state               *collector
}

// New sets up the metrics. Every series of the counters exists from the
// start, at 0, so that rates and alerts work before the first event. The
// app's state is added with Watch, as the app needs the Metrics as its
// Monitor when it is created.
func New(version string) *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		downloads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "taki_downloads_total",
			Help: "Downloads finished since the start, by result.",
		}, []string{"result"}),
		failures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "taki_failed_changes_total",
			Help: "Changes that failed since the start, such as a tag edit, cover change, fix or move, by audit action.",
		}, []string{"action"}),
		state: &collector{version: version},
	}
	for _, result := range []string{"succeeded", "failed"} {
		m.downloads.WithLabelValues(result)
	}
	for _, action := range app.Actions {
		m.failures.WithLabelValues(action)
	}
	m.reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.downloads, m.failures, m.state,
	)
	return m
}

// Watch adds src's state to the metrics.
func (m *Metrics) Watch(src source) { m.state.src.Store(&src) }

// Handler serves the metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// DownloadFinished counts a finished download.
func (m *Metrics) DownloadFinished(succeeded bool) {
	result := "failed"
	if succeeded {
		result = "succeeded"
	}
	m.downloads.WithLabelValues(result).Inc()
}

// ChangeFailed counts a failed change.
func (m *Metrics) ChangeFailed(action string) { m.failures.WithLabelValues(action).Inc() }

// arlStates are the verdicts on the ARL, each a series of arl_state.
var arlStates = []app.ARLVerdict{app.ARLUnchecked, app.ARLValid, app.ARLRejected, app.ARLNoPremium}

func desc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc("taki_"+name, help, labels, nil)
}

var (
	buildInfo      = desc("build_info", "Always 1; the version is a label.", "version")
	jobs           = desc("jobs", "Download jobs not finished yet, by status.", "status")
	pending        = desc("pending_albums", "Downloaded albums not moved into the library yet.")
	pendingOldest  = desc("pending_album_oldest_age_seconds", "How long the longest-waiting downloaded album waits for its move, since its download, or its folder's last change when the download is older than the kept jobs; 0 without one.")
	arlState       = desc("arl_state", "1 for the current verdict on the Deezer ARL, 0 for the others.", "state")
	libAlbums      = desc("library_albums", "Albums in the library.")
	libTracks      = desc("library_tracks", "Tracks in the library.")
	libWithIssues  = desc("library_albums_with_issues", "Library albums with at least one issue.")
	libIssues      = desc("library_issues", "Issues of the library by kind, as the library page counts them: albums with an issue of the kind, or for issues across albums or about folders, the issues.", "kind")
	libScanned     = desc("library_last_scan_timestamp_seconds", "When the library was last indexed, as a Unix time; 0 before the first index.")
	libScanFailing = desc("library_scan_failing", "1 when the last index of the library failed.")
	releases       = desc("new_releases", "New releases found by the last check and neither dismissed nor in the library.")
	releasesAt     = desc("new_releases_last_check_timestamp_seconds", "When the library's artists were last checked for new releases, as a Unix time; 0 before the first check.")
	releasesFail   = desc("new_releases_check_failing", "1 when the last check for new releases could not look up every artist.")
)

// source is what the state is taken from: the app, or a fake in tests.
type source interface{ Metrics() app.Metrics }

// collector reads the state at every scrape; until Watch, only the build.
type collector struct {
	src     atomic.Pointer[source]
	version string
}

func (c *collector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{buildInfo, jobs, pending, pendingOldest, arlState,
		libAlbums, libTracks, libWithIssues, libIssues, libScanned, libScanFailing, releases, releasesAt, releasesFail} {
		ch <- d
	}
}

func (c *collector) Collect(ch chan<- prometheus.Metric) {
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	gauge(buildInfo, 1, c.version)
	src := c.src.Load()
	if src == nil {
		return
	}
	m := (*src).Metrics()

	for _, status := range []app.JobStatus{app.Waiting, app.Queued, app.Running} {
		gauge(jobs, float64(m.Jobs[status]), string(status))
	}
	gauge(pending, float64(m.Pending))
	gauge(pendingOldest, m.OldestPending.Seconds())
	for _, state := range arlStates {
		gauge(arlState, flag(state == m.ARL), string(state))
	}
	if !slices.Contains(arlStates, m.ARL) {
		gauge(arlState, 1, string(m.ARL))
	}

	if l := m.Library; l != nil {
		gauge(libAlbums, float64(l.Albums))
		gauge(libTracks, float64(l.Tracks))
		gauge(libWithIssues, float64(l.WithIssues))
		for kind, n := range l.Issues {
			gauge(libIssues, float64(n), kind)
		}
		gauge(libScanned, unix(l.ScannedAt))
		gauge(libScanFailing, flag(l.ScanFailing))
	}
	if r := m.NewReleases; r != nil {
		gauge(releases, float64(r.Found))
		gauge(releasesAt, unix(r.CheckedAt))
		gauge(releasesFail, flag(r.Failing))
	}
}

func flag(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// unix is t as a Unix time, and 0 for the zero time.
func unix(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return float64(t.UnixNano()) / 1e9
}
