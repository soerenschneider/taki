package app

import (
	"encoding/json"
	"log"
	"path/filepath"
	"slices"
	"time"

	"github.com/soerenschneider/taki/internal/audit"
)

// AddedAlbum is an album taki moved into the library.
type AddedAlbum struct {
	Path string // where it is now, relative to the library
	At   time.Time
}

// RecentlyAdded returns the albums taki moved into the library that are
// still there, newest first, at most n. Their paths follow later folder
// moves, so a fixed or undone move keeps an album listed. Albums put into
// the library by hand are not known: the index has no date for them, and
// their files' times change with every tag edit.
func (a *App) RecentlyAdded(n int) []AddedAlbum {
	if a.catalog == nil || n <= 0 {
		return nil
	}
	records, _, err := a.audit.Read(audit.Query{Actions: []string{"album.moved", "library.moved"}})
	if err != nil {
		log.Printf("recently added: %v", err)
		return nil
	}
	report, err := a.LibraryReport()
	if err != nil {
		return nil
	}
	added := addedAlbums(records)
	var out []AddedAlbum
	for _, al := range report.Albums {
		if at, ok := added[al.Path]; ok {
			out = append(out, AddedAlbum{Path: al.Path, At: at})
		}
	}
	slices.SortFunc(out, func(x, y AddedAlbum) int { return y.At.Compare(x.At) })
	return out[:min(len(out), n)]
}

// addedAlbums replays the moves of the log, newest first as it reads them,
// into when each album now in the library was moved in, by its path.
func addedAlbums(records []audit.Record) map[string]time.Time {
	added := map[string]time.Time{}
	for _, r := range slices.Backward(records) {
		var d struct{ From, To string }
		if r.Error != "" || json.Unmarshal(r.Data, &d) != nil || d.To == "" {
			continue
		}
		to := filepath.ToSlash(d.To)
		switch r.Action {
		case "album.moved":
			added[to] = r.Time
		case "library.moved":
			from := filepath.ToSlash(d.From)
			if at, ok := added[from]; ok {
				delete(added, from)
				added[to] = at
			}
		}
	}
	return added
}
