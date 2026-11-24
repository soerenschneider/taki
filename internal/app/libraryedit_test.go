package app

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/soerenschneider/taki/internal/metaflac"
)

// withMetaflac gives a the metaflac tagger, skipping the test without it.
func withMetaflac(t *testing.T, a *App) {
	t.Helper()
	bin, err := exec.LookPath("metaflac")
	if err != nil {
		t.Skip("metaflac not installed")
	}
	a.tagger = metaflac.Tagger{Bin: bin}
}

func TestEditLibraryAlbum(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)
	withMetaflac(t, a)

	tracks, err := a.LibraryTracks(ctx, fixAlbum)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 2 || tracks[0].File != fixAlbum+"/track1.flac" || tracks[0].Tag("TITLE") != "Prelude" {
		t.Fatalf("tracks: %+v", tracks)
	}

	if _, err := a.UpdateLibraryMetadata(ctx, fixAlbum, map[string]string{"publisher": "Ninja Tune"}); err != nil {
		t.Fatal(err)
	}
	title := "Prelude (Intro)"
	res, err := a.UpdateLibraryTracks(ctx, fixAlbum, map[string]TrackEdit{fixAlbum + "/track1.flac": {Title: &title}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Written, []string{fixAlbum + "/track1.flac"}) {
		t.Fatalf("written: %v", res.Written)
	}
	// Like downloads, the files are named by the scheme after a track edit.
	want := []string{"01 - Bonobo - Prelude (Intro).flac", "02 - Bonobo - Kiara.flac"}
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Fatalf("files: %v", got)
	}
	tracks, err = a.LibraryTracks(ctx, fixAlbum)
	if err != nil {
		t.Fatal(err)
	}
	if tracks[0].Tag("TITLE") != title || tracks[1].Tag("PUBLISHER") != "Ninja Tune" {
		t.Fatalf("tags after editing: %+v", tracks)
	}
}

// Editing a track leaves alone the names the library check accepts.
func TestEditLibraryAlbumKeepsAcceptedNames(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)
	withMetaflac(t, a)
	tags := map[string]string{"TRACKNUMBER": "1", "TITLE": "Prelude?", "ARTIST": "Bonobo", "ALBUMARTIST": "Bonobo",
		"ALBUM": "Black Sands", "GENRE": "Electronic", "DATE": "2010"}
	if err := os.Remove(filepath.Join(dir, "track1.flac")); err != nil {
		t.Fatal(err)
	}
	writeTaggedFLAC(t, filepath.Join(dir, "01 - Bonobo - Prelude_.flac"), tags, jpegData)
	if err := os.Rename(filepath.Join(dir, "track2.flac"), filepath.Join(dir, "02 - Bonobo - Kiara.flac")); err != nil {
		t.Fatal(err)
	}
	scanLibrary(t, a)
	if got := fixes(t, a); !slices.Equal(got, []LibraryFix{FixCoverFile}) {
		t.Fatalf("fixes offered: %v", got)
	}

	title := "Kiara (Edit)"
	res, err := a.UpdateLibraryTracks(ctx, fixAlbum, map[string]TrackEdit{fixAlbum + "/02 - Bonobo - Kiara.flac": {Title: &title}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Renamed) != 1 {
		t.Fatalf("renamed: %v", res.Renamed)
	}
	want := []string{"01 - Bonobo - Prelude_.flac", "02 - Bonobo - Kiara (Edit).flac"}
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Fatalf("files: %v", got)
	}

	// Album tags that rename the files, too.
	if _, err := a.UpdateLibraryMetadata(ctx, fixAlbum, map[string]string{"ARTIST": "Bonobo!"}); err != nil {
		t.Fatal(err)
	}
	want = []string{"01 - Bonobo! - Prelude_.flac", "02 - Bonobo! - Kiara (Edit).flac"}
	if got := names(t, dir); slices.Equal(got, want) {
		t.Fatalf("renamed to %v", got)
	}
}

