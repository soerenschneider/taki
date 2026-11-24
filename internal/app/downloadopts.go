package app

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"github.com/soerenschneider/taki/internal/audit"
)

// downloadDefaults are the options of downloads started with one click,
// kept across restarts.
type downloadDefaults struct {
	loaded bool
	opts   DownloadOptions
}

// DownloadDefaults are the options of downloads started with one click:
// from search results, artist pages and new releases. The download box
// starts with them too.
func (a *App) DownloadDefaults() DownloadOptions {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.loadDownloadDefaults()
	return a.dlDefaults.opts
}

// SetDownloadDefaults saves the options of one-click downloads.
func (a *App) SetDownloadDefaults(ctx context.Context, opts DownloadOptions) error {
	a.mu.Lock()
	a.loadDownloadDefaults()
	old := a.dlDefaults.opts
	a.mu.Unlock()
	if opts == old {
		return nil
	}
	var err error
	if a.deezerDir != "" {
		err = writeJSON(filepath.Join(a.deezerDir, "download-options.json"), opts)
	}
	a.record(ctx, audit.Event{Action: "download-options.changed", Data: map[string]DownloadOptions{"from": old, "to": opts}}, err)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.dlDefaults.opts = opts
	a.mu.Unlock()
	return nil
}

// loadDownloadDefaults reads the saved options once; a.mu is held.
func (a *App) loadDownloadDefaults() {
	if a.dlDefaults.loaded {
		return
	}
	a.dlDefaults.loaded = true
	if a.deezerDir == "" {
		return
	}
	p := filepath.Join(a.deezerDir, "download-options.json")
	data, err := os.ReadFile(p)
	if err == nil {
		err = json.Unmarshal(data, &a.dlDefaults.opts)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("download options: ignoring %s: %v", p, err)
	}
}
