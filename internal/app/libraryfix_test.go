package app

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soerenschneider/taki/internal/catalog"
	"github.com/soerenschneider/taki/internal/collection"
)

const fixAlbum = "Electronic/Bonobo/2010 - Black Sands"

// fixApp returns an App over a library with one album whose files are not
// named by the scheme and that has no cover file.
func fixApp(t *testing.T) (*App, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, filepath.FromSlash(fixAlbum))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tags := func(n, title string) map[string]string {
		return map[string]string{"TRACKNUMBER": n, "TITLE": title, "ARTIST": "Bonobo", "ALBUMARTIST": "Bonobo",
			"ALBUM": "Black Sands", "GENRE": "Electronic", "DATE": "2010"}
	}
	writeTaggedFLAC(t, filepath.Join(dir, "track1.flac"), tags("1", "Prelude"), jpegData)
	writeTaggedFLAC(t, filepath.Join(dir, "track2.flac"), tags("2", "Kiara"), jpegData)
	a := &App{catalog: catalog.Open(root, filepath.Join(t.TempDir(), "index.json.gz"))}
	scanLibrary(t, a)
	return a, dir
}

func scanLibrary(t *testing.T, a *App) {
	t.Helper()
	if err := a.catalog.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func fixes(t *testing.T, a *App) []LibraryFix {
	t.Helper()
	la, err := a.LibraryAlbum(fixAlbum)
	if err != nil {
		t.Fatal(err)
	}
	var out []LibraryFix
	for _, is := range la.Issues {
		if is.Fix != "" {
			out = append(out, is.Fix)
		}
	}
	return out
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestFixLibraryAlbum(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)
	if got := fixes(t, a); !slices.Equal(got, []LibraryFix{FixNames, FixCoverFile}) {
		t.Fatalf("fixes offered: %v", got)
	}

	if _, err := a.FixLibraryAlbum(ctx, fixAlbum, FixNames); err != nil {
		t.Fatal(err)
	}
	want := []string{"01 - Bonobo - Prelude.flac", "02 - Bonobo - Kiara.flac"}
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Fatalf("after renaming: %v", got)
	}

	// The index still lists the old names: nothing is done until a rescan.
	if _, err := a.FixLibraryAlbum(ctx, fixAlbum, FixCoverFile); KindOf(err) != Conflict || !strings.Contains(err.Error(), "rescan") {
		t.Fatalf("fixed an album that changed since it was indexed: %v", err)
	}
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Fatalf("a refused fix changed the folder: %v", got)
	}

	scanLibrary(t, a)
	if got := fixes(t, a); !slices.Equal(got, []LibraryFix{FixCoverFile}) {
		t.Fatalf("fixes offered after renaming: %v", got)
	}
	if _, err := a.FixLibraryAlbum(ctx, fixAlbum, FixNames); KindOf(err) != Conflict {
		t.Fatalf("renamed correctly named files: %v", err)
	}
	if _, err := a.FixLibraryAlbum(ctx, fixAlbum, FixCoverFile); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "cover.jpg")); err != nil || string(data) != string(jpegData) {
		t.Fatalf("cover.jpg: %q %v", data, err)
	}

	scanLibrary(t, a)
	if la, _ := a.LibraryAlbum(fixAlbum); len(la.Issues) != 0 {
		t.Fatalf("issues left after the fixes:\n%s", kinds(la.Issues))
	}
	// A cover file is never replaced.
	if _, err := a.FixLibraryAlbum(ctx, fixAlbum, FixCoverFile); KindOf(err) != Conflict {
		t.Fatalf("saved a cover file over an existing one: %v", err)
	}
}

func TestFixLibraryAlbumRefusesChangedFiles(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)

	// A track rewritten since the scan, e.g. retagged by another program.
	p := filepath.Join(dir, "track2.flac")
	writeTaggedFLAC(t, p, map[string]string{"TRACKNUMBER": "1", "TITLE": "Kiara"}, jpegData)
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	for _, fix := range []LibraryFix{FixNames, FixCoverFile} {
		if _, err := a.FixLibraryAlbum(ctx, fixAlbum, fix); KindOf(err) != Conflict {
			t.Fatalf("%s: fixed an album that changed since it was indexed: %v", fix, err)
		}
	}
	if got := names(t, dir); !slices.Equal(got, []string{"track1.flac", "track2.flac"}) {
		t.Fatalf("a refused fix changed the folder: %v", got)
	}

	// After a rescan the tags clash: two tracks numbered 1.
	scanLibrary(t, a)
	if _, err := a.FixLibraryAlbum(ctx, fixAlbum, FixNames); KindOf(err) != Invalid {
		t.Fatalf("renamed tracks with the same number: %v", err)
	}
	if got := fixes(t, a); slices.Contains(got, FixNames) {
		t.Fatalf("offered to rename tracks with the same number: %v", got)
	}
}

