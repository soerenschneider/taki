package app

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/soerenschneider/taki/internal/catalog"
)

func libTrack(file string, tags map[string]string, cover string) catalog.Track {
	t := catalog.Track{File: file, Tags: map[string][]string{}}
	for k, v := range tags {
		t.Tags[k] = []string{v}
	}
	if cover != "" {
		t.Cover = &catalog.Cover{ID: cover}
	}
	return t
}

// goodAlbum is filed and tagged the way a move would leave it.
func goodAlbum() catalog.Album {
	p := "Electronic/Bonobo/2010 - Black Sands"
	tags := func(n, title, artist string) map[string]string {
		return map[string]string{"TITLE": title, "TRACKNUMBER": n, "ARTIST": artist, "ALBUMARTIST": "Bonobo",
			"ALBUM": "Black Sands", "GENRE": "Electronic", "DATE": "2010-03-29"}
	}
	return catalog.Album{
		Path: p,
		Tracks: []catalog.Track{
			libTrack(p+"/01 - Bonobo - Prelude.flac", tags("1", "Prelude", "Bonobo"), "c1"),
			libTrack(p+"/02 - Bonobo - Kiara.flac", tags("2", "Kiara", "Bonobo feat. Andreya Triana"), "c1"),
		},
		CoverFile: &catalog.CoverFile{Name: "cover.jpg", ID: "c1"},
	}
}

func kinds(issues []LibraryIssue) string {
	var k []string
	for _, is := range issues {
		k = append(k, is.Kind+": "+is.Message)
	}
	return strings.Join(k, "\n")
}

func TestCheckAlbum(t *testing.T) {
	if la := checkAlbum(goodAlbum(), Rules{}); len(la.Issues) != 0 {
		t.Fatalf("a well-kept album has issues:\n%s", kinds(la.Issues))
	}

	for name, c := range map[string]struct {
		change func(a *catalog.Album)
		want   string
	}{
		"wrong depth":   {func(a *catalog.Album) { a.Path = "Bonobo/2010 - Black Sands" }, "layout"},
		"folder name":   {func(a *catalog.Album) { a.Path = "Electronic/Bonobo/Black Sands" }, "layout"},
		"genre folder":  {func(a *catalog.Album) { a.Path = "Downtempo/Bonobo/2010 - Black Sands" }, "folder: Genre is “Electronic” in the tags, but the album is in “Downtempo”"},
		"spelling only": {func(a *catalog.Album) { a.Path = "electronic/Bonobo/2010 - Black Sands" }, "folder: Genre is “Electronic” in the tags but “electronic” in the folder name"},
		"year":          {func(a *catalog.Album) { a.Path = "Electronic/Bonobo/2011 - Black Sands" }, "folder: Year is 2010"},
		"missing title": {func(a *catalog.Album) { delete(a.Tracks[1].Tags, "TITLE") }, "missing: Title missing on 1 track"},
		"genre differs": {func(a *catalog.Album) { a.Tracks[1].Tags["GENRE"] = []string{"Jazz"} }, "differs: Genre differs between tracks: “Electronic”, “Jazz”"},
		"file name":     {func(a *catalog.Album) { a.Tracks[1].File = a.Path + "/kiara.flac" }, "names: 1 file not named"},
		"no cover":      {func(a *catalog.Album) { a.Tracks[1].Cover = nil }, "cover: 1 track without a cover"},
		"two covers":    {func(a *catalog.Album) { a.Tracks[1].Cover = &catalog.Cover{ID: "c2"} }, "cover: The cover differs"},
		"small cover": {func(a *catalog.Album) {
			for i := range a.Tracks {
				a.Tracks[i].Cover = &catalog.Cover{ID: "c1", Width: 300, Height: 300}
			}
		}, "cover: The cover is only 300×300"},
		"cover file":  {func(a *catalog.Album) { a.CoverFile = nil }, "cover: No cover.jpg"},
		"stale file":  {func(a *catalog.Album) { a.CoverFile.ID = "old" }, "cover: cover.jpg is not the cover"},
		"unreadable":  {func(a *catalog.Album) { a.Tracks[1] = catalog.Track{File: a.Tracks[1].File, Error: "bad"} }, "unreadable: 1 file could not be read"},
		"other files": {func(a *catalog.Album) { a.Other = []string{"booklet.pdf"} }, "other: Other files: booklet.pdf"},
	} {
		a := goodAlbum()
		c.change(&a)
		if got := kinds(checkAlbum(a, Rules{}).Issues); !strings.Contains(got, c.want) {
			t.Errorf("%s: want %q in\n%s", name, c.want, got)
		}
	}

	// Different artists need an album artist. Without one, the tracks'
	// own artists name the files.
	a := goodAlbum()
	for i := range a.Tracks {
		delete(a.Tracks[i].Tags, "ALBUMARTIST")
	}
	a.Tracks[1].File = a.Path + "/02 - Bonobo feat. Andreya Triana - Kiara.flac"
	// Players may split it: the artist most tracks are by is proposed.
	la := checkAlbum(a, Rules{})
	if got := kinds(la.Issues); got != "albumartist: No album artist, though the tracks' artists differ; 2 of 2 tracks are by “Bonobo”" {
		t.Errorf("featured artists without album artist: %s", got)
	}
	if c := la.Issues[0].Choices; len(c) != 1 || c[0].Tags["ALBUMARTIST"] != "Bonobo" {
		t.Errorf("choices %+v", c)
	}
	a.Tracks[1].Tags["ARTIST"] = []string{"Floating Points"}
	if got := kinds(checkAlbum(a, Rules{}).Issues); !strings.Contains(got, "differs: Artist differs") {
		t.Errorf("different artists without album artist: %s", got)
	}

	rules := Rules{Genres: []Alias{{"Electronic", "Electronica"}}}
	if got := kinds(checkAlbum(goodAlbum(), rules).Issues); !strings.Contains(got, "rules: Genre “Electronic” → “Electronica”") {
		t.Errorf("rules: %s", got)
	}
}

