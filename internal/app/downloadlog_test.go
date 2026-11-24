package app

import (
	"strings"
	"testing"
	"time"
)

func TestCleanOutput(t *testing.T) {
	arl := strings.Repeat("ab", 40)
	out := "\x1b[32mDownloading\x1b[0m album\n" +
		"track 1  10%\r track 1  60%\r track 1 100%\n" +
		"using ARL " + arl + "\r\n" +
		"Downloaded:     12   \n"
	want := "Downloading album\n track 1 100%\nusing ARL [ARL]\nDownloaded:     12\n"
	if got := cleanOutput(out, arl); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
	if got := cleanOutput("no secrets", ""); got != "no secrets" {
		t.Errorf("without an ARL: %q", got)
	}
}

func TestDownloadLog(t *testing.T) {
	start := time.Date(2026, 10, 21, 20, 0, 0, 0, time.UTC)
	got := downloadLog("302127", DownloadOptions{Genre: true}, start, start.Add(time.Minute), "Downloaded: 12\n\n=== Verification ===\nall 12 FLAC files passed\n")
	for _, want := range []string{
		"Album:    https://www.deezer.com/album/302127\n",
		"Tagged:   genre by godeez\n",
		"=== godeez ===\nDownloaded: 12\n\n=== Verification ===\nall 12 FLAC files passed\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in\n%s", want, got)
		}
	}
	if strings.Contains(downloadLog("1", DownloadOptions{}, start, start, ""), "Tagged:") {
		t.Error("a download without extras names some")
	}
}
