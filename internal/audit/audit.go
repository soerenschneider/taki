// Package audit appends a record of everything taki changes to a JSON Lines
// file: one event per line, never rewritten, so it can be read with grep or
// jq while taki runs.
package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Actor is who caused an event.
type Actor struct {
	// Via is how the change came in: "ui", "api", or "system" for taki's own
	// background work.
	Via string `json:"via"`
	// Remote is the client's address; empty for background work.
	Remote string `json:"remote,omitempty"`
	// User is who was logged in, when a login is required.
	User string `json:"user,omitempty"`
}

var system = Actor{Via: "system"}

type actorKey struct{}

// WithActor returns a context whose events are attributed to actor.
func WithActor(ctx context.Context, actor Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, actor)
}

// ActorOf returns the actor of ctx, or the system when there is none.
func ActorOf(ctx context.Context) Actor {
	if a, ok := ctx.Value(actorKey{}).(Actor); ok {
		return a
	}
	return system
}

// Event is one line of the log.
type Event struct {
	Time   time.Time `json:"time"`
	Action string    `json:"action"` // e.g. "tags.set", "album.moved"
	Actor
	AlbumID string `json:"albumId,omitempty"`
	// Album is the album's folder, for reading the log without looking up
	// IDs.
	Album string `json:"album,omitempty"`
	JobID string `json:"jobId,omitempty"`
	// Error is set when the action failed after it started changing things,
	// so the files may be partly changed.
	Error string `json:"error,omitempty"`
	Data  any    `json:"data,omitempty"`
}

// Log appends events to a file. A nil *Log discards them.
type Log struct {
	mu   sync.Mutex
	f    *os.File
	path string
}

// Open opens path for appending, creating it and its folder if needed.
func Open(path string) (*Log, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("audit log: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("audit log: %w", err)
	}
	return &Log{f: f, path: path}, nil
}

// Write appends e, filling in the time and, unless set, the actor of ctx.
// Failing to write is logged rather than returned: the change it records
// has already happened.
func (l *Log) Write(ctx context.Context, e Event) {
	if l == nil {
		return
	}
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	if e.Via == "" {
		e.Actor = ActorOf(ctx)
	}
	line, err := json.Marshal(e)
	if err != nil {
		log.Printf("audit: %s: %v", e.Action, err)
		return
	}
	line = append(line, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	// One write per line: with O_APPEND, a line is never interleaved with
	// another and a crash leaves at most the last line incomplete.
	if _, err := l.f.Write(line); err != nil {
		log.Printf("audit: %s: %v", e.Action, err)
	}
}

func (l *Log) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}

// Record is an event read back from the log, with its data left encoded
// for the reader to decode by action.
type Record struct {
	Event
	Data json.RawMessage `json:"data,omitempty"`
}

// Query selects records. Zero fields match everything.
type Query struct {
	AlbumID string
	// Actions are action prefixes, e.g. "download." or "tags.set".
	Actions []string
	// At selects the record written at this time, which identifies it:
	// times have nanoseconds.
	At time.Time
	// Offset skips the newest matching records; Limit caps the result.
	Offset, Limit int
}

func (q Query) matches(r Record) bool {
	if q.AlbumID != "" && r.AlbumID != q.AlbumID {
		return false
	}
	if !q.At.IsZero() && !r.Time.Equal(q.At) {
		return false
	}
	return len(q.Actions) == 0 || slices.ContainsFunc(q.Actions, func(p string) bool { return strings.HasPrefix(r.Action, p) })
}

// Read returns the records matching q, newest first, and whether there are
// more. Lines that do not parse, such as one cut short by a crash, are
// skipped. The whole file is read: a single user's log stays small.
func (l *Log) Read(q Query) ([]Record, bool, error) {
	if l == nil {
		return nil, false, nil
	}
	data, err := os.ReadFile(l.path)
	if err != nil {
		return nil, false, fmt.Errorf("read audit log: %w", err)
	}
	var matched []Record
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) == nil && q.matches(r) {
			matched = append(matched, r)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, false, fmt.Errorf("read audit log: %w", err)
	}
	slices.Reverse(matched)
	if q.Offset >= len(matched) {
		return nil, false, nil
	}
	matched = matched[q.Offset:]
	if q.Limit > 0 && len(matched) > q.Limit {
		return matched[:q.Limit], true, nil
	}
	return matched, false, nil
}