func TestEditLibraryAlbumNeedsIssues(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)
	withMetaflac(t, a)
	for _, fix := range []LibraryFix{FixNames, FixCoverFile} {
		if _, err := a.FixLibraryAlbum(ctx, fixAlbum, fix); err != nil {
			t.Fatal(err)
		}
		scanLibrary(t, a)
	}
	if la, _ := a.LibraryAlbum(fixAlbum); len(la.Issues) != 0 {
		t.Fatalf("issues left after the fixes:\n%s", kinds(la.Issues))
	}
	before := names(t, dir)

	if _, err := a.UpdateLibraryMetadata(ctx, fixAlbum, map[string]string{"GENRE": "Downtempo"}); KindOf(err) != Conflict {
		t.Fatalf("edited an album without issues: %v", err)
	}
	title := "Other"
	if _, err := a.UpdateLibraryTracks(ctx, fixAlbum, map[string]TrackEdit{fixAlbum + "/01 - Bonobo - Prelude.flac": {Title: &title}}); KindOf(err) != Conflict {
		t.Fatalf("edited tracks of an album without issues: %v", err)
	}
	if got := names(t, dir); !slices.Equal(got, before) {
		t.Fatalf("a refused edit changed the folder: %v", got)
	}
	if _, err := a.UpdateLibraryMetadata(ctx, "Electronic/Nobody/2000 - Nothing", map[string]string{"GENRE": "x"}); KindOf(err) != NotFound {
		t.Fatalf("edited an album that is not in the index: %v", err)
	}
}

func TestUseLibraryCoverFile(t *testing.T) {
	ctx := context.Background()
	png := squarePNG(t, 120)
	a, dir := fixApp(t)
	withMetaflac(t, a)

	// Every track carries the cover file already.
	for i, name := range []string{"track1.flac", "track2.flac"} {
		writeTaggedFLAC(t, filepath.Join(dir, name), map[string]string{"TRACKNUMBER": string(rune('1' + i)), "TITLE": name}, png)
	}
	if err := os.WriteFile(filepath.Join(dir, "cover.png"), png, 0o644); err != nil {
		t.Fatal(err)
	}
	scanLibrary(t, a)
	if _, err := a.UseLibraryCoverFile(ctx, fixAlbum); KindOf(err) != Conflict || !strings.Contains(err.Error(), "already") {
		t.Fatalf("embedded the cover file the tracks carry: %v", err)
	}

	// A cover file that is no usable image.
	if err := os.Remove(filepath.Join(dir, "cover.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cover.jpg"), jpegData, 0o644); err != nil {
		t.Fatal(err)
	}
	scanLibrary(t, a)
	if _, err := a.UseLibraryCoverFile(ctx, fixAlbum); KindOf(err) != Invalid || !strings.Contains(err.Error(), "cover.jpg") {
		t.Fatalf("embedded a damaged cover file: %v", err)
	}

	// An upload that is not an image.
	if _, err := a.SetLibraryCover(ctx, fixAlbum, []byte("nope")); KindOf(err) != Invalid {
		t.Fatalf("accepted a cover that is not an image: %v", err)
	}
}

// squarePNG encodes a blank PNG image of side by side pixels.
func squarePNG(t *testing.T, side int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, side, side))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// With libraryReadOnly, nothing changes an album of the library, while the
// check still reports its issues.
func TestLibraryReadOnly(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)
	withMetaflac(t, a)
	a.readOnly = true
	before := names(t, dir)

	if got := fixes(t, a); len(got) == 0 {
		t.Fatal("the check found nothing to fix")
	}
	title := "Other"
	for name, err := range map[string]error{
		"fix names":  func() error { _, err := a.FixLibraryAlbum(ctx, fixAlbum, FixNames); return err }(),
		"cover file": func() error { _, err := a.FixLibraryAlbum(ctx, fixAlbum, FixCoverFile); return err }(),
		"tags": func() error {
			_, err := a.UpdateLibraryMetadata(ctx, fixAlbum, map[string]string{"GENRE": "Jazz"})
			return err
		}(),
		"tracks": func() error {
			_, err := a.UpdateLibraryTracks(ctx, fixAlbum, map[string]TrackEdit{fixAlbum + "/track1.flac": {Title: &title}})
			return err
		}(),
		"cover":          func() error { _, err := a.SetLibraryCover(ctx, fixAlbum, squarePNG(t, 120)); return err }(),
		"cover file use": func() error { _, err := a.UseLibraryCoverFile(ctx, fixAlbum); return err }(),
	} {
		if KindOf(err) != Conflict || !strings.Contains(fmt.Sprint(err), "read-only") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := names(t, dir); !slices.Equal(got, before) {
		t.Fatalf("the folder changed: %v", got)
	}
	tracks, err := a.LibraryTracks(ctx, fixAlbum)
	if err != nil || tracks[0].Tag("TITLE") != "Prelude" || tracks[0].Tag("GENRE") != "Electronic" {
		t.Fatalf("the tracks changed: %+v %v", tracks, err)
	}
}
