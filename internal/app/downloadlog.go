package app

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// DownloadLogName is the file a download's report is saved as, next to its
// tracks, like the rip log of a CD: what godeez did, how every file passed
// flac --test, and what taki did afterwards. The library accepts it as an
// extra file, and a move takes it along.
const DownloadLogName = "download.log"

// ansiEscape matches terminal control sequences, such as colors.
var ansiEscape = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

// cleanOutput makes command output fit to keep: the ARL is replaced, should
// it ever appear, terminal colors are dropped, and of a line redrawn with
// carriage returns, as progress bars are, only the final state is kept.
func cleanOutput(output, arl string) string {
	if arl != "" {
		output = strings.ReplaceAll(output, arl, "[ARL]")
	}
	output = ansiEscape.ReplaceAllString(output, "")
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	for i, l := range lines {
		if j := strings.LastIndex(strings.TrimRight(l, "\r"), "\r"); j >= 0 {
			l = l[j+1:]
		}
		lines[i] = strings.TrimRight(l, " \r")
	}
	return strings.Join(lines, "\n")
}

// downloadLog is the report of a download as saved in its album folder.
func downloadLog(albumID string, opts DownloadOptions, started, finished time.Time, output string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "taki download report\n\n")
	fmt.Fprintf(&b, "Album:    https://www.deezer.com/album/%s\n", albumID)
	var extras []string
	if opts.Genre {
		extras = append(extras, "genre")
	}
	if opts.BPM {
		extras = append(extras, "BPM and key")
	}
	if len(extras) > 0 {
		fmt.Fprintf(&b, "Tagged:   %s by godeez\n", strings.Join(extras, ", "))
	}
	fmt.Fprintf(&b, "Started:  %s\n", started.Local().Format(time.RFC3339))
	fmt.Fprintf(&b, "Finished: %s\n\n", finished.Local().Format(time.RFC3339))
	fmt.Fprintf(&b, "=== godeez ===\n%s\n", strings.TrimSpace(output))
	return b.String()
}

// saveDownloadLog writes the report into the album folder dir of the
// download directory, replacing the one of an earlier download.
func (a *App) saveDownloadLog(dir, text string) error {
	folder := a.library.Path(dir)
	// Hidden, so the folder checks ignore it if it is left behind.
	tmp := filepath.Join(folder, "."+DownloadLogName+".taki-tmp")
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(folder, DownloadLogName)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
