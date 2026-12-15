package app

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/soerenschneider/taki/internal/library"
)

// Enough of each format for http.DetectContentType.
var (
	jpegData = []byte("\xff\xd8\xff\xe0 a jpeg")
	pngData  = []byte("\x89PNG\r\n\x1a\n a png")
)

// writeFLAC writes the metadata of a FLAC file: an empty STREAMINFO and,
// unless picture is nil, a front cover. FrontCover reads nothing more.
func writeFLAC(t *testing.T, path string, picture []byte) {
	t.Helper()
	writeTaggedFLAC(t, path, nil, picture)
}

// writeTaggedFLAC is writeFLAC with tags, unless tags is nil.
func writeTaggedFLAC(t *testing.T, path string, tags map[string]string, picture []byte) {
	t.Helper()
	block := func(last bool, typ byte, body []byte) []byte {
		hdr := []byte{typ, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}
		if last {
			hdr[0] |= 0x80
		}
		return append(hdr, body...)
	}
	data := append([]byte("fLaC"), block(tags == nil && picture == nil, 0, make([]byte, 34))...)
	if tags != nil {
		le := func(b []byte, s string) []byte {
			return append(binary.LittleEndian.AppendUint32(b, uint32(len(s))), s...)
		}
		comments := binary.LittleEndian.AppendUint32(le(nil, "test"), uint32(len(tags)))
		for k, v := range tags {
			comments = le(comments, k+"="+v)
		}
		data = append(data, block(picture == nil, 4, comments)...)
	}
	if picture != nil {
		u32 := func(b []byte, v int) []byte { return binary.BigEndian.AppendUint32(b, uint32(v)) }
		var pic []byte
		pic = u32(pic, 3) // front cover
		pic = u32(pic, len("image/jpeg"))
		pic = append(pic, "image/jpeg"...)
		pic = u32(pic, 0)                              // description
		pic = u32(u32(u32(u32(pic, 600), 600), 24), 0) // a size the check accepts
		pic = u32(pic, len(picture))
		pic = append(pic, picture...)
		data = append(data, block(true, 6, pic)...)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func coverApp(t *testing.T) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	lib, err := library.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "A"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &App{library: lib}, filepath.Join(dir, "A")
}

func TestSaveUniformCover(t *testing.T) {
	a, folder := coverApp(t)
	writeFLAC(t, filepath.Join(folder, "01.flac"), jpegData)
	writeFLAC(t, filepath.Join(folder, "02.flac"), jpegData)

	name, changed, err := a.saveUniformCover("A")
	if err != nil || name != "cover.jpg" || !changed {
		t.Fatalf("got %q %v %v", name, changed, err)
	}
	if got, _ := os.ReadFile(filepath.Join(folder, "cover.jpg")); string(got) != string(jpegData) {
		t.Fatalf("cover.jpg holds %q", got)
	}
	if _, changed, _ := a.saveUniformCover("A"); changed {
		t.Error("an identical cover file was rewritten")
	}

	// The folder checks after a download and before a move ignore it.
	if _, other, err := a.library.Contents("A"); err != nil || len(other) != 0 {
		t.Fatalf("cover file counted as a stray file: %v %v", other, err)
	}

	// A different cover on one track: nothing is saved, the old file stays.
	writeFLAC(t, filepath.Join(folder, "02.flac"), pngData)
	if name, _, err := a.saveUniformCover("A"); err != nil || name != "" {
		t.Fatalf("got %q %v", name, err)
	}
	// A missing cover on one track: likewise.
	writeFLAC(t, filepath.Join(folder, "02.flac"), nil)
	if name, _, err := a.saveUniformCover("A"); err != nil || name != "" {
		t.Fatalf("got %q %v", name, err)
	}
}

func TestSaveCoverFileReplacesOtherType(t *testing.T) {
	a, folder := coverApp(t)
	if name, _, err := a.saveCoverFile("A", jpegData); err != nil || name != "cover.jpg" {
		t.Fatalf("got %q %v", name, err)
	}
	if name, changed, err := a.saveCoverFile("A", pngData); err != nil || name != "cover.png" || !changed {
		t.Fatalf("got %q %v %v", name, changed, err)
	}
	if _, err := os.Stat(filepath.Join(folder, "cover.jpg")); !os.IsNotExist(err) {
		t.Fatal("cover.jpg left next to cover.png")
	}
	if name, _, err := a.saveCoverFile("A", []byte("GIF89a")); err != nil || name != "" {
		t.Fatalf("saved an image that is neither JPEG nor PNG: %q %v", name, err)
	}
}

func TestAlbumCoverID(t *testing.T) {
	a, folder := coverApp(t)
	if err := a.library.Record("1", "A"); err != nil {
		t.Fatal(err)
	}
	writeFLAC(t, filepath.Join(folder, "01.flac"), pngData)
	writeFLAC(t, filepath.Join(folder, "02.flac"), jpegData)
	writeFLAC(t, filepath.Join(folder, "03.flac"), jpegData)
	writeFLAC(t, filepath.Join(folder, "04.flac"), nil)

	// The cover most tracks carry, though another comes first.
	if id, err := a.AlbumCoverID("1"); err != nil || id != coverID(jpegData) {
		t.Fatalf("got %q %v, want the JPEG's", id, err)
	}
	// It names an image CoverImage serves.
	if _, data, err := a.CoverImage(context.Background(), "1", coverID(jpegData)); err != nil || string(data) != string(jpegData) {
		t.Fatalf("got %q %v", data, err)
	}

	for _, f := range []string{"01.flac", "02.flac", "03.flac"} {
		writeFLAC(t, filepath.Join(folder, f), nil)
	}
	if id, err := a.AlbumCoverID("1"); err != nil || id != "" {
		t.Fatalf("got %q %v for an album without covers", id, err)
	}
}
