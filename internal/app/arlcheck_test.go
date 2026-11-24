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

	// Expired: downloads are refused with a reason.
	f.err = deezer.ErrInvalidARL
	a.checkARLOnce(ctx)
	if h := a.ARLHealth(); h.Verdict != ARLRejected || !h.NeedsAttention() || h.LastError != "" {
		t.Fatalf("rejected ARL: %+v", h)
	}
	if _, err := a.Download(context.Background(), "2", DownloadOptions{}); KindOf(err) != Conflict || !strings.Contains(err.Error(), "renewing") {
		t.Fatalf("rejected ARL must block downloads: %v", err)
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

func TestARLFailureTriggersCheck(t *testing.T) {
	if !isARLFailure("Error: failed to authenticate: invalid or expired ARL cookie") {
		t.Fatal("godeez's rejection message not recognised")
	}
	a, _ := arlApp(t, "env-arl")
	a.requestARLCheck()
	a.requestARLCheck() // must not block when one is pending
	select {
	case <-a.arlTrigger:
	default:
		t.Fatal("no check requested")
	}
}
