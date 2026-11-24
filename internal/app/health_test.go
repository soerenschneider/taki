package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/soerenschneider/taki/internal/credentials"
	"github.com/soerenschneider/taki/internal/library"
)

func TestHealth(t *testing.T) {
	a, _ := fixApp(t)
	scanLibrary(t, a)
	dl := t.TempDir()
	lib, err := library.Open(dl)
	if err != nil {
		t.Fatal(err)
	}
	a.library = lib
	if a.creds, err = credentials.Open(filepath.Join(t.TempDir(), "arl.json"), ""); err != nil {
		t.Fatal(err)
	}

	// No ARL: downloads are off, which degrades but does not fail.
	h := a.Health()
	if h.Status != HealthDegraded || h.Checks["arl"].Status != HealthDegraded || h.Checks["downloadDir"].Status != HealthOK ||
		h.Checks["libraryDir"].Status != HealthOK || h.Checks["libraryIndex"].Status != HealthOK {
		t.Fatalf("no ARL: %+v", h)
	}

	// The library unmounted: degraded.
	root := a.catalog.Root()
	if err := os.Rename(root, root+"-gone"); err != nil {
		t.Fatal(err)
	}
	if h := a.Health(); h.Status != HealthDegraded || h.Checks["libraryDir"].Status != HealthDegraded {
		t.Fatalf("library gone: %+v", h)
	}

	// The download folder gone: taki cannot work.
	if err := os.RemoveAll(dl); err != nil {
		t.Fatal(err)
	}
	if h := a.Health(); h.Status != HealthFail || h.Checks["downloadDir"].Status != HealthFail || h.Checks["downloadDir"].Detail == "" {
		t.Fatalf("download folder gone: %+v", h)
	}
}
