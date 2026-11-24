package flac

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// TestReadMetadata checks the reader against what the real flac and
// metaflac tools write.
func TestReadMetadata(t *testing.T) {
	for _, tool := range []string{"flac", "metaflac"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	dir := t.TempDir()
	raw := filepath.Join(dir, "a.raw")
	// 1.5 seconds of 16-bit mono at 44.1 kHz.
	if err := os.WriteFile(raw, make([]byte, 44100*2*3/2), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "a.flac")
	run := func(name string, args ...string) {
		if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	run("flac", "-s", "--force-raw-format", "--endian=little", "--sign=signed", "--channels=1", "--bps=16", "--sample-rate=44100", "-o", file, raw)
	run("metaflac", "--set-tag=TITLE=Kiara", "--set-tag=artist=Bonobo", "--set-tag=ARTIST=Andreya Triana",
		"--set-tag=COMMENT=a=b", "--set-tag=ALBUM=Björk ünïcode", file)

	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc\xf8\xcf\xc0\x00\x00\x03\x01\x01\x00\xc9\xfe\x92\xef\x00\x00\x00\x00IEND\xaeB`\x82")
	img := filepath.Join(dir, "cover.png")
	if err := os.WriteFile(img, png, 0o644); err != nil {
		t.Fatal(err)
	}
	run("metaflac", "--import-picture-from=4||back||"+img, file) // a back cover first
	run("metaflac", "--import-picture-from=3|image/png|||"+img, file)

	m, err := ReadMetadata(file)
	if err != nil {
		t.Fatal(err)
	}
	if m.Duration != 1500*time.Millisecond {
		t.Errorf("duration %v", m.Duration)
	}
	want := map[string][]string{
		"TITLE":   {"Kiara"},
		"ARTIST":  {"Bonobo", "Andreya Triana"}, // names are case-insensitive
		"COMMENT": {"a=b"},
		"ALBUM":   {"Björk ünïcode"},
	}
	if !reflect.DeepEqual(m.Comments, want) {
		t.Errorf("comments %q", m.Comments)
	}
	if p := m.Cover; p == nil || p.Type != PictureFrontCover || !bytes.Equal(p.Data, png) {
		t.Errorf("cover %+v", p)
	}

	if _, err := ReadMetadata(raw); err == nil {
		t.Error("accepted a non-FLAC file")
	}
}
