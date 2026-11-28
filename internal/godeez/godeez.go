// Package godeez runs the godeez CLI (https://github.com/mathismqn/godeez).
//
// godeez keeps its download logic in internal packages, so it cannot be used
// as a library; the CLI is its only interface. Its cmd package can be
// imported, though, so taki carries godeez and runs itself as godeez (see
// Main). A separate process keeps every download's HOME and environment
// apart and lets a job be cancelled by killing it.
package godeez

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Options are the optional flags of `godeez download`. Quality is not one of
// them: the Runner always downloads FLAC, strictly.
type Options struct {
	BPM   bool
	Genre bool
}

// Runner invokes godeez, built in or a binary, to download into a chosen
// directory.
//
// godeez always writes to $HOME/Music/GoDeez, so the Runner gives it a private
// HOME in which Music/GoDeez is a symlink to the download directory. That
// HOME also hides the system keyring on macOS, which is fine: the Runner
// always passes the ARL in DEEZER_ARL, and godeez never falls back to stored
// credentials when that is set.
type Runner struct {
	bin string
	// args come before godeez's own: the Subcommand for the built-in one.
	args      []string
	outputDir string
	home      string
}

// NewRunner prepares the private HOME under outputDir/.taki. godeez skips
// dot directories when it scans its library, so this does not show up there.
// An empty bin runs the godeez built into taki.
func NewRunner(bin, outputDir string) (*Runner, error) {
	var args []string
	if bin == "" {
		self, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("find taki binary for built-in godeez: %w", err)
		}
		bin, args = self, []string{Subcommand}
	}

	home := filepath.Join(outputDir, ".taki", "home")
	music := filepath.Join(home, "Music")
	if err := os.MkdirAll(music, 0o755); err != nil {
		return nil, fmt.Errorf("create godeez home: %w", err)
	}

	link := filepath.Join(music, "GoDeez")
	if target, err := os.Readlink(link); err != nil || target != outputDir {
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("replace godeez output link: %w", err)
		}
		if err := os.Symlink(outputDir, link); err != nil {
			return nil, fmt.Errorf("link godeez output dir: %w", err)
		}
	}

	return &Runner{bin: bin, args: args, outputDir: outputDir, home: home}, nil
}

// Result is the outcome of a godeez run.
type Result struct {
	// Output is the combined stdout and stderr.
	Output string
	// AlbumDir is the album's directory name inside the download directory.
	AlbumDir string
	// Counts from the godeez summary. godeez exits successfully even if
	// tracks fail, and counts tracks Deezer cannot serve as skipped, so the
	// caller has to check these.
	Downloaded, Skipped, Failed int
}

// DownloadAlbum downloads the album as FLAC into the download directory.
// With --strict, godeez fails a track rather than fall back to MP3.
func (r *Runner) DownloadAlbum(ctx context.Context, arl, albumID string, opts Options) (Result, error) {
	if arl == "" {
		return Result{}, errors.New("no Deezer ARL configured")
	}

	args := append(slices.Clone(r.args), "download", "album", "--quality", "flac", "--strict")
	if opts.BPM {
		args = append(args, "--bpm")
	}
	if opts.Genre {
		args = append(args, "--genre")
	}
	// "--" keeps an ID from ever being parsed as a flag.
	args = append(args, "--", albumID)

	cmd := exec.CommandContext(ctx, r.bin, args...)
	cmd.Env = append(environWithout("HOME", "DEEZER_ARL"),
		"HOME="+r.home, "DEEZER_ARL="+arl, "GODEEZ_NO_UPDATE_CHECK=1")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	err := cmd.Run()
	res := Result{Output: strings.TrimSpace(out.String())}
	if err == nil {
		err = r.parseSummary(&res)
	}
	res.Output = r.realPaths(res.Output)
	if err != nil {
		return res, fmt.Errorf("godeez download album %s: %w", albumID, err)
	}
	return res, nil
}

// realPaths replaces the paths godeez prints through the private HOME's
// Music/GoDeez link with the download directory they lead to.
func (r *Runner) realPaths(output string) string {
	return strings.ReplaceAll(output, filepath.Join(r.home, "Music", "GoDeez"), r.outputDir)
}

// parseSummary reads the summary godeez prints after an album run:
//
//	Downloaded:     12
//	Skipped:        0
//	Failed:         0
//	Files saved to: /home/x/Music/GoDeez/Artist - Title
//
// Every field is required, so a changed output format fails loudly instead
// of passing an unchecked download.
func (r *Runner) parseSummary(res *Result) error {
	fields := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(res.Output))
	for sc.Scan() {
		name, value, ok := strings.Cut(sc.Text(), ":")
		if ok {
			fields[strings.TrimSpace(name)] = strings.TrimSpace(value)
		}
	}

	for name, dst := range map[string]*int{"Downloaded": &res.Downloaded, "Skipped": &res.Skipped, "Failed": &res.Failed} {
		v, ok := fields[name]
		if !ok {
			return fmt.Errorf("%q missing from godeez summary", name)
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("godeez summary: %s: %w", name, err)
		}
		*dst = n
	}

	dir, ok := fields["Files saved to"]
	if !ok {
		return errors.New(`"Files saved to" missing from godeez summary`)
	}
	rel, err := filepath.Rel(filepath.Join(r.home, "Music", "GoDeez"), dir)
	if err != nil || !filepath.IsLocal(rel) || strings.ContainsRune(rel, filepath.Separator) {
		return fmt.Errorf("album saved outside the download dir: %s", dir)
	}
	res.AlbumDir = rel
	return nil
}

func environWithout(names ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(names, name) {
			env = append(env, kv)
		}
	}
	return env
}
