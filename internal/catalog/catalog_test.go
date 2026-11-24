package catalog

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeFLAC writes the metadata of a FLAC file: STREAMINFO, the tags and,
// unless cover is nil, a front cover. The catalog reads nothing more.
func writeFLAC(t *testing.T, p string, tags map[string]string, cover []byte) {
	t.Helper()
	block := func(last bool, typ byte, body []byte) []byte {
		hdr := []byte{typ, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}
		if last {
			hdr[0] |= 0x80
		}
		return append(hdr, body...)
	}
	le := func(b []byte, s string) []byte {
		return append(binary.LittleEndian.AppendUint32(b, uint32(len(s))), s...)
	}
	be := func(b []byte, v int) []byte { return binary.BigEndian.AppendUint32(b, uint32(v)) }

	comments := le(nil, "test")
	comments = binary.LittleEndian.AppendUint32(comments, uint32(len(tags)))
	for k, v := range tags {
		comments = le(comments, k+"="+v)
	}
	data := append([]byte("fLaC"), block(false, 0, make([]byte, 34))...)
	data = append(data, block(cover == nil, 4, comments)...)
	if cover != nil {
		var pic []byte
		pic = be(pic, 3)
		pic = be(pic, len("image/jpeg"))
		pic = append(pic, "image/jpeg"...)
		pic = be(be(be(be(be(pic, 0), 500), 500), 24), 0)
		pic = be(pic, len(cover))
		pic = append(pic, cover...)
		data = append(data, block(true, 6, pic)...)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func scan(t *testing.T, c *Catalog) State {
	t.Helper()
	if err := c.scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c.State()
}

func TestScan(t *testing.T) {
	root := t.TempDir()
	album := filepath.Join(root, "Electronic", "Bonobo", "2010 - Black Sands")
	writeFLAC(t, filepath.Join(album, "01 - Prelude.flac"), map[string]string{"TITLE": "Prelude", "ARTIST": "Bonobo"}, []byte("jpeg"))
	writeFLAC(t, filepath.Join(album, "02 - Kiara.flac"), map[string]string{"TITLE": "Kiara", "ARTIST": "Bonobo"}, nil)
	for name, data := range map[string]string{"cover.jpg": "jpeg", "notes.txt": "x", ".DS_Store": "x"} {
		if err := os.WriteFile(filepath.Join(album, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "Electronic", "folder.jpg"), nil, 0o644); err != nil {
		t.Fatal(err) // not an album: no FLAC files next to it
	}
	writeFLAC(t, filepath.Join(root, ".trash", "x.flac"), nil, nil)

	cachePath := filepath.Join(t.TempDir(), "index.json.gz")
	c := Open(root, cachePath)
	s := scan(t, c)
	if len(s.Albums) != 1 {
		t.Fatalf("got %+v", s.Albums)
	}
	a := s.Albums[0]
	if a.Path != "Electronic/Bonobo/2010 - Black Sands" || len(a.Tracks) != 2 || len(a.Other) != 1 || a.Other[0] != "notes.txt" {
		t.Fatalf("got %+v", a)
	}
	first := a.Tracks[0]
	if first.File != a.Path+"/01 - Prelude.flac" || first.Tag("TITLE") != "Prelude" || first.Cover == nil || first.Cover.Width != 500 {
		t.Fatalf("got %+v", first)
	}
	if a.Tracks[1].Cover != nil {
		t.Fatal("a track without a cover got one")
	}
	// The cover file is the same image as the embedded cover.
	if a.CoverFile == nil || a.CoverFile.ID != first.Cover.ID {
		t.Fatalf("cover file %+v", a.CoverFile)
	}
	if got, ok := c.Album(a.Path); !ok || got.Path != a.Path {
		t.Fatal("album not found by path")
	}

	// A changed file is read again; the cache survives a restart.
	later := time.Now().Add(time.Minute)
	writeFLAC(t, filepath.Join(album, "02 - Kiara.flac"), map[string]string{"TITLE": "Kiara (Live)", "ARTIST": "Bonobo"}, nil)
	if err := os.Chtimes(filepath.Join(album, "02 - Kiara.flac"), later, later); err != nil {
		t.Fatal(err)
	}
	c = Open(root, cachePath)
	if len(c.State().Albums) != 1 {
		t.Fatal("the cached index was not loaded")
	}
	if err := c.scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	s = c.State()
	if s.Total != 1 || s.Albums[0].Tracks[1].Tag("TITLE") != "Kiara (Live)" {
		t.Fatalf("read %d files, got %+v", s.Total, s.Albums[0].Tracks[1])
	}
}

func TestScanRecordsUnreadableFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "A"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "A", "broken.flac"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := scan(t, Open(root, filepath.Join(t.TempDir(), "c.gz")))
	if len(s.Albums) != 1 || s.Albums[0].Tracks[0].Error == "" {
		t.Fatalf("got %+v", s.Albums)
	}
}
