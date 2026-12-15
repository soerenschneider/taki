package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/soerenschneider/taki/internal/credentials"
	"github.com/soerenschneider/taki/internal/deezer"
)

type fakeDeezer struct {
	acct  deezer.Account
	err   error
	calls int
	// during runs inside a check, e.g. to replace the ARL meanwhile.
	during func()
}

func (f *fakeDeezer) check(context.Context, string) (deezer.Account, error) {
	f.calls++
	if f.during != nil {
		f.during()
	}
	return f.acct, f.err
}

func arlApp(t *testing.T, env string) (*App, *fakeDeezer) {
	t.Helper()
	creds, err := credentials.Open(filepath.Join(t.TempDir(), "arl.json"), env)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDeezer{acct: deezer.Account{ID: 1, Name: "me", Premium: true}}
	return &App{
		creds:      creds,
		checkARL:   f.check,
		jobs:       map[string]*Job{},
		moving:     map[string]bool{},
		queue:      make(chan string, 4),
		arlTrigger: make(chan struct{}, 1),
	}, f
}

func TestARLCheck(t *testing.T) {
	ctx := context.Background()
	a, f := arlApp(t, "env-arl")

	if h := a.ARLHealth(); h.Verdict != ARLUnchecked {
		t.Fatalf("before any check: %v", h.Verdict)
	}

	a.checkARLOnce(ctx)
	if h := a.ARLHealth(); h.Verdict != ARLValid || h.Account == nil || h.CheckedAt.IsZero() {
		t.Fatalf("valid ARL: %+v", h)
	}
	if _, err := a.Download(context.Background(), "1", DownloadOptions{}); err != nil {
		t.Fatalf("valid ARL must allow downloads: %v", err)
	}

	// Deezer unreachable: the verdict stands, the error is noted, and the
	// caller is told to retry soon.
	f.err = errors.New("dial tcp: no route to host")
	if reachable := a.checkARLOnce(ctx); reachable {
		t.Fatal("unreachable Deezer reported as reachable")
	}
	if h := a.ARLHealth(); h.Verdict != ARLValid || h.LastError == "" {
		t.Fatalf("network error must not change the verdict: %+v", h)
	}

	// Expired: downloads wait.
	f.err = deezer.ErrInvalidARL
	a.checkARLOnce(ctx)
	if h := a.ARLHealth(); h.Verdict != ARLRejected || !h.NeedsAttention() || h.LastError != "" {
		t.Fatalf("rejected ARL: %+v", h)
	}
	waiting, err := a.Download(context.Background(), "2", DownloadOptions{})
	if err != nil || waiting.Status != Waiting {
		t.Fatalf("rejected ARL must make downloads wait: %+v, %v", waiting, err)
	}

	// Subscription lapsed.
	f.err, f.acct.Premium = nil, false
	a.checkARLOnce(ctx)
	if h := a.ARLHealth(); h.Verdict != ARLNoPremium || !h.NeedsAttention() {
		t.Fatalf("no premium: %+v", h)
	}

	// Saving a new, checked ARL clears the block at once.
	f.acct.Premium = true
	if _, err := a.SetARL(ctx, strings.Repeat("ab", 96)); err != nil {
		t.Fatal(err)
	}
	if h := a.ARLHealth(); h.Verdict != ARLValid {
		t.Fatalf("after saving a new ARL: %+v", h)
	}
	if j, _ := a.Job(waiting.ID); j.Status != Queued {
		t.Fatalf("the waiting download was not queued with the new ARL: %v", j.Status)
	}
	if _, err := a.Download(context.Background(), "3", DownloadOptions{}); err != nil {
		t.Fatalf("new ARL must allow downloads: %v", err)
	}
}

func TestARLCheckDiscardsResultForReplacedARL(t *testing.T) {
	a, f := arlApp(t, "old-arl")
	f.err = deezer.ErrInvalidARL
	f.during = func() {
		// The user saves a new ARL while the old one is being checked.
		if err := a.creds.Save("new-arl", deezer.Account{ID: 2, Premium: true}); err != nil {
			t.Fatal(err)
		}
	}
	a.checkARLOnce(context.Background())
	if h := a.ARLHealth(); h.Verdict == ARLRejected {
		t.Fatal("the old ARL's rejection was applied to the new one")
	}
}

func TestCheckARLNowIsRateLimited(t *testing.T) {
	a, f := arlApp(t, "env-arl")
	a.CheckARLNow(context.Background())
	a.CheckARLNow(context.Background())
	if f.calls != 1 {
		t.Fatalf("two immediate manual checks asked Deezer %d times", f.calls)
	}
}

