package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/soerenschneider/taki/internal/audit"
)

// undoable are the actions Undo can revert: tag changes and renames, which
// the log records with their old values, and library folder moves. Cover
// changes are not: the old images are not kept.
var undoable = []string{
	"tags.set", "tracks.set", "rules.applied",
	"library.tags.set", "library.tracks.set", "library.renamed", "library.moved",
}

// Undoable reports whether Undo can revert a change of this action.
func Undoable(action string) bool { return slices.Contains(undoable, action) }

// Undo reverts the change the audit log recorded at the given time, which
// identifies it. It refuses unless every file is where the change left it,
// with the values it set: a later edit, rename or move is never
// overwritten. The undo is itself logged, with "undoes" naming the change.
func (a *App) Undo(ctx context.Context, at time.Time) (string, error) {
	records, _, err := a.audit.Read(audit.Query{At: at})
	if err != nil {
		return "", err
	}
	if len(records) == 0 {
		return "", errorf(NotFound, "no change at %s in the log", at.Format(time.RFC3339Nano))
	}
	r := records[0]
	switch {
	case !Undoable(r.Action):
		return "", errorf(Invalid, "%s cannot be undone", r.Action)
	case r.Error != "":
		return "", errorf(Conflict, "the change failed part-way, so it cannot be undone safely; fix the files by hand")
	}

	inLibrary := strings.HasPrefix(r.Action, "library.")
	root := ""
	if inLibrary {
		if a.catalog == nil {
			return "", errorf(Conflict, "no library configured; set libraryDir in the config")
		}
		if a.readOnly {
			return "", errReadOnly
		}
		a.fixing.Lock()
		defer a.fixing.Unlock()
		defer a.RescanLibrary()
		root = a.catalog.Root()
	} else {
		if r.AlbumID != "" && a.downloading(r.AlbumID) {
			return "", errorf(Conflict, "album is being downloaded or moved")
		}
		root = a.library.Path("")
	}

	if r.Action == "library.moved" {
		return a.undoMove(ctx, r)
	}
	var d struct {
		Changes []TagChange
		Renames []Rename
	}
	if err := json.Unmarshal(r.Data, &d); err != nil {
		return "", errorf(Invalid, "the log entry cannot be read: %v", err)
	}
	return a.undoTags(ctx, r, root, d.Changes, d.Renames)
}

// undoTags sets the tags a change set back to their old values and renames
// the files it renamed back.
func (a *App) undoTags(ctx context.Context, r audit.Record, root string, changes []TagChange, renames []Rename) (string, error) {
	if len(changes) == 0 && len(renames) == 0 {
		return "", errorf(Conflict, "the change changed nothing")
	}
	abs := func(file string) (string, error) {
		p := filepath.FromSlash(file)
		if !filepath.IsLocal(p) {
			return "", errorf(Invalid, "the log names a file outside the folder: %q", file)
		}
		return filepath.Join(root, p), nil
	}
	// Changes name the files before the change's own renames.
	renamedTo := map[string]string{}
	for _, rn := range renames {
		renamedTo[rn.From] = rn.To
	}
	current := func(file string) string {
		if to, ok := renamedTo[file]; ok {
			return to
		}
		return file
	}

	// Everything is checked before anything is written.
	for _, rn := range renames {
		to, err := abs(rn.To)
		if err != nil {
			return "", err
		}
		from, err := abs(rn.From)
		if err != nil {
			return "", err
		}
		if _, err := os.Lstat(to); err != nil {
			return "", errorf(Conflict, "%s is gone: it was renamed or moved since", filepath.Base(to))
		}
		if _, err := os.Lstat(from); err == nil && !strings.EqualFold(from, to) {
			return "", errorf(Conflict, "%s exists again, so the rename cannot be undone", filepath.Base(from))
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	tags := map[string]map[string][]string{} // by current file
	writes := map[string]map[string]string{} // by current file
	var undone []TagChange
	for _, c := range changes {
		file := current(c.File)
		path, err := abs(file)
		if err != nil {
			return "", err
		}
		if tags[file] == nil {
			t, err := a.tagger.Tags(ctx, path)
			if err != nil {
				return "", errorf(Conflict, "%s cannot be read; was it moved since? %v", filepath.Base(path), err)
			}
			tags[file] = t
		}
		if now := (Track{Tags: tags[file]}).Tag(c.Tag); now != c.To {
			return "", errorf(Conflict, "%s changed since: %s is “%s” now, not “%s”", filepath.Base(path), tagLabel(c.Tag), now, c.To)
		}
		if writes[file] == nil {
			writes[file] = map[string]string{}
		}
		writes[file][c.Tag] = c.From
		undone = append(undone, TagChange{File: file, Tag: c.Tag, From: c.To, To: c.From})
	}

	var err error
	for _, file := range slices.Sorted(maps.Keys(writes)) {
		path, _ := abs(file)
		if err = a.tagger.SetTags(ctx, []string{path}, writes[file]); err != nil {
			break
		}
	}
	back := make([]Rename, len(renames))
	for i, rn := range renames {
		back[i] = Rename{From: rn.To, To: rn.From}
	}
	if err == nil && len(back) > 0 {
		if err = renameIn(root, back); err != nil && KindOf(err) == Internal {
			err = fmt.Errorf("tags set back, but renaming the files back failed: %w", err)
		}
	}
	a.record(ctx, audit.Event{Action: r.Action, AlbumID: r.AlbumID, Album: r.Album, Data: map[string]any{
		"changes": undone, "renames": back, "undoes": r.Time.Format(time.RFC3339Nano),
	}}, err)
	if err != nil {
		log.Printf("undo %s of %s: %v", r.Action, r.Time.Format(time.RFC3339Nano), err)
		return "", err
	}
	var done []string
	if len(undone) > 0 {
		done = append(done, "set "+plural(len(undone), "tag")+" back")
	}
	if len(back) > 0 {
		done = append(done, "renamed "+plural(len(back), "file")+" back")
	}
	msg := strings.Join(done, " and ") + "."
	return strings.ToUpper(msg[:1]) + msg[1:], nil
}

// undoMove moves a library album folder back where it was.
func (a *App) undoMove(ctx context.Context, r audit.Record) (string, error) {
	var d struct{ From, To string }
	if err := json.Unmarshal(r.Data, &d); err != nil || d.From == "" || d.To == "" {
		return "", errorf(Invalid, "the log entry cannot be read")
	}
	for _, p := range []string{d.From, d.To} {
		if !filepath.IsLocal(filepath.FromSlash(p)) {
			return "", errorf(Invalid, "the log names a folder outside the library: %q", p)
		}
	}
	if _, err := os.Lstat(a.catalog.Path(d.To)); err != nil {
		return "", errorf(Conflict, "%s is gone: it was moved or renamed since", d.To)
	}
	err := a.moveLibraryFolder(d.To, d.From)
	a.record(ctx, audit.Event{Action: "library.moved", Album: d.From, Data: map[string]any{
		"from": d.To, "to": d.From, "undoes": r.Time.Format(time.RFC3339Nano),
	}}, err)
	if err != nil {
		return "", err
	}
	return "Moved the folder back to " + d.From + ".", nil
}