func TestCheckAlbumChoices(t *testing.T) {
	choices := func(la LibraryAlbum, kind string) []Choice {
		for _, is := range la.Issues {
			if is.Kind == kind && (kind != "differs" || strings.HasPrefix(is.Message, "Genre")) {
				return is.Choices
			}
		}
		t.Fatalf("no %s issue in\n%s", kind, kinds(la.Issues))
		return nil
	}

	a := goodAlbum()
	a.Tracks[1].Tags["GENRE"] = []string{"Jazz"}
	a.Tracks[0].Tags["DATE"] = []string{""}
	la := checkAlbum(a, Rules{})
	got := choices(la, "differs")
	if len(got) != 2 || got[0].Label != "Use “Electronic”" || got[1].Tags["GENRE"] != "Jazz" || got[1].Album != a.Path {
		t.Fatalf("genre choices: %+v", got)
	}
	// An empty value is no choice: it would remove the tag.
	for _, is := range la.Issues {
		if strings.HasPrefix(is.Message, "Year differs") && (len(is.Choices) != 1 || is.Choices[0].Tags["DATE"] != "2010-03-29") {
			t.Fatalf("year choices: %+v", is.Choices)
		}
	}

	rules := Rules{Genres: []Alias{{"Electronic", "Electronica"}}}
	got = choices(checkAlbum(goodAlbum(), rules), "rules")
	if len(got) != 1 || got[0].Tags["GENRE"] != "Electronica" || !strings.Contains(got[0].Confirm, "Genre “Electronica”") {
		t.Fatalf("rule choices: %+v", got)
	}
	rules.Artists = []Alias{{"Bonobo", "Simon Green"}}
	got = choices(checkAlbum(goodAlbum(), rules), "rules")
	if len(got) != 1 || got[0].Label != "Apply all 2 rules" || got[0].Tags["GENRE"] != "Electronica" || got[0].Tags["ALBUMARTIST"] != "Simon Green" {
		t.Fatalf("rule choices: %+v", got)
	}

	// No choices while a file cannot be read: writing would fail on it.
	a = goodAlbum()
	a.Tracks[1] = catalog.Track{File: a.Tracks[1].File, Error: "bad"}
	a.Tracks = append(a.Tracks, libTrack(a.Path+"/03 - Bonobo - Kong.flac", map[string]string{"TITLE": "Kong", "TRACKNUMBER": "3", "ARTIST": "Bonobo",
		"ALBUMARTIST": "Bonobo", "ALBUM": "Black Sands", "GENRE": "Jazz", "DATE": "2010-03-29"}, "c1"))
	if got := choices(checkAlbum(a, Rules{}), "differs"); got != nil {
		t.Fatalf("choices with an unreadable file: %+v", got)
	}
}

