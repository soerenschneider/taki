package audit

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "audit.jsonl")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithActor(context.Background(), Actor{Via: "ui", Remote: "192.0.2.1"})
	l.Write(ctx, Event{Action: "tags.set", AlbumID: "302127", Data: map[string]string{"GENRE": "Metal"}})
	l.Write(context.Background(), Event{Action: "arl.verdict"})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening appends rather than truncates.
	l, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	l.Write(context.Background(), Event{Action: "rules.changed"})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() // read only
	var events []Event
	for s := bufio.NewScanner(f); s.Scan(); {
		var e Event
		if err := json.Unmarshal(s.Bytes(), &e); err != nil {
			t.Fatalf("line %q: %v", s.Text(), err)
		}
		events = append(events, e)
	}
	if len(events) != 3 {
		t.Fatalf("got %d events", len(events))
	}
	if e := events[0]; e.Via != "ui" || e.Remote != "192.0.2.1" || e.AlbumID != "302127" || e.Time.IsZero() {
		t.Errorf("got %+v", e)
	}
	if e := events[1]; e.Via != "system" || e.Remote != "" {
		t.Errorf("background work must be attributed to the system: %+v", e)
	}
	if events[2].Action != "rules.changed" {
		t.Errorf("got %+v", events[2])
	}
}

func TestNilLog(t *testing.T) {
	var l *Log
	l.Write(context.Background(), Event{Action: "tags.set"})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx := context.Background()
	l.Write(ctx, Event{Action: "download.queued", AlbumID: "1"})
	l.Write(ctx, Event{Action: "tags.set", AlbumID: "1", Data: map[string]int{"n": 1}})
	l.Write(ctx, Event{Action: "tags.set", AlbumID: "2"})
	l.Write(ctx, Event{Action: "rules.changed"})
	// A line cut short by a crash is skipped.
	if _, err := l.f.WriteString(`{"action":"tags.se` + "\n"); err != nil {
		t.Fatal(err)
	}

	got, more, err := l.Read(Query{Limit: 3})
	if err != nil || !more || len(got) != 3 || got[0].Action != "rules.changed" {
		t.Fatalf("newest first, limited: %+v %v %v", got, more, err)
	}
	got, more, _ = l.Read(Query{Offset: 3, Limit: 3})
	if more || len(got) != 1 || got[0].Action != "download.queued" {
		t.Fatalf("second page: %+v %v", got, more)
	}
	got, _, _ = l.Read(Query{AlbumID: "1", Actions: []string{"tags."}})
	if len(got) != 1 || string(got[0].Data) != `{"n":1}` {
		t.Fatalf("filtered: %+v", got)
	}
}