func TestFixCoverFileNeedsOneCover(t *testing.T) {
	a, dir := fixApp(t)
	writeTaggedFLAC(t, filepath.Join(dir, "track2.flac"), map[string]string{"TRACKNUMBER": "2", "TITLE": "Kiara"}, pngData)
	scanLibrary(t, a)
	if got := fixes(t, a); slices.Contains(got, FixCoverFile) {
		t.Fatalf("offered a cover file for tracks with different covers: %v", got)
	}
	if _, err := a.FixLibraryAlbum(context.Background(), fixAlbum, FixCoverFile); KindOf(err) != Conflict {
		t.Fatalf("saved a cover file for tracks with different covers: %v", err)
	}
	if slices.ContainsFunc(names(t, dir), func(n string) bool { return strings.HasPrefix(n, "cover.") }) {
		t.Fatal("a cover file was saved")
	}
}

// withCollection lets a fixApp place albums, as folder fixes need.
func withCollection(t *testing.T, a *App) {
	t.Helper()
	c, err := collection.Open(a.catalog.Root())
	if err != nil {
		t.Fatal(err)
	}
	a.collection = c
}

func TestFixFolder(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)
	withCollection(t, a)
	withMetaflac(t, a)
	root := a.catalog.Root()
	// A .DS_Store does not keep the emptied artist folder alive.
	if err := os.WriteFile(filepath.Join(filepath.Dir(dir), ".DS_Store"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// The tags say Downtempo; the folder is under Electronic.
	if _, err := a.UpdateLibraryMetadata(ctx, fixAlbum, map[string]string{"GENRE": "Downtempo"}); err != nil {
		t.Fatal(err)
	}
	scanLibrary(t, a)
	la, err := a.LibraryAlbum(fixAlbum)
	if err != nil {
		t.Fatal(err)
	}
	want := "Downtempo/Bonobo/2010 - Black Sands"
	if !slices.Contains(fixes(t, a), FixFolder) || la.MoveTo != want {
		t.Fatalf("folder fix: %v to %q\n%s", fixes(t, a), la.MoveTo, kinds(la.Issues))
	}

	res, err := a.FixLibraryAlbum(ctx, fixAlbum, FixFolder)
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != want {
		t.Fatalf("path after the move: %q", res.Path)
	}
	if got := names(t, filepath.Join(root, filepath.FromSlash(want))); len(got) != 2 {
		t.Fatalf("moved folder holds %v", got)
	}
	// Electronic/Bonobo and Electronic are empty now, and gone.
	if _, err := os.Stat(filepath.Join(root, "Electronic")); !os.IsNotExist(err) {
		t.Fatalf("the emptied genre folder is left: %v", err)
	}
	scanLibrary(t, a)
	if _, err := a.LibraryAlbum(want); err != nil {
		t.Fatal(err)
	}
}

func TestFixFolderNotOffered(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		tags  map[string]string
		setup func(t *testing.T, root string)
	}{
		// A spelling of the genre folder the album is in: the tags are to
		// be fixed, not the folder.
		"spelling": {tags: map[string]string{"GENRE": "electronic"}},
		// Another folder is where the tags point.
		"taken": {tags: map[string]string{"DATE": "2011"}, setup: func(t *testing.T, root string) {
			if err := os.MkdirAll(filepath.Join(root, "Electronic", "Bonobo", "2011 - Black Sands"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		// The tags differ between tracks.
		"unclear": {tags: nil, setup: nil},
	} {
		t.Run(name, func(t *testing.T) {
			a, dir := fixApp(t)
			withCollection(t, a)
			withMetaflac(t, a)
			if c.setup != nil {
				c.setup(t, a.catalog.Root())
			}
			if c.tags != nil {
				if _, err := a.UpdateLibraryMetadata(ctx, fixAlbum, c.tags); err != nil {
					t.Fatal(err)
				}
			} else {
				writeTaggedFLAC(t, filepath.Join(dir, "track2.flac"), map[string]string{"TRACKNUMBER": "2", "TITLE": "Kiara", "ALBUMARTIST": "Bonobo",
					"ALBUM": "Black Sands", "GENRE": "Jazz", "DATE": "2010"}, jpegData)
			}
			scanLibrary(t, a)
			if slices.Contains(fixes(t, a), FixFolder) {
				t.Fatal("offered to move the folder")
			}
			if _, err := a.FixLibraryAlbum(ctx, fixAlbum, FixFolder); KindOf(err) != Conflict {
				t.Fatalf("moved the folder: %v", err)
			}
		})
	}
}

func TestFixLibraryKind(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)
	withMetaflac(t, a)
	root := a.catalog.Root()
	// Two more albums with file names to fix.
	for _, album := range []string{"Electronic/Bonobo/2013 - The North Borders", "Electronic/Bonobo/2017 - Migration"} {
		d := filepath.Join(root, filepath.FromSlash(album))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		year, title, _ := strings.Cut(path.Base(album), " - ")
		writeTaggedFLAC(t, filepath.Join(d, "a.flac"), map[string]string{"TRACKNUMBER": "1", "TITLE": "First", "ALBUMARTIST": "Bonobo",
			"ALBUM": title, "GENRE": "Electronic", "DATE": year}, jpegData)
	}
	scanLibrary(t, a)
	report, err := a.LibraryReport()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(report.Fixable("names")); got != 3 {
		t.Fatalf("fixable names: %d", got)
	}

	// One album changes after the scan: it fails, the others are fixed.
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(dir, "track1.flac"), later, later); err != nil {
		t.Fatal(err)
	}
	res, err := a.FixLibraryKind(ctx, "names")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fixed) != 2 || len(res.Failed) != 1 || !strings.HasPrefix(res.Failed[0], fixAlbum+": ") {
		t.Fatalf("fixed %v, failed %v", res.Fixed, res.Failed)
	}
	if got := names(t, filepath.Join(root, "Electronic", "Bonobo", "2017 - Migration")); !slices.Equal(got, []string{"01 - Bonobo - First.flac"}) {
		t.Fatalf("not renamed: %v", got)
	}

	// The name rules, applied as tags.
	a.rules = Rules{Genres: []Alias{{"Electronic", "Electronica"}}}
	scanLibrary(t, a)
	report, _ = a.LibraryReport()
	if got := report.Fixable("rules"); len(got) != 3 || got[0].Tags["GENRE"] != "Electronica" {
		t.Fatalf("fixable rules: %+v", got)
	}
	if res, err := a.FixLibraryKind(ctx, "rules"); err != nil || len(res.Fixed) != 3 {
		t.Fatalf("rules: %+v %v", res, err)
	}
	if _, err := a.FixLibraryKind(ctx, "duplicate"); KindOf(err) != Conflict {
		t.Fatalf("fixed a kind without one-click fixes: %v", err)
	}
	a.readOnly = true
	if _, err := a.FixLibraryKind(ctx, "names"); KindOf(err) != Conflict {
		t.Fatalf("fixed a read-only library: %v", err)
	}
}

func TestEmptyFolders(t *testing.T) {
	ctx := context.Background()
	a, _ := fixApp(t)
	root := a.catalog.Root()
	mkdir := func(p string) string {
		t.Helper()
		d := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		return d
	}
	write := func(p string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(p)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mkdir("Metal/Gojira/2016 - Magma")
	mkdir("Metal/Gojira/2021 - Fortitude")
	write("Metal/Gojira/2021 - Fortitude/.DS_Store")
	mkdir("Metal/Gojira/2012 - The Flesh Alive")
	write("Metal/Gojira/2012 - The Flesh Alive/01.mp3")
	// A multi-disc album: the parent has no FLAC files but subfolders.
	mkdir("Metal/Gojira/2005 - Box/CD1")
	writeTaggedFLAC(t, filepath.Join(root, "Metal", "Gojira", "2005 - Box", "CD1", "01.flac"), map[string]string{"TITLE": "x"}, nil)
	scanLibrary(t, a)

	report, err := a.LibraryReport()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, is := range report.Issues {
		if is.Kind == "empty" || is.Kind == "noflac" {
			got = append(got, is.Kind+" "+is.Folder+": "+is.Message)
		}
	}
	slices.Sort(got)
	want := []string{
		"empty Metal/Gojira/2016 - Magma: Empty folder",
		"empty Metal/Gojira/2021 - Fortitude: Empty folder",
		"noflac Metal/Gojira/2012 - The Flesh Alive: No FLAC files, only 01.mp3",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("folder issues:\n%s", strings.Join(got, "\n"))
	}
	if n := len(report.Fixable("noflac")); n != 0 {
		t.Fatalf("offered to remove %d folders with files", n)
	}

	// A file arrives after the scan: that folder is left alone.
	write("Metal/Gojira/2016 - Magma/01.flac")
	res, err := a.FixLibraryKind(ctx, "empty")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fixed) != 1 || len(res.Failed) != 1 || !strings.Contains(res.Failed[0], "not empty any more") {
		t.Fatalf("fixed %v, failed %v", res.Fixed, res.Failed)
	}
	if _, err := os.Stat(filepath.Join(root, "Metal", "Gojira", "2021 - Fortitude")); !os.IsNotExist(err) {
		t.Fatal("the empty folder is left")
	}
	if _, err := os.Stat(filepath.Join(root, "Metal", "Gojira")); err != nil {
		t.Fatal("the artist folder, which is not empty, was removed")
	}

	// Removing the only album folder of a genre removes the genre too.
	mkdir("Jazz/Nobody/2000 - Nothing")
	scanLibrary(t, a)
	if res, err := a.FixLibraryKind(ctx, "empty"); err != nil || len(res.Fixed) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(root, "Jazz")); !os.IsNotExist(err) {
		t.Fatal("the emptied genre folder is left")
	}

	a.readOnly = true
	mkdir("Pop/X/2001 - Y")
	scanLibrary(t, a)
	if _, err := a.FixLibraryKind(ctx, "empty"); KindOf(err) != Conflict {
		t.Fatalf("removed a folder of a read-only library: %v", err)
	}
}

