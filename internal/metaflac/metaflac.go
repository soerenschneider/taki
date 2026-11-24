// Package metaflac edits Vorbis comments of FLAC files with the metaflac CLI.
package metaflac

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"
)

type Tagger struct {
	Bin string
}

// Tags returns the Vorbis comments of file, keyed by upper-case name. A tag
// may have several values, e.g. one GENRE per genre.
func (t Tagger) Tags(ctx context.Context, file string) (map[string][]string, error) {
	var out, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, t.Bin, "--export-tags-to=-", "--", file)
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("metaflac: %w: %s", err, strings.TrimSpace(stderr.String()))
	}

	tags := make(map[string][]string)
	var last string
	for line := range strings.Lines(out.String()) {
		line = strings.TrimSuffix(line, "\n")
		name, value, ok := strings.Cut(line, "=")
		if !ok && last != "" {
			// A value containing a newline continues on the next line.
			vals := tags[last]
			vals[len(vals)-1] += "\n" + line
			continue
		}
		last = strings.ToUpper(name)
		tags[last] = append(tags[last], value)
	}
	return tags, nil
}

// SetTags replaces each named tag on every file: existing values are removed
// and the new value is set. An empty value only removes the tag.
func (t Tagger) SetTags(ctx context.Context, files []string, tags map[string]string) error {
	names := make([]string, 0, len(tags))
	for name := range tags {
		names = append(names, name)
	}
	sort.Strings(names)

	// metaflac applies the operations in order, to every file.
	var args []string
	for _, name := range names {
		args = append(args, "--remove-tag="+name)
		if v := tags[name]; v != "" {
			args = append(args, "--set-tag="+name+"="+v)
		}
	}
	args = append(args, "--")
	args = append(args, files...)

	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, t.Bin, args...)
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("metaflac: %w: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

// AddReplayGain computes and writes the ReplayGain tags of an album's
// files: track gain and peak for each, and album gain and peak across all
// of them, so players can even out loudness. The files must share their
// sample rate, channels and bit depth.
func (t Tagger) AddReplayGain(ctx context.Context, files []string) error {
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, t.Bin, append([]string{"--add-replay-gain", "--"}, files...)...)
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("metaflac: %w: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

// SetCover replaces all pictures of every file with the image at path as the
// front cover. metaflac cannot remove pictures by type, so other pictures,
// such as a back cover, are removed too.
func (t Tagger) SetCover(ctx context.Context, files []string, path, mime string) error {
	// The picture specification is "|"-separated with the path last, so a
	// "|" in the path would be misread.
	if strings.Contains(path, "|") || strings.Contains(mime, "|") {
		return fmt.Errorf("metaflac: unusable picture path %q", path)
	}
	run := func(args ...string) error {
		var out bytes.Buffer
		cmd := exec.CommandContext(ctx, t.Bin, append(append(args, "--"), files...)...)
		cmd.Stdout = &out
		cmd.Stderr = &out
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("metaflac: %w: %s", err, strings.TrimSpace(out.String()))
		}
		return nil
	}
	if err := run("--remove", "--block-type=PICTURE"); err != nil {
		return err
	}
	return run("--import-picture-from=3|" + mime + "|||" + path)
}
