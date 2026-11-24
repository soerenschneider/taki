package app

import (
	"fmt"
	"os"
)

// Health states, worst last.
const (
	HealthOK       = "ok"
	HealthDegraded = "degraded" // something does not work, but taki serves
	HealthFail     = "fail"     // taki cannot work
)

// Check is the result of one health check.
type Check struct {
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Health is the result of the readiness checks: the worst of the checks'
// states, and each check by name.
type Health struct {
	Status string           `json:"status"`
	Checks map[string]Check `json:"checks"`
}

// Health checks what taki needs, quickly and without asking Deezer:
// the download folder, without which nothing works, and, as warnings, the
// library folder, its index and the ARL, without which some features do
// not.
func (a *App) Health() Health {
	h := Health{Status: HealthOK, Checks: map[string]Check{}}
	add := func(name, status, format string, args ...any) {
		h.Checks[name] = Check{Status: status, Detail: fmt.Sprintf(format, args...)}
		if healthRank(status) > healthRank(h.Status) {
			h.Status = status
		}
	}

	if err := isDir(a.library.Path("")); err != nil {
		add("downloadDir", HealthFail, "%v", err)
	} else {
		add("downloadDir", HealthOK, "")
	}

	if a.catalog != nil {
		if err := isDir(a.catalog.Root()); err != nil {
			add("libraryDir", HealthDegraded, "%v", err)
		} else {
			add("libraryDir", HealthOK, "")
		}
		switch s := a.catalog.State(); {
		case s.Err != "":
			add("libraryIndex", HealthDegraded, "the last scan failed: %s", s.Err)
		case s.ScannedAt.IsZero():
			add("libraryIndex", HealthDegraded, "not indexed yet")
		default:
			add("libraryIndex", HealthOK, "")
		}
	}

	switch {
	case a.creds == nil || a.creds.ARL() == "":
		add("arl", HealthDegraded, "no Deezer ARL configured; downloads are disabled")
	default:
		switch v := a.ARLHealth().Verdict; v {
		case ARLRejected, ARLNoPremium:
			add("arl", HealthDegraded, "Deezer's verdict on the ARL: %s; downloads are paused", v)
		default:
			add("arl", HealthOK, "")
		}
	}
	return h
}

func healthRank(status string) int {
	switch status {
	case HealthFail:
		return 2
	case HealthDegraded:
		return 1
	}
	return 0
}

// isDir reports why p is not a folder that can be read.
func isDir(p string) error {
	info, err := os.Stat(p)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", p)
	}
	return nil
}
