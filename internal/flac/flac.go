// Package flac verifies FLAC files with the flac CLI.
package flac

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

type Tester struct {
	Bin string
}

// Test decodes the whole file and checks its structure and MD5 signature.
// Warnings count as failures.
func (t Tester) Test(ctx context.Context, file string) error {
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, t.Bin, "--test", "--silent", "--warnings-as-errors", "--", file)
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("flac --test: %w: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}