func TestARLFailure(t *testing.T) {
	for out, want := range map[string]ARLVerdict{
		"Error: failed to authenticate: invalid or expired ARL cookie": ARLRejected,
		"Error: premium account required for 'flac' quality":           ARLNoPremium,
		"Downloaded: 1\nSkipped: 0\nFailed: 1":                         "",
	} {
		if got, _ := arlFailure(out); got != want {
			t.Errorf("%q: got %q, want %q", out, got, want)
		}
	}
}

func TestRequestARLCheck(t *testing.T) {
	a, _ := arlApp(t, "env-arl")
	a.requestARLCheck()
	a.requestARLCheck() // must not block when one is pending
	select {
	case <-a.arlTrigger:
	default:
		t.Fatal("no check requested")
	}
}

func TestDownloadsWaitWithoutARL(t *testing.T) {
	ctx := context.Background()
	a, _ := arlApp(t, "")
	job, err := a.Download(ctx, "1", DownloadOptions{})
	if err != nil || job.Status != Waiting {
		t.Fatalf("without an ARL: %+v, %v", job, err)
	}
	if len(a.queue) != 0 {
		t.Fatal("a waiting job was queued")
	}
	// Waiting jobs do not keep the album busy.
	if a.downloading("1") {
		t.Fatal("a waiting job counts as downloading")
	}

	if _, err := a.SetARL(ctx, strings.Repeat("ab", 96)); err != nil {
		t.Fatal(err)
	}
	if j, _ := a.Job(job.ID); j.Status != Queued || len(a.queue) != 1 {
		t.Fatalf("after setting an ARL: %v, %d queued", j.Status, len(a.queue))
	}
}

func TestQueuedJobWaitsWhenARLFails(t *testing.T) {
	a, _ := arlApp(t, "env-arl")
	a.checkARLOnce(context.Background())
	job, err := a.Download(context.Background(), "1", DownloadOptions{})
	if err != nil || job.Status != Queued {
		t.Fatalf("%+v, %v", job, err)
	}

	// godeez finds the subscription gone, so the next job waits.
	if !a.arlFailed("env-arl", ARLNoPremium, "no premium") {
		t.Fatal("the failure did not make downloads wait")
	}
	if h := a.ARLHealth(); h.Verdict != ARLNoPremium {
		t.Fatalf("verdict after godeez's failure: %+v", h)
	}
	a.run(context.Background(), <-a.queue)
	if j, _ := a.Job(job.ID); j.Status != Waiting || j.StartedAt != nil {
		t.Fatalf("queued job under an unusable ARL: %+v", j)
	}

	// A failure of a replaced ARL says nothing about the new one.
	if a.arlFailed("old-arl", ARLRejected, "rejected") {
		t.Fatal("a replaced ARL's failure made downloads wait")
	}
}

func TestCancelJob(t *testing.T) {
	ctx := context.Background()
	a, _ := arlApp(t, "env-arl")
	a.checkARLOnce(ctx)
	queued, _ := a.Download(ctx, "1", DownloadOptions{})
	if err := a.CancelJob(ctx, queued.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Job(queued.ID); KindOf(err) != NotFound {
		t.Fatalf("cancelled job still there: %v", err)
	}
	a.run(ctx, <-a.queue) // must skip the cancelled job

	a.jobs["done"] = &Job{ID: "done", AlbumID: "2", Status: Succeeded}
	if err := a.CancelJob(ctx, "done"); KindOf(err) != Conflict {
		t.Fatalf("cancelling a finished job: %v", err)
	}
	if err := a.CancelJob(ctx, "nope"); KindOf(err) != NotFound {
		t.Fatalf("cancelling an unknown job: %v", err)
	}
}

func TestDismissJob(t *testing.T) {
	ctx := context.Background()
	a, _ := arlApp(t, "env-arl")
	a.jobs["failed"] = &Job{ID: "failed", AlbumID: "1", Status: Failed}
	a.jobs["done"] = &Job{ID: "done", AlbumID: "2", Status: Succeeded}
	a.jobs["queued"] = &Job{ID: "queued", AlbumID: "3", Status: Queued}

	if err := a.DismissJob(ctx, "failed"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Job("failed"); KindOf(err) != NotFound {
		t.Fatalf("dismissed job still there: %v", err)
	}
	for _, id := range []string{"done", "queued"} {
		if err := a.DismissJob(ctx, id); KindOf(err) != Conflict {
			t.Fatalf("dismissing job %s: %v", id, err)
		}
	}
	if err := a.DismissJob(ctx, "nope"); KindOf(err) != NotFound {
		t.Fatalf("dismissing an unknown job: %v", err)
	}
}
