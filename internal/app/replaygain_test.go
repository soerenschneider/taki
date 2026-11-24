package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/soerenschneider/taki/internal/audit"
	"github.com/soerenschneider/taki/internal/catalog"
	"github.com/soerenschneider/taki/internal/collection"
	"github.com/soerenschneider/taki/internal/flac"
	"github.com/soerenschneider/taki/internal/flactest"
	"github.com/soerenschneider/taki/internal/library"
	"github.com/soerenschneider/taki/internal/metaflac"
)

// moveApp returns an App with a downloaded album of two real FLAC tracks,
// tagged and with a cover, ready to be moved; rates are the tracks' sample
// rates.
func moveApp(t *testing.T, rates ...int) (*App, string) {
	t.Helper()
	metaflacBin, err := exec.LookPath("metaflac")
	if err != nil {
		t.Skip("metaflac not installed")
	}
	flacBin, err := exec.LookPath("flac")
	if err != nil {
		t.Skip("flac not installed")
	}
	ctx := context.Background()
	dl, root := t.TempDir(), t.TempDir()
	lib, err := library.Open(dl)
	if err != nil {
		t.Fatal(err)
	}
	coll, err := collection.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{library: lib, collection: coll, tagger: metaflac.Tagger{Bin: metaflacBin}, tester: flac.Tester{Bin: flacBin},
		jobs: map[string]*Job{}, moving: map[string]bool{}, replayGain: true}

	dir := filepath.Join(dl, "Bonobo - Black Sands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cover := filepath.Join(t.TempDir(), "cover.png")
	if err := os.WriteFile(cover, squarePNG(t, 120), 0o644); err != nil {
		t.Fatal(err)
	}
	var files []string
	for i, rate := range rates {
		f := filepath.Join(dir, strings.Repeat("x", i+1)+".flac")
		flactest.Write(t, f, rate, 0.2+0.3*float64(i))
		files = append(files, f)
		tags := map[string]string{"TRACKNUMBER": string(rune('1' + i)), "TITLE": "Song " + string(rune('A'+i)),
			"ALBUMARTIST": "Bonobo", "ALBUM": "Black Sands", "GENRE": "Electronic", "DATE": "2010"}
		if err := a.tagger.SetTags(ctx, []string{f}, tags); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.tagger.SetCover(ctx, files, cover, "image/png"); err != nil {
		t.Fatal(err)
	}
	if err := lib.Record("302127", "Bonobo - Black Sands"); err != nil {
		t.Fatal(err)
	}
	return a, root
}

// movedTags returns the tags of the moved album's tracks.
func movedTags(t *testing.T, a *App, root, dest string) []map[string][]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, dest, "*.flac"))
	if err != nil || len(files) == 0 {
		t.Fatalf("moved files: %v %v", files, err)
	}
	var out []map[string][]string
	for _, f := range files {
		tags, err := a.tagger.Tags(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, tags)
	}
	return out
}

func TestMoveAddsReplayGain(t *testing.T) {
	ctx := context.Background()

	a, root := moveApp(t, 44100, 44100)
	a.jobs["j"] = &Job{ID: "j", AlbumID: "302127", Status: Succeeded}
	dest, err := a.MoveToLibrary(ctx, "302127")
	if err != nil {
		t.Fatal(err)
	}
	// The album's job keeps where it went.
	if got := a.jobs["j"].MovedTo; got != dest {
		t.Errorf("job moved to %q, want %q", got, dest)
	}
	for _, tags := range movedTags(t, a, root, dest) {
		if len(tags["REPLAYGAIN_TRACK_GAIN"]) != 1 || len(tags["REPLAYGAIN_ALBUM_GAIN"]) != 1 {
			t.Fatalf("no ReplayGain after the move: %v", tags)
		}
	}

	// Off: the tracks stay as they are.
	a, root = moveApp(t, 44100, 44100)
	a.replayGain = false
	if dest, err = a.MoveToLibrary(ctx, "302127"); err != nil {
		t.Fatal(err)
	}
	for _, tags := range movedTags(t, a, root, dest) {
		if len(tags["REPLAYGAIN_TRACK_GAIN"]) != 0 {
			t.Fatalf("ReplayGain although off: %v", tags)
		}
	}

	// Tracks of different sample rates have no album gain; the album is
	// moved all the same.
	a, root = moveApp(t, 44100, 48000)
	if dest, err = a.MoveToLibrary(ctx, "302127"); err != nil {
		t.Fatalf("a failed ReplayGain stopped the move: %v", err)
	}
	if len(movedTags(t, a, root, dest)) != 2 {
		t.Fatal("tracks missing after the move")
	}
}