func TestCheckAcross(t *testing.T) {
	album := func(p string) LibraryAlbum {
		return checkAlbum(catalog.Album{Path: p, Tracks: []catalog.Track{libTrack(p+"/01 - X.flac", map[string]string{"TITLE": "X", "TRACKNUMBER": "1"}, "")}}, Rules{})
	}
	issues := checkAcross([]LibraryAlbum{
		album("Metal/Nirvana/1991 - Nevermind"),
		album("Progressive Rock/Nirvana/1968 - All of Us"),
		album("Pop/Björk/1995 - Post"),
		album("Electronic/Bjork/1995 - Post"),
		album("electronic/Moderat/2013 - II"),
	})
	got := kinds(issues)
	for _, want := range []string{
		"spelling: Genre folders spelled differently: “Electronic”, “electronic”",
		"spelling: Artist folders spelled differently: “Björk”, “Bjork”",
		"genres: “Nirvana” is filed under Metal, Progressive Rock",
		"duplicate: The same album may be in the library 2 times",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in\n%s", want, got)
		}
	}
	for _, is := range issues {
		if is.Message == "Genre folders spelled differently: “Electronic”, “electronic”" {
			if len(is.Choices) != 2 || *is.Choices[1].Spelling != (Spelling{"genre", "electronic"}) {
				t.Errorf("spelling choices: %+v", is.Choices)
			}
		}
	}
}

// Names made by other programs, which replace or drop characters that file
// names cannot or should not hold, are accepted.
func TestCheckAlbumAllowsSanitizedNames(t *testing.T) {
	a := goodAlbum()
	a.Path = "Electronic/Bonobo/2010 - Black Sands - Remixed"
	for i := range a.Tracks {
		a.Tracks[i].Tags["ALBUM"] = []string{"Black Sands // Remixed"}
		a.Tracks[i].File = a.Path + "/" + path.Base(a.Tracks[i].File)
	}
	a.Tracks[0].Tags["TITLE"] = []string{"Prelude: Intro?"}
	a.Tracks[0].File = a.Path + "/01 - Bonobo - Prelude- Intro_.flac"
	if got := kinds(checkAlbum(a, Rules{}).Issues); got != "" {
		t.Errorf("sanitized names reported:\n%s", got)
	}

	// The scheme itself still counts: a period after the number is wrong.
	a.Tracks[0].File = a.Path + "/01. Bonobo - Prelude- Intro_.flac"
	la := checkAlbum(a, Rules{})
	if got := kinds(la.Issues); !strings.HasPrefix(got, "names: 1 file not named") {
		t.Errorf("got %s", got)
	}
	if len(la.Renames) != 1 || path.Base(la.Renames[0].To) != "01 - Bonobo - Prelude - Intro.flac" {
		t.Errorf("renames: %v", la.Renames)
	}
}

