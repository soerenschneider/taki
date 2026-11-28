package metrics

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/soerenschneider/taki/internal/app"
)

type fake app.Metrics

func (f fake) Metrics() app.Metrics { return app.Metrics(f) }

func TestCounters(t *testing.T) {
	m := New("v1")
	// Every series exists before the first event, at 0.
	if n := testutil.CollectAndCount(m.failures); n != len(app.Actions) {
		t.Fatalf("%d failure series, want %d", n, len(app.Actions))
	}
	if got := testutil.ToFloat64(m.downloads.WithLabelValues("failed")); got != 0 {
		t.Fatalf("failed downloads at the start: %v", got)
	}
	m.DownloadFinished(true)
	m.DownloadFinished(false)
	m.DownloadFinished(true)
	m.ChangeFailed("library.moved")
	if got := testutil.ToFloat64(m.downloads.WithLabelValues("succeeded")); got != 2 {
		t.Errorf("succeeded: %v", got)
	}
	if got := testutil.ToFloat64(m.failures.WithLabelValues("library.moved")); got != 1 {
		t.Errorf("library.moved: %v", got)
	}
	// Before Watch, the state is left out.
	if n := testutil.CollectAndCount(m.state); n != 1 {
		t.Errorf("%d state series before Watch, want only build_info", n)
	}
}

func TestState(t *testing.T) {
	scanned := time.Unix(1_700_000_000, 0)
	m := New("v1.2.3")
	m.Watch(fake{
		Jobs:          map[app.JobStatus]int{app.Queued: 3, app.Running: 1},
		Pending:       2,
		OldestPending: 90 * time.Minute,
		ARL:           app.ARLRejected,
		Library: &app.LibraryMetrics{Albums: 44, Tracks: 456, WithIssues: 14,
			Issues: map[string]int{"cover": 10, "empty": 491}, ScannedAt: scanned},
	})

	want := `
# HELP taki_arl_state 1 for the current verdict on the Deezer ARL, 0 for the others.
# TYPE taki_arl_state gauge
taki_arl_state{state="no-premium"} 0
taki_arl_state{state="rejected"} 1
taki_arl_state{state="unchecked"} 0
taki_arl_state{state="valid"} 0
# HELP taki_build_info Always 1; the version is a label.
# TYPE taki_build_info gauge
taki_build_info{version="v1.2.3"} 1
# HELP taki_jobs Download jobs not finished yet, by status.
# TYPE taki_jobs gauge
taki_jobs{status="queued"} 3
taki_jobs{status="running"} 1
taki_jobs{status="waiting"} 0
# HELP taki_library_albums Albums in the library.
# TYPE taki_library_albums gauge
taki_library_albums 44
# HELP taki_library_issues Issues of the library by kind, as the library page counts them: albums with an issue of the kind, or for issues across albums or about folders, the issues.
# TYPE taki_library_issues gauge
taki_library_issues{kind="cover"} 10
taki_library_issues{kind="empty"} 491
# HELP taki_library_last_scan_timestamp_seconds When the library was last indexed, as a Unix time; 0 before the first index.
# TYPE taki_library_last_scan_timestamp_seconds gauge
taki_library_last_scan_timestamp_seconds 1.7e+09
# HELP taki_pending_album_oldest_age_seconds How long the longest-waiting downloaded album waits for its move, since its download, or its folder's last change when the download is older than the kept jobs; 0 without one.
# TYPE taki_pending_album_oldest_age_seconds gauge
taki_pending_album_oldest_age_seconds 5400
# HELP taki_pending_albums Downloaded albums not moved into the library yet.
# TYPE taki_pending_albums gauge
taki_pending_albums 2
`
	names := []string{"taki_arl_state", "taki_build_info", "taki_jobs", "taki_library_albums", "taki_library_issues",
		"taki_library_last_scan_timestamp_seconds", "taki_pending_album_oldest_age_seconds", "taki_pending_albums"}
	if err := testutil.CollectAndCompare(m.state, strings.NewReader(want), names...); err != nil {
		t.Fatal(err)
	}
	// Without new release checks, their metrics are left out.
	if n := testutil.CollectAndCount(m.state, "taki_new_releases"); n != 0 {
		t.Fatalf("%d new release series without checks", n)
	}
	// Names, help and types follow Prometheus's conventions, counters too.
	problems, err := testutil.GatherAndLint(m.reg)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("lint: %s: %s", p.Metric, p.Text)
	}
}
