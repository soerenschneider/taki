package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/soerenschneider/taki/internal/audit"
	"github.com/soerenschneider/taki/internal/deezer"
)

// ARLVerdict is what Deezer last said about the ARL in use.
type ARLVerdict string

const (
	ARLUnchecked ARLVerdict = "unchecked" // no check has completed yet
	ARLValid     ARLVerdict = "valid"
	ARLRejected  ARLVerdict = "rejected"   // invalid or expired
	ARLNoPremium ARLVerdict = "no-premium" // valid, but cannot download FLAC
)

const (
	// arlRetry is how soon a check is retried when Deezer could not be
	// reached; that says nothing about the ARL, so the verdict is kept.
	arlRetry = 15 * time.Minute
	// arlManualMinGap stops repeated "check now" requests from hammering
	// Deezer; a request within this gap returns the last result.
	arlManualMinGap = 10 * time.Second
	arlCheckTimeout = 30 * time.Second
)

// ARLHealth is the state of the background ARL check.
type ARLHealth struct {
	Verdict   ARLVerdict
	Message   string          // why, for a rejected ARL or one without premium
	CheckedAt time.Time       // when the verdict was reached; zero if never
	Account   *deezer.Account // the account Deezer reported, if valid or no-premium
	// LastError is set when the latest attempt could not reach Deezer.
	LastError     string
	LastAttemptAt time.Time
	NextCheckAt   time.Time // zero when no check is scheduled
}

// NeedsAttention reports whether the ARL has to be renewed by hand.
func (h ARLHealth) NeedsAttention() bool {
	return h.Verdict == ARLRejected || h.Verdict == ARLNoPremium
}

type arlState struct {
	ARLHealth
	fingerprint [32]byte // of the ARL the health is about
}

func fingerprint(arl string) [32]byte { return sha256.Sum256([]byte(arl)) }

// ARLHealth returns the state of the background check for the ARL in use.
func (a *App) ARLHealth() ARLHealth {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.arl.fingerprint != fingerprint(a.creds.ARL()) {
		return ARLHealth{Verdict: ARLUnchecked, NextCheckAt: a.arl.NextCheckAt}
	}
	return a.arl.ARLHealth
}

// CheckARLNow checks the ARL immediately and returns the result. Requests
// right after a check return that check's result instead.
func (a *App) CheckARLNow(ctx context.Context) ARLHealth {
	a.mu.Lock()
	recent := time.Since(a.arl.LastAttemptAt) < arlManualMinGap && a.arl.fingerprint == fingerprint(a.creds.ARL())
	a.mu.Unlock()
	if !recent {
		a.checkARLOnce(ctx)
	}
	return a.ARLHealth()
}

// requestARLCheck asks the background checker to check soon, without
// waiting for it.
func (a *App) requestARLCheck() {
	select {
	case a.arlTrigger <- struct{}{}:
	default: // a check is already pending
	}
}

// watchARL checks the ARL at startup, every interval after a definite
// answer, after arlRetry when Deezer could not be reached, and whenever
// requestARLCheck is called. An interval of 0 disables the periodic checks.
func (a *App) watchARL(ctx context.Context, interval time.Duration) {
	for {
		reachable := a.checkARLOnce(ctx)

		var wait <-chan time.Time
		next := interval
		if !reachable {
			next = arlRetry
		}
		if next > 0 {
			wait = time.After(next)
			a.mu.Lock()
			a.arl.NextCheckAt = time.Now().Add(next)
			a.mu.Unlock()
		}

		select {
		case <-ctx.Done():
			return
		case <-wait:
		case <-a.arlTrigger:
		}
	}
}

// checkARLOnce asks Deezer about the ARL in use, records the answer, and
// queues the waiting downloads if the ARL can download FLAC. It reports
// false only when Deezer could not be reached.
func (a *App) checkARLOnce(ctx context.Context) bool {
	reachable := a.recordARLCheck(ctx)
	a.startWaiting()
	return reachable
}