func TestCheckAlbumAllowsRipLogs(t *testing.T) {
	a := goodAlbum()
	a.Other = []string{"accurip.txt", "rip.log", "Album.SHA256", "album.md5", "rip.accurip"}
	if got := kinds(checkAlbum(a, Rules{}).Issues); got != "" {
		t.Errorf("rip logs and checksums reported: %s", got)
	}
	a.Other = append(a.Other, "scan.pdf")
	if got := kinds(checkAlbum(a, Rules{}).Issues); got != "other: Other files: scan.pdf" {
		t.Errorf("got %s", got)
	}
}

func TestAlbumArtistCheck(t *testing.T) {
	album := func(artists ...string) catalog.Album {
		a := catalog.Album{Path: "Electronic/Bonobo/2010 - Black Sands"}
		for i, artist := range artists {
			a.Tracks = append(a.Tracks, libTrack(fmt.Sprintf("%s/%02d.flac", a.Path, i+1), map[string]string{
				"TITLE": "T", "TRACKNUMBER": fmt.Sprint(i + 1), "ARTIST": artist, "ALBUM": "Black Sands", "GENRE": "Electronic", "DATE": "2010"}, "c1"))
		}
		return a
	}
	has := func(a catalog.Album) bool {
		return slices.ContainsFunc(checkAlbum(a, Rules{}).Issues, func(is LibraryIssue) bool { return is.Kind == "albumartist" })
	}
	if !has(album("Bonobo", "Bonobo", "Floating Points")) {
		t.Error("a guest artist on one track without an album artist is not reported")
	}
	// The same artist everywhere groups fine; a compilation has no
	// primary artist.
	if has(album("Bonobo", "Bonobo")) || has(album("A", "B", "C")) {
		t.Error("reported without a reason or without a primary artist")
	}
	// Not without choices while a file cannot be read: offered, not fixed.
	a := album("Bonobo", "Bonobo feat. X", "Bonobo")
	a.Tracks = append(a.Tracks, catalog.Track{File: a.Path + "/04.flac", Error: "bad"})
	for _, is := range checkAlbum(a, Rules{}).Issues {
		if is.Kind == "albumartist" && len(is.Choices) != 0 {
			t.Errorf("a fix offered with an unreadable file: %+v", is.Choices)
		}
	}
}

// The discs of an album, in folders such as "cd1" inside the album folder,
// are filed under the artist and not duplicates of each other.
func TestCheckAlbumDiscFolders(t *testing.T) {
	disc := func(name string) LibraryAlbum {
		a := goodAlbum()
		p := a.Path + "/" + name
		for i := range a.Tracks {
			a.Tracks[i].File = p + "/" + path.Base(a.Tracks[i].File)
		}
		a.Path = p
		return checkAlbum(a, Rules{})
	}
	for _, name := range []string{"cd1", "CD 2", "Disc 1", "disk2", "cd_3"} {
		la := disc(name)
		if got := kinds(la.Issues); got != "" {
			t.Errorf("%s: %s", name, got)
		}
		if la.Genre != "Electronic" || la.Artist != "Bonobo" || la.Folder != "2010 - Black Sands" || la.Disc != name {
			t.Errorf("%s: %q %q %q %q", name, la.Genre, la.Artist, la.Folder, la.Disc)
		}
	}
	if got := kinds(disc("extras").Issues); !strings.Contains(got, "layout") {
		t.Errorf("a non-disc subfolder is not flagged: %q", got)
	}
	if got := kinds(checkAcross([]LibraryAlbum{disc("cd1"), disc("cd2")})); got != "" {
		t.Errorf("discs reported across albums: %s", got)
	}
}

func TestSplitDisc(t *testing.T) {
	for p, want := range map[string][2]string{
		"Rock/A/2000 - B/cd1":   {"Rock/A/2000 - B", "cd1"},
		"Rock/A/2000 - B":       {"Rock/A/2000 - B", ""},
		"cd1":                   {"cd1", ""},
		"Rock/A/2000 - B/Bonus": {"Rock/A/2000 - B/Bonus", ""},
	} {
		if a, d := splitDisc(p); a != want[0] || d != want[1] {
			t.Errorf("splitDisc(%q) = %q, %q", p, a, d)
		}
	}
}
