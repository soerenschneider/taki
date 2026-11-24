package metaflac

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/soerenschneider/taki/internal/flactest"
)

func TestAddReplayGain(t *testing.T) {
	bin, err := exec.LookPath("metaflac")
	if err != nil {
		t.Skip("metaflac not installed")
	}
	tagger := Tagger{Bin: bin}
	dir := t.TempDir()
	quiet, loud := filepath.Join(dir, "1.flac"), filepath.Join(dir, "2.flac")
	flactest.Write(t, quiet, 44100, 0.2)
	flactest.Write(t, loud, 44100, 0.6)
	ctx := context.Background()
	if err := tagger.AddReplayGain(ctx, []string{quiet, loud}); err != nil {
		t.Fatal(err)
	}
	q, err := tagger.Tags(ctx, quiet)
	if err != nil {
		t.Fatal(err)
	}
	l, err := tagger.Tags(ctx, loud)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"REPLAYGAIN_TRACK_GAIN", "REPLAYGAIN_TRACK_PEAK", "REPLAYGAIN_ALBUM_GAIN", "REPLAYGAIN_ALBUM_PEAK"} {
		if len(q[tag]) != 1 || len(l[tag]) != 1 {
			t.Fatalf("%s: %v, %v", tag, q[tag], l[tag])
		}
	}
	// Each track has its own gain; the album's is the same on both.
	if q["REPLAYGAIN_TRACK_GAIN"][0] == l["REPLAYGAIN_TRACK_GAIN"][0] || q["REPLAYGAIN_ALBUM_GAIN"][0] != l["REPLAYGAIN_ALBUM_GAIN"][0] {
		t.Fatalf("track gains %v, %v; album gains %v, %v", q["REPLAYGAIN_TRACK_GAIN"], l["REPLAYGAIN_TRACK_GAIN"], q["REPLAYGAIN_ALBUM_GAIN"], l["REPLAYGAIN_ALBUM_GAIN"])
	}

	// Files of different sample rates are no album to metaflac.
	odd := filepath.Join(dir, "3.flac")
	flactest.Write(t, odd, 48000, 0.2)
	if err := tagger.AddReplayGain(ctx, []string{quiet, odd}); err == nil {
		t.Fatal("ReplayGain across sample rates")
	}
}