func (a *App) recordARLCheck(ctx context.Context) bool {
	arl := a.creds.ARL()
	fp := fingerprint(arl)
	if arl == "" {
		a.mu.Lock()
		a.arl = arlState{ARLHealth: ARLHealth{Verdict: ARLUnchecked}, fingerprint: fp}
		a.mu.Unlock()
		return true
	}

	ctx, cancel := context.WithTimeout(ctx, arlCheckTimeout)
	defer cancel()
	acct, err := a.checkARL(ctx, arl)
	now := time.Now()

	a.mu.Lock()
	defer a.mu.Unlock()
	if fingerprint(a.creds.ARL()) != fp {
		return true // the ARL was replaced while Deezer was being asked
	}
	if a.arl.fingerprint != fp {
		a.arl = arlState{ARLHealth: ARLHealth{Verdict: ARLUnchecked}, fingerprint: fp}
	}
	prev := a.arl.Verdict
	a.arl.LastAttemptAt = now

	switch {
	case errors.Is(err, deezer.ErrInvalidARL):
		a.arl.setVerdict(ARLRejected, err.Error(), nil, now)
	case err != nil:
		a.arl.LastError = err.Error()
		log.Printf("ARL check: Deezer unreachable, keeping %q: %v", a.arl.Verdict, err)
		return false
	case !acct.Premium:
		a.arl.setVerdict(ARLNoPremium, "the Deezer account "+quote(acct.Name)+" has no premium subscription, which FLAC downloads require", &acct, now)
	default:
		a.arl.setVerdict(ARLValid, "", &acct, now)
		if err := a.creds.UpdateAccount(arl, acct); err != nil {
			log.Printf("ARL check: update saved account: %v", err)
		}
	}
	if a.arl.Verdict != prev {
		log.Printf("ARL check: %s -> %s %s", prev, a.arl.Verdict, a.arl.Message)
		data := map[string]any{"from": prev, "to": a.arl.Verdict, "message": a.arl.Message}
		if acct := a.arl.Account; acct != nil {
			data["accountId"], data["accountName"] = acct.ID, acct.Name
		}
		a.audit.Write(ctx, audit.Event{Action: "arl.verdict", Data: data})
	}
	return true
}

func (s *arlState) setVerdict(v ARLVerdict, msg string, acct *deezer.Account, at time.Time) {
	s.Verdict, s.Message, s.Account, s.CheckedAt, s.LastError = v, msg, acct, at, ""
}

// recordARL stores the verdict of a check made outside the background
// checker, e.g. when an ARL is saved.
func (a *App) recordARL(arl string, acct deezer.Account) {
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.arl = arlState{fingerprint: fingerprint(arl)}
	a.arl.LastAttemptAt = now
	a.arl.setVerdict(ARLValid, "", &acct, now)
}

// downloadsWait reports whether downloads have to wait for an ARL that can
// download FLAC: none is configured, or the last check found the one in use
// unusable. a.mu must be held.
func (a *App) downloadsWait() bool {
	arl := a.creds.ARL()
	return arl == "" || a.arl.fingerprint == fingerprint(arl) && a.arl.NeedsAttention()
}

// arlFailure reports whether godeez failed because of the ARL, and the
// verdict that calls for: Deezer refused it, or its account cannot
// download FLAC.
func arlFailure(output string) (ARLVerdict, string) {
	switch {
	case strings.Contains(output, deezerARLRejection):
		return ARLRejected, "Deezer refused the ARL cookie during a download; it is invalid or expired"
	case strings.Contains(output, deezerNoPremium):
		return ARLNoPremium, "godeez found that the Deezer account has no premium subscription, which FLAC downloads require"
	}
	return "", ""
}

// How godeez reports a refused ARL and an account without premium.
const (
	deezerARLRejection = "invalid or expired ARL cookie"
	deezerNoPremium    = "premium account required"
)

// arlFailed records the verdict of a download that godeez refused to
// start because of the ARL, and reports whether downloads now wait. The
// verdict holds until the next check finds the ARL usable again; asking
// Deezer right away could find it usable at once and start the download,
// to fail, over and over.
func (a *App) arlFailed(arl string, verdict ARLVerdict, msg string) bool {
	fp := fingerprint(arl)
	now := time.Now()
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if fingerprint(a.creds.ARL()) != fp {
		return false // replaced meanwhile; the download can run with the new one
	}
	if a.arl.fingerprint != fp {
		a.arl = arlState{ARLHealth: ARLHealth{Verdict: ARLUnchecked}, fingerprint: fp}
	}
	prev, acct := a.arl.Verdict, a.arl.Account
	if verdict == ARLRejected {
		acct = nil
	}
	a.arl.LastAttemptAt = now
	a.arl.setVerdict(verdict, msg, acct, now)
	if prev != verdict {
		log.Printf("ARL: %s -> %s %s", prev, verdict, msg)
		a.audit.Write(ctx, audit.Event{Action: "arl.verdict", Data: map[string]any{"from": prev, "to": verdict, "message": msg}})
	}
	return true
}

func quote(s string) string { return "“" + s + "”" }
