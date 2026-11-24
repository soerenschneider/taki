package flac

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestFrontCover round-trips a picture through the real flac and metaflac
// tools, so the parser is checked against what they write.
func TestFrontCover(t *testing.T) {
	for _, tool := range []string{"flac", "metaflac"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "a.flac")
	raw := filepath.Join(dir, "a.raw")
	if err := os.WriteFile(raw, make([]byte, 4410), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(name string, args ...string) {
		if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	run("flac", "-s", "--force-raw-format", "--endian=little", "--sign=signed", "--channels=1", "--bps=16", "--sample-rate=44100", "-o", file, raw)

	if p, err := FrontCover(file); err != nil || p != nil {
		t.Fatalf("want no cover, got %v %v", p, err)
	}

	// A 1x1 PNG.
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc\xf8\xcf\xc0\x00\x00\x03\x01\x01\x00\xc9\xfe\x92\xef\x00\x00\x00\x00IEND\xaeB`\x82")
	img := filepath.Join(dir, "cover.png")
	if err := os.WriteFile(img, png, 0o644); err != nil {
		t.Fatal(err)
	}
	run("metaflac", "--import-picture-from=4||back||"+img, file) // a back cover first
	run("metaflac", "--import-picture-from=3|image/png|||"+img, file)

	p, err := FrontCover(file)
	if err != nil {
		t.Fatal(err)
	}
	if p == nil || p.Type != PictureFrontCover || p.MIME != "image/png" || p.Width != 1 || p.Height != 1 || !bytes.Equal(p.Data, png) {
		t.Fatalf("got %+v", p)
	}

	if _, err := FrontCover(raw); err == nil {
		t.Fatal("accepted a non-FLAC file")
	}
}

func TestDuration(t *testing.T) {
	if _, err := exec.LookPath("flac"); err != nil {
		t.Skip("flac not installed")
	}
	dir := t.TempDir()
	raw := filepath.Join(dir, "a.raw")
	// 2.5 seconds of 16-bit stereo at 44.1 kHz.
	if err := os.WriteFile(raw, make([]byte, 44100*2*2*5/2), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "a.flac")
	if out, err := exec.Command("flac", "-s", "--force-raw-format", "--endian=little", "--sign=signed", "--channels=2", "--bps=16", "--sample-rate=44100", "-o", file, raw).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	d, err := Duration(file)
	if err != nil || d != 2500*time.Millisecond {
		t.Fatalf("got %v %v", d, err)
	}
}
