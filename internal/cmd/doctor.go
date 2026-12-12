package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/portuber/portato/internal/config"
	"github.com/portuber/portato/internal/daemon"
	"github.com/portuber/portato/internal/doctor"
	routelog "github.com/portuber/portato/internal/log"
)

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Diagnose the Portato setup (config, keys, agent, daemon)",
	Long: `Diagnose the local Portato setup: config validity, identity keys and
ssh-agent, known_hosts, daemon reachability over the local IPC socket (or named
pipe on Windows) and its owner-only permissions, the autostart entry (launchd
plist / systemd unit / Windows Run key), and (Linux) lingering. Prints a line
per check and exits non-zero on any failure.

Pass --probe to additionally dial each configured tuber's server over SSH and
classify the server-side sshd gate (AllowTcpForwarding no / the GatewayPorts
caveat for non-loopback -R / connectivity / auth). The default doctor makes no
SSH connections; --probe is opt-in because it really connects to every host.

Pass --json to emit the findings as one JSON document instead of the text
lines: {"version","commit","built","findings":[{"check","status","detail"}],
"failed":N} with status one of ok|info|fail. The exit code is unchanged:
non-zero on any failed check.`,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          doctorRunE,
}

// doctorProbeEnabled is set by the opt-in --probe flag (Phase 41): when true,
// doctor also runs the forwarding probe, which dials each configured tuber's
// server and classifies whether SSH forwarding is permitted there.
var doctorProbeEnabled bool

// doctorJSON is set by --json (Phase 54): the findings corpus renders as one
// JSON document instead of the text lines.
var doctorJSON bool

func init() {
	doctorCmd.Flags().BoolVar(&doctorProbeEnabled, "probe", false, "also dial each tuber's server over SSH to classify the server-side sshd gate (AllowTcpForwarding no / GatewayPorts caveat / connectivity / auth)")
	doctorCmd.Flags().BoolVar(&doctorJSON, "json", false, "emit the findings as one JSON document (machine-readable)")
}

// Overridable seams so tests can drive the daemon/wedged check without a real
// daemon, marker, PID or `ps` invocation. They are wired into doctor.Options;
// the corpus itself lives in internal/doctor (reachable by the Phase 63 MCP
// doctor tool, which cannot import this package).
var (
	doctorResolveSocket    = daemon.ResolveSocket
	doctorDiscoveryPath    = daemon.DiscoveryPath
	doctorPidAlive         = daemon.PidAlive
	doctorProcessIsPortato = doctor.ProcessIsPortato
)

// lookPath resolves a binary on PATH (exec.LookPath by default); a seam so
// tests can fake it without depending on the host's PATH.
var lookPath = exec.LookPath

// autostartArtefact returns the autostart definition path for the current OS
// (launchd plist on macOS, systemd --user unit on Linux), or "" where autostart
// is unsupported. Overridable in tests.
var autostartArtefact = doctor.DefaultAutostartArtefact

// logStatePaths returns the candidate log paths doctor inspects (the daemon
// log first, then the standalone one). It is a variable so tests can point it
// at a temp dir without depending on the real XDG state home.
var logStatePaths = func() []string {
	return []string{routelog.DaemonPath(), routelog.DefaultPath()}
}

// doctorExecutable resolves the running binary path for the update-channel
// hint; a seam so tests can fake a managed install path.
var doctorExecutable = os.Executable

func doctorRunE(cmd *cobra.Command, _ []string) error {
	out := cmd.OutOrStdout()
	stream := io.Writer(out)
	if doctorJSON {
		stream = io.Discard
	} else {
		fmt.Fprintf(out, "portato %s (commit %s, built %s)\n\n", version, commit, date)
	}

	cfgPath := cfgFile
	if cfgPath == "" {
		cfgPath = config.DefaultPath()
	}
	rep := doctor.Run(doctor.Options{
		ConfigPath:        cfgPath,
		Version:           version,
		Probe:             doctorProbeEnabled,
		Out:               stream,
		ResolveSocket:     doctorResolveSocket,
		DiscoveryPath:     doctorDiscoveryPath,
		PidAlive:          doctorPidAlive,
		ProcessIsPortato:  doctorProcessIsPortato,
		AutostartArtefact: autostartArtefact,
		LookPath:          lookPath,
		Executable:        doctorExecutable,
		LogStatePaths:     logStatePaths,
	})

	if doctorJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doctorJSONReport{
			Version:  version,
			Commit:   commit,
			Built:    date,
			Findings: rep.Findings,
			Failed:   rep.Failed,
		}); err != nil {
			return fmt.Errorf("doctor: encode json: %w", err)
		}
	}
	if rep.ConfigErr != nil {
		return errors.New("doctor: config check failed")
	}
	if rep.Failed > 0 {
		return fmt.Errorf("doctor: %d check(s) failed", rep.Failed)
	}

	// Phase-49 one-time consent ask: doctor is one of the interactive
	// surfaces (install and the standalone launcher are the others). Only
	// after every check passed — never mid-diagnosis — and only when the
	// question is still pending; scriptability is preserved (non-TTY is
	// silent, the exit code is unaffected). --json is a machine surface and
	// never asks: an interactive question would corrupt the document.
	if !doctorJSON {
		maybeAskConsentTTY(cfgPath)
	}
	return nil
}

// doctorJSONReport is the --json envelope: the binary identity plus the
// findings corpus and the failure count.
type doctorJSONReport struct {
	Version  string           `json:"version"`
	Commit   string           `json:"commit"`
	Built    string           `json:"built"`
	Findings []doctor.Finding `json:"findings"`
	Failed   int              `json:"failed"`
}

// fileExists is the cmd-side stat helper (the logs command shares it; the
// doctor corpus keeps its own copy in internal/doctor).
func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
