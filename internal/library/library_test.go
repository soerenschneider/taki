package library

import (
	"os"
	"path/filepath"
	"testing"
)

func TestContentsIgnoresAllowedExtras(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	album := filepath.Join(dir, "A")
	for _, name := range []string{"01 - X - One.flac", "accurip.txt", "cover.jpg", "rip.log", "Album.SHA256", "album.md5", "rip.accurip", "booklet.pdf", "Scans/rip.log", ".part"} {
		p := filepath.Join(album, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	flac, other, err := l.Contents("A")
	if err != nil {
		t.Fatal(err)
	}
	if len(flac) != 1 {
		t.Errorf("flac: %v", flac)
	}
	// Only files directly in the album folder are extras.
	want := []string{filepath.Join(album, "Scans", "rip.log"), filepath.Join(album, "booklet.pdf")}
	if len(other) != 2 || other[0] != want[0] || other[1] != want[1] {
		t.Errorf("other: %v", other)
	}
}
