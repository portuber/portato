package main

import (
	"os"

	"github.com/portuber/portato/internal/cmd"
)

// main dispatches to run, which is platform-specific: on Windows it detects a
// Service Control Manager launch before cobra runs (run_windows.go); elsewhere
// it runs the cobra tree directly (run_other.go). A failure exits with the
// Phase-54 verdict code when the error carries one (status/wait/update
// check), 1 otherwise.
func main() {
	if err := run(); err != nil {
		os.Exit(cmd.ExitCode(err))
	}
}