func TestAddReplayGainKeepsPresent(t *testing.T) {
	a, _ := moveApp(t, 44100, 44100)
	files, _, err := a.library.Contents("Bonobo - Black Sands")
	if err != nil {
		t.Fatal(err)
	}
	present := []Track{
		{Tags: map[string][]string{"REPLAYGAIN_TRACK_GAIN": {"-1 dB"}, "REPLAYGAIN_ALBUM_GAIN": {"-2 dB"}}},
		{Tags: map[string][]string{"REPLAYGAIN_TRACK_GAIN": {"-3 dB"}, "REPLAYGAIN_ALBUM_GAIN": {"-2 dB"}}},
	}
	if got := a.addReplayGain(context.Background(), "302127", files, present); got != "present" {
		t.Fatalf("with ReplayGain present: %q", got)
	}
	if got := a.addReplayGain(context.Background(), "302127", files, present[:1]); got != "present" {
		t.Fatalf("%q", got)
	}
	missing := append(present[:1:1], Track{Tags: map[string][]string{"REPLAYGAIN_TRACK_GAIN": {"-3 dB"}}})
	if got := a.addReplayGain(context.Background(), "302127", files, missing); got != "added" {
		t.Fatalf("with an album gain missing: %q", got)
	}
}

// libraryWithRealTracks returns an App whose library holds the album
// fixAlbum with two real FLAC tracks, tagged, with a cover file.
func libraryWithRealTracks(t *testing.T) (*App, string) {
	t.Helper()
	a, root := moveApp(t, 44100, 44100)
	dest, err := a.MoveToLibrary(context.Background(), "302127")
	if err != nil {
		t.Fatal(err)
	}
	// Without ReplayGain, as albums moved in before taki added it.
	files, err := filepath.Glob(filepath.Join(root, dest, "*.flac"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := a.tagger.SetTags(context.Background(), []string{f}, map[string]string{
			"REPLAYGAIN_TRACK_GAIN": "", "REPLAYGAIN_TRACK_PEAK": "", "REPLAYGAIN_ALBUM_GAIN": "", "REPLAYGAIN_ALBUM_PEAK": "", "REPLAYGAIN_REFERENCE_LOUDNESS": "",
		}); err != nil {
			t.Fatal(err)
		}
	}
	a.catalog = catalog.Open(root, filepath.Join(t.TempDir(), "index.json.gz"))
	withAudit(t, a)
	scanLibrary(t, a)
	return a, filepath.ToSlash(dest)
}

func TestReplayGainCheckAndFix(t *testing.T) {
	ctx := context.Background()
	a, album := libraryWithRealTracks(t)
	issue := func() *LibraryIssue {
		t.Helper()
		la, err := a.LibraryAlbum(album)
		if err != nil {
			t.Fatal(err)
		}
		for i, is := range la.Issues {
			if is.Kind == "replaygain" {
				return &la.Issues[i]
			}
		}
		return nil
	}
	if is := issue(); is == nil || is.Fix != FixReplayGain || is.Message != "No ReplayGain tags" {
		t.Fatalf("issue: %+v", is)
	}
	// Off: not reported.
	a.replayGain = false
	if is := issue(); is != nil {
		t.Fatalf("reported although off: %+v", is)
	}
	a.replayGain = true

	res, err := a.FixLibraryAlbum(ctx, album, FixReplayGain)
	if err != nil {
		t.Fatal(err)
	}
	if res.Message != "Added ReplayGain to 2 tracks." {
		t.Errorf("message %q", res.Message)
	}
	scanLibrary(t, a)
	if is := issue(); is != nil {
		t.Fatalf("still reported after the fix: %+v", is)
	}
	if records, _, _ := a.audit.Read(audit.Query{Actions: []string{"library.replaygain"}}); len(records) != 1 {
		t.Fatalf("%d audit records", len(records))
	}
}

func TestStartFixAll(t *testing.T) {
	a, album := libraryWithRealTracks(t)
	ctx := audit.WithActor(context.Background(), audit.Actor{Via: "ui", Remote: "10.0.0.2"})
	run, err := a.StartFixAll(ctx, "replaygain")
	if err != nil {
		t.Fatal(err)
	}
	if !run.Running || run.Total != 1 {
		t.Fatalf("started: %+v", run)
	}
	if _, err := a.StartFixAll(ctx, "replaygain"); KindOf(err) != Conflict {
		t.Fatalf("a second run started: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for run.Running && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		run, _ = a.FixAllStatus()
	}
	if run.Running || run.Done != 1 || len(run.Fixed) != 1 || run.Fixed[0] != album || run.FinishedAt.IsZero() {
		t.Fatalf("finished: %+v", run)
	}
	// Recorded as the change of whoever started it.
	records, _, _ := a.audit.Read(audit.Query{Actions: []string{"library.replaygain"}})
	if len(records) != 1 || records[0].Remote != "10.0.0.2" {
		t.Fatalf("records %+v", records)
	}
}