func TestFixAlbumArtist(t *testing.T) {
	ctx := context.Background()
	a, dir := fixApp(t)
	withMetaflac(t, a)
	tags := func(n, title, artist string) map[string]string {
		return map[string]string{"TRACKNUMBER": n, "TITLE": title, "ARTIST": artist, "ALBUM": "Black Sands", "GENRE": "Electronic", "DATE": "2010"}
	}
	for _, name := range []string{"track1.flac", "track2.flac"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeTaggedFLAC(t, filepath.Join(dir, "01 - Bonobo - Prelude.flac"), tags("1", "Prelude", "Bonobo"), jpegData)
	writeTaggedFLAC(t, filepath.Join(dir, "02 - Bonobo feat. Andreya Triana - Kiara.flac"), tags("2", "Kiara", "Bonobo feat. Andreya Triana"), jpegData)
	writeTaggedFLAC(t, filepath.Join(dir, "03 - Bonobo - Kong.flac"), tags("3", "Kong", "Bonobo"), jpegData)
	scanLibrary(t, a)

	report, err := a.LibraryReport()
	if err != nil {
		t.Fatal(err)
	}
	plans := report.Fixable("albumartist")
	if len(plans) != 1 || plans[0].Tags["ALBUMARTIST"] != "Bonobo" {
		t.Fatalf("plans %+v", plans)
	}
	res, err := a.FixLibraryKind(ctx, "albumartist")
	if err != nil || len(res.Fixed) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	tracks, err := a.LibraryTracks(ctx, fixAlbum)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range tracks {
		if tr.Tag("ALBUMARTIST") != "Bonobo" {
			t.Fatalf("%s: album artist %q", tr.File, tr.Tag("ALBUMARTIST"))
		}
	}
	// The featured artist leaves the file name, which follows the album
	// artist now; the tag keeps it.
	want := []string{"01 - Bonobo - Prelude.flac", "02 - Bonobo - Kiara.flac", "03 - Bonobo - Kong.flac"}
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Fatalf("files %v", got)
	}
	if tracks[1].Tag("ARTIST") != "Bonobo feat. Andreya Triana" {
		t.Fatalf("the track's artist changed: %q", tracks[1].Tag("ARTIST"))
	}
	scanLibrary(t, a)
	if report, _ := a.LibraryReport(); len(report.Fixable("albumartist")) != 0 {
		t.Fatal("still reported after the fix")
	}
}
