package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/portuber/portato/internal/health"
)

var waitTimeout time.Duration

var waitCmd = &cobra.Command{
	Use:   "wait <name>",
	Short: "Block until a tuber is connected (or --timeout); the verdict is the exit code",
	Long: `Block until the named tuber is connected, the timeout elapses or
the wait is interrupted, then report exactly what portato status would:
the state line and the same exit-code verdict. Built for CI and systemd
ExecStartPost: portato enable db && portato wait db.

Exit codes (the status table):
  0 connected
  1 error
  2 off
  3 connecting or reconnecting
  4 unknown tuber
  5 daemon unreachable

On a timeout the wait reports the state it last saw and exits with that
state's code, so "still connecting" and "error" stay distinguishable in a
script. --timeout 0 waits forever; Ctrl-C still interrupts: interrupted
before the daemon has answered once, the exit is 1 (no state seen yet);
after that, the last-seen state's code. The codes are CLI stability
surface: the table is contract, documented in
docs/SPEC.md section 3 ("CLI exit codes").`,
	Args:          cobra.ExactArgs(1),
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          waitRunE,
}

func init() {
	waitCmd.Flags().DurationVar(&waitTimeout, "timeout", 30*time.Second, "how long to wait for the connected state; 0 waits forever")
}

func waitRunE(cmd *cobra.Command, args []string) error {
	if waitTimeout < 0 {
		return fmt.Errorf("invalid --timeout %s (negative; 0 waits forever)", waitTimeout)
	}
	c, ok := requireDaemon(cmd)
	if !ok {
		return exitErr(ExitDaemonDown, errDaemonDown)
	}
	// A bare cobra command (unit tests) has no context yet; Execute wires
	// one for real runs.
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	res, err := health.WaitFor(ctx, c, args[0], waitTimeout)
	if err != nil {
		var unknown *health.UnknownTuber
		if errors.As(err, &unknown) {
			return exitErr(ExitUnknown, err)
		}
		// requireDaemon passed, so a List failure mid-wait means the daemon
		// stopped answering: unreachable.
		return exitErr(ExitDaemonDown, fmt.Errorf("wait: %w", err))
	}
	switch res.Outcome {
	case health.WaitTimeout:
		fmt.Fprintf(cmd.OutOrStdout(), "timed out after %s\n", waitTimeout)
	case health.WaitCanceled:
		fmt.Fprintln(cmd.OutOrStdout(), "interrupted")
	}
	if res.Status.Name == "" {
		// Interrupted before any poll answered; there is no state to report.
		return exitErr(ExitStateError, nil)
	}
	printStatusLine(cmd.OutOrStdout(), res.Status)
	if code := stateExitCode(res.Status.State); code != ExitConnected {
		return exitErr(code, nil)
	}
	return nil
}
