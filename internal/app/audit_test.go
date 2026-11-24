package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/soerenschneider/taki/internal/audit"
)

func TestTagChanges(t *testing.T) {
	tracks := []Track{
		{File: "A/01 - One.flac", Tags: map[string][]string{"GENRE": {"Rock"}, "ARTIST": {"X"}}},
		{File: "A/02 - Two.flac", Tags: map[string][]string{"GENRE": {"Metal"}, "ARTIST": {"X"}}},
	}
	set := map[string]string{"GENRE": "Metal", "ARTIST": "X", "MOOD": ""}
	got := tagChanges(tracks, map[string]map[string]string{"A/01 - One.flac": set, "A/02 - Two.flac": set})
	// Values that stay the same, including an absent tag set to empty, are
	// not changes.
	want := []TagChange{{File: "A/01 - One.flac", Tag: "GENRE", From: "Rock", To: "Metal"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestSetRulesIsAudited(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.jsonl")
	l, err := audit.Open(logPath)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{rulesPath: filepath.Join(dir, "rules.json"), audit: l}
	ctx := audit.WithActor(context.Background(), audit.Actor{Via: "api", Remote: "192.0.2.1"})
	if err := a.SetRules(ctx, Rules{AutoApply: true}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var e struct {
		Action, Via, Remote string
		Data                map[string]Rules
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &e); err != nil {
		t.Fatal(err)
	}
	if e.Action != "rules.changed" || e.Via != "api" || e.Remote != "192.0.2.1" || e.Data["from"].AutoApply || !e.Data["to"].AutoApply {
		t.Fatalf("got %+v", e)
	}
}

func TestUnchangedRulesAreNotAudited(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.jsonl")
	l, err := audit.Open(logPath)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{rulesPath: filepath.Join(dir, "rules.json"), audit: l}
	r := Rules{Genres: []Alias{{"Prog Metal", "Progressive Metal"}}}
	for range 2 {
		if err := a.SetRules(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(logPath)
	if n := strings.Count(string(data), "\n"); n != 1 {
		t.Fatalf("got %d events, want 1", n)
	}
}
