package cmd

import (
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/portuber/portato/internal/forward"
	"github.com/portuber/portato/internal/health"
)

var statusCmd = &cobra.Command{
	Use:   "status <name>",
	Short: "Print a tuber's state; the verdict is the exit code",
	Long: `Print one tuber's current state (and its error text) and answer
"is this tunnel healthy?" in the exit code, for scripts, CI and systemd
units (ExecStartPost, ExecStartPre).

Exit codes:
  0 connected
  1 error
  2 off
  3 connecting or reconnecting
  4 unknown tuber
  5 daemon unreachable

The same table applies to portato wait. The codes are CLI stability
surface: the table is contract, documented in docs/SPEC.md section 3
("CLI exit codes").`,
	Args:          cobra.ExactArgs(1),
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          statusRunE,
}

func statusRunE(cmd *cobra.Command, args []string) error {
	c, ok := requireDaemon(cmd)
	if !ok {
		return exitErr(ExitDaemonDown, errDaemonDown)
	}
	st, err := health.Find(c, args[0])
	if err != nil {
		var unknown *health.UnknownTuber
		if errors.As(err, &unknown) {
			return exitErr(ExitUnknown, err)
		}
		// requireDaemon passed, so a List failure means the daemon stopped
		// answering: unreachable - the same verdict wait gives.
		return exitErr(ExitDaemonDown, fmt.Errorf("status: %w", err))
	}
	printStatusLine(cmd.OutOrStdout(), st)
	if code := stateExitCode(st.State); code != ExitConnected {
		return exitErr(code, nil)
	}
	return nil
}

// stateExitCode maps a tuber state onto the verdict table shared by
// status and wait. Connected is 0, i.e. a plain nil return.
func stateExitCode(s forward.State) int {
	switch s {
	case forward.Connected:
		return ExitConnected
	case forward.Error:
		return ExitStateError
	case forward.Off:
		return ExitOff
	default: // Connecting, Reconnecting
		return ExitConnecting
	}
}

// printStatusLine writes the human line: "name: state", with the error tail
// when there is one. Scripts read the exit code; people read this line.
func printStatusLine(out io.Writer, st forward.Status) {
	line := st.Name + ": " + st.State.String()
	if st.Error != "" {
		line += " " + st.Error
	}
	fmt.Fprintln(out, line)
}
