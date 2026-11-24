package ui

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/soerenschneider/taki/internal/app"
	"github.com/soerenschneider/taki/internal/audit"
)

func TestGroupChanges(t *testing.T) {
	got := groupChanges([]app.TagChange{
		{File: "A/01.flac", Tag: "GENRE", From: "Rock", To: "Metal"},
		{File: "A/01.flac", Tag: "TITLE", From: "x", To: "X"},
		{File: "A/02.flac", Tag: "GENRE", From: "Rock", To: "Metal"},
		{File: "A/03.flac", Tag: "GENRE", From: "", To: "Metal"},
	})
	want := []changeGroup{
		{Tag: "GENRE", From: "Rock", To: "Metal", Files: []string{"A/01.flac", "A/02.flac"}},
		{Tag: "TITLE", From: "x", To: "X", Files: []string{"A/01.flac"}},
		{Tag: "GENRE", From: "", To: "Metal", Files: []string{"A/03.flac"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestRulesDiff(t *testing.T) {
	from := app.Rules{Genres: []app.Alias{{From: "hip-hop", To: "Hip Hop"}}}
	to := app.Rules{Genres: []app.Alias{{From: "Prog Metal", To: "Progressive Metal"}}, AutoApply: true}
	want := []string{
		"Genre rule added: Prog Metal → Progressive Metal",
		"Genre rule removed: hip-hop → Hip Hop",
		"Applying rules after downloads turned on",
	}
	if got := rulesDiff(from, to); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

// Entries are built from the log as written, so the field names of the
// writers and of logEntryOf must agree.
func TestLogEntryOf(t *testing.T) {
	record := func(action string, data any) audit.Record {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return audit.Record{Event: audit.Event{Action: action}, Data: raw}
	}

	e := logEntryOf(record("download.finished", map[string]any{"dir": "A", "verifiedFiles": 12, "coverFile": "cover.jpg"}))
	if want := []string{"12 files passed flac --test", "Cover saved as cover.jpg"}; !reflect.DeepEqual(e.Lines, want) {
		t.Errorf("download: %q", e.Lines)
	}

	e = logEntryOf(record("cover.set", map[string]any{"from": []string{}, "to": "x", "mime": "image/jpeg", "width": 1000, "height": 1000, "size": 2048, "files": 3, "coverFile": "cover.jpg"}))
	if want := []string{"1000×1000 JPEG, 2 KB, on 3 tracks · saved as cover.jpg"}; e.Title != "Cover added" || !reflect.DeepEqual(e.Lines, want) {
		t.Errorf("cover: %q %q", e.Title, e.Lines)
	}
	e = logEntryOf(record("library.cover.set", map[string]any{"from": []string{"x"}, "to": "y", "mime": "image/png", "width": 1, "height": 1, "files": 1}))
	if e.Title != "Cover replaced" || e.Icon != "image" {
		t.Errorf("library cover: %+v", e)
	}

	e = logEntryOf(record("tracks.set", map[string]any{
		"changes": []app.TagChange{{File: "A/01.flac", Tag: "TITLE", From: "x", To: "X"}},
		"renames": []app.Rename{{From: "A/01.flac", To: "A/01 - X.flac"}},
	}))
	if len(e.Changes) != 1 || len(e.Renames) != 1 || e.Renames[0].To != "A/01 - X.flac" {
		t.Errorf("tracks: %+v", e)
	}

	e = logEntryOf(record("arl.set", map[string]any{"accountId": 42, "accountName": "me"}))
	if want := []string{"Account me (42)"}; !reflect.DeepEqual(e.Lines, want) {
		t.Errorf("arl: %q", e.Lines)
	}
}

func TestLogARLVerdicts(t *testing.T) {
	verdict := func(from, to string) logEntry {
		raw, _ := json.Marshal(map[string]string{"from": from, "to": to, "message": "m"})
		return logEntryOf(audit.Record{Event: audit.Event{Action: "arl.verdict", Remote: "127.0.0.1"}, Data: raw})
	}
	if e := verdict("unchecked", "valid"); !e.Routine || e.Alert || e.Title != "Deezer login checked" || e.Remote != "" {
		t.Errorf("startup check: %+v", e)
	}
	if e := verdict("rejected", "valid"); e.Routine || e.Title != "Deezer login works again" {
		t.Errorf("recovery: %+v", e)
	}
	if e := verdict("valid", "rejected"); !e.Alert || e.Routine {
		t.Errorf("rejected: %+v", e)
	}
}

func TestLogDays(t *testing.T) {
	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.Local)
	check := logEntry{Title: "Deezer login checked", Routine: true}
	at := func(e logEntry, h int) logEntry { e.Time = now.Add(time.Duration(-h) * time.Hour); return e }
	days := logDays([]logEntry{
		at(check, 1), at(check, 2), at(logEntry{Title: "Cover added"}, 3), at(check, 4),
		at(check, 30), at(logEntry{Title: "Tracks changed"}, 60),
	}, now)
	var got []string
	for _, d := range days {
		for _, e := range d.Entries {
			got = append(got, fmt.Sprintf("%s: %s ×%d", d.Label, e.Title, e.Count))
		}
	}
	want := []string{
		"Today: Deezer login checked ×2", "Today: Cover added ×1", "Today: Deezer login checked ×1",
		"Yesterday: Deezer login checked ×1", "Monday, 19 October 2026: Tracks changed ×1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	if remoteLabel("192.168.1.5") != "192.168.1.5" || remoteLabel("[::1]:8080") != "" {
		t.Error("remote labels")
	}
}
