package app

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/soerenschneider/taki/internal/audit"
)

func TestAddedAlbums(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	rec := func(minutes int, action, from, to, err string) audit.Record {
		data, _ := json.Marshal(map[string]string{"from": from, "to": to})
		return audit.Record{Event: audit.Event{Time: t0.Add(time.Duration(minutes) * time.Minute), Action: action, Error: err}, Data: data}
	}
	// Oldest first here; the log reads newest first.
	records := []audit.Record{
		rec(0, "album.moved", "dl/A", "Metal/Gojira/2016 - Magma", ""),
		rec(1, "album.moved", "dl/B", "Rock/Beck/1994 - Mellow Gold", ""),
		rec(2, "album.moved", "dl/C", "Pop/X/2000 - Failed", "disk full"),
		rec(3, "library.moved", "Rock/Beck/1994 - Mellow Gold", "Alternative/Beck/1994 - Mellow Gold", ""),
		rec(4, "library.moved", "Jazz/Old/1960 - Hand", "Jazz/Old/1961 - Hand", ""), // not added by taki
	}
	for i, j := 0, len(records)-1; i < j; i, j = i+1, j-1 {
		records[i], records[j] = records[j], records[i]
	}
	got := addedAlbums(records)
	want := map[string]time.Time{
		"Metal/Gojira/2016 - Magma":           t0,
		"Alternative/Beck/1994 - Mellow Gold": t0.Add(time.Minute),
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for p, at := range want {
		if !got[p].Equal(at) {
			t.Errorf("%s: got %v, want %v", p, got[p], at)
		}
	}
}
