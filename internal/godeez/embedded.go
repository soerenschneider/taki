package godeez

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/mathismqn/godeez/cmd"
)

// Subcommand is the hidden first argument that makes taki run its built-in
// godeez, as in `taki godeez download album …`. The Runner starts taki
// itself this way unless it is given a godeez binary.
const Subcommand = "godeez"

// Main runs the built-in godeez with args, as godeez's own main does, and
// returns the exit code.
func Main(args []string) int {
	// godeez update would replace the running executable, which is taki.
	if len(args) > 0 && args[0] == "update" {
		fmt.Fprintln(os.Stderr, "godeez update is not available in taki; update taki instead")
		return 1
	}
	// The notice would tell users to run godeez update.
	if err := os.Setenv("GODEEZ_NO_UPDATE_CHECK", "1"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// cobra reads its arguments from os.Args.
	os.Args = append([]string{"godeez"}, args...)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	// cobra has already reported the error.
	if err := cmd.Execute(ctx); err != nil {
		return 1
	}
	return 0
}
