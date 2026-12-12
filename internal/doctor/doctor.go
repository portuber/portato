// Package doctor runs the local Portato setup diagnostics: config validity,
// identity keys and ssh-agent, known_hosts, daemon reachability and IPC
// socket permissions, autostart, logs, the update-check state, and (opt-in)
// the server-side forwarding probe. It collects structured Findings so the
// CLI can render text (the classic `portato doctor`) or JSON (Phase 54
// `doctor --json`), and so the Phase 63 MCP doctor tool can return the same
// findings — which is why the corpus lives outside internal/cmd: cmd imports
// the MCP server package, so the MCP server can never import cmd.
package doctor

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/adrg/xdg"

	"github.com/portuber/portato/internal/client"
	"github.com/portuber/portato/internal/config"
	"github.com/portuber/portato/internal/daemon"
	"github.com/portuber/portato/internal/daemon/transport"
	"github.com/portuber/portato/internal/forward"
	routelog "github.com/portuber/portato/internal/log"
	"github.com/portuber/portato/internal/service"
	"github.com/portuber/portato/internal/update"
)

// doctorProbeTimeout caps the daemon health probe.
const doctorProbeTimeout = 500 * time.Millisecond

// Status classifies a Finding: ok (check passed), info (informational, not a
// failure) or fail (a failed check).
type Status string

const (
	OK   Status = "ok"
	Info Status = "info"
	Fail Status = "fail"
)

// Glyph renders the text-mode prefix of the status: the check marks of the
// classic doctor output.
func (s Status) Glyph() string {
	switch s {
	case OK:
		return "✓"
	case Info:
		return "·"
	default:
		return "✗"
	}
}

// Finding is one check result. The JSON tags shape `doctor --json` (Phase 54)
// and the Phase 63 MCP doctor tool.
type Finding struct {
	Check  string `json:"check"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
}

// Report is the full doctor result.
type Report struct {
	Findings []Finding
	Failed   int
	// ConfigErr is set when the config itself failed to load: the corpus
	// stops after the config check because every remaining check keys off
	// the config.
	ConfigErr error
}

// Options carries the inputs and overridable seams of the check corpus. Nil
// func fields fall back to the production defaults; the CLI replaces them
// with its own test seams, and tests replace them directly.
type Options struct {
	ConfigPath string
	Version    string
	Probe      bool
	// Out streams the human text lines as the checks run. Pass io.Discard
	// when only the Report matters (the --json CLI mode).
	Out io.Writer

	ResolveSocket     func() (string, error)
	DiscoveryPath     func() (string, error)
	PidAlive          func(int) bool
	ProcessIsPortato  func(int) bool
	AutostartArtefact func() string
	LookPath          func(string) (string, error)
	Executable        func() (string, error)
	LogStatePaths     func() []string
}

func (o *Options) fillDefaults() {
	if o.Out == nil {
		o.Out = io.Discard
	}
	if o.ResolveSocket == nil {
		o.ResolveSocket = daemon.ResolveSocket
	}
	if o.DiscoveryPath == nil {
		o.DiscoveryPath = daemon.DiscoveryPath
	}
	if o.PidAlive == nil {
		o.PidAlive = daemon.PidAlive
	}
	if o.ProcessIsPortato == nil {
		o.ProcessIsPortato = ProcessIsPortato
	}
	if o.AutostartArtefact == nil {
		o.AutostartArtefact = DefaultAutostartArtefact
	}
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	if o.Executable == nil {
		o.Executable = os.Executable
	}
	if o.LogStatePaths == nil {
		o.LogStatePaths = defaultLogStatePaths
	}
}

// Run executes the full check corpus, streaming the text lines to Out as
// each check completes (the classic doctor output) and returning the
// structured findings. The check order is stable: config, config dir,
// known_hosts, ssh-agent, identities, logs, update, daemon, binary,
// autostart, (linux) lingering, (opt-in) forwarding probe.
func Run(o Options) Report {
	o.fillDefaults()
	d := &collector{out: o.Out}

	// 1. Config file exists and loads.
	cfg, err := config.Load(o.ConfigPath)
	if err != nil {
		d.fail("config", "%s: %v", o.ConfigPath, err)
		// Without a config the remaining checks have nothing to key off; stop.
		d.summary()
		return d.report(err)
	}
	d.ok("config", "%s", o.ConfigPath)

	// 2. The config directory must be writable (tubers/config are persisted
	// there; a read-only mount would break enable/disable and reload).
	checkConfigDir(d, o.ConfigPath)

	// 3. known_hosts (auto-created on first connect, so absent is only a hint).
	checkKnownHosts(d, cfg)

	// 4. ssh-agent: if SSH_AUTH_SOCK points at a reachable socket, good; if it
	// is set but unreachable, that is a failure; if unset, only a hint.
	checkSSHAgent(d)

	// 5. Each tuber's resolved identity file (when one is configured).
	checkIdentities(d, cfg)

	// 6. Log file + rotation.
	checkLogs(d, &o)

	// 6b. Update checker state (Phase 49): consent + cached verdict.
	checkUpdate(d, &o, cfg)

	// 7. Daemon reachability + 8. IPC socket permissions.
	checkDaemon(d, &o)

	// 9. The binary should be on PATH so autostart can launch `portato daemon`.
	checkBinary(d, &o)

	// 10. Autostart definition (launchd plist on macOS, systemd --user unit on
	// Linux); absent is informational — autostart is optional.
	checkAutostart(d, &o)

	// 11. Linux: lingering must be enabled for the daemon to survive logout.
	if runtime.GOOS == "linux" {
		checkLinger(d)
	}

	// 12. (opt-in, --probe) server-side forwarding permission per tuber.
	if o.Probe {
		checkForwarding(d, cfg)
	}

	d.summary()
	return d.report(nil)
}

// collector records each check as a Finding and streams the text line.
type collector struct {
	out      io.Writer
	findings []Finding
	failed   int
}

func (d *collector) record(status Status, name, format string, args ...any) {
	detail := fmt.Sprintf(format, args...)
	if status == Fail {
		d.failed++
	}
	d.findings = append(d.findings, Finding{Check: name, Status: status, Detail: detail})
	fmt.Fprintf(d.out, "%s %-12s %s\n", status.Glyph(), name, detail)
}

func (d *collector) ok(name, format string, args ...any)   { d.record(OK, name, format, args...) }
func (d *collector) info(name, format string, args ...any) { d.record(Info, name, format, args...) }
func (d *collector) fail(name, format string, args ...any) { d.record(Fail, name, format, args...) }

func (d *collector) summary() {
	verb := "checks passed"
	if d.failed > 0 {
		verb = fmt.Sprintf("%d check(s) failed", d.failed)
	}
	fmt.Fprintf(d.out, "\n%s\n", verb)
}

func (d *collector) report(cfgErr error) Report {
	return Report{Findings: d.findings, Failed: d.failed, ConfigErr: cfgErr}
}

// checkUpdate reports the update-checker state (Phase 49): consent plus the
// cached verdict. Informational in every state — update checks are optional;
// a pending question is not a failure.
func checkUpdate(d *collector, o *Options, cfg *config.Config) {
	// Phase 50: the install channel rides along — it tells the user how an
	// update would arrive (apply defers to the package manager, doctor says
	// so up front).
	channel := ""
	if exe, err := o.Executable(); err == nil {
		if ci := update.DetectChannel(exe); ci.Managed {
			channel = fmt.Sprintf(" · %s install (`apply` defers to: %s)", ci.Channel, ci.Upgrade)
		}
	}
	switch {
	case cfg.Defaults.UpdateCheck != nil && *cfg.Defaults.UpdateCheck:
		cache, _ := update.LoadCache()
		age := formatCheckAge(time.Now(), cache.LastCheck)
		cur, curOK := update.ParseVersion(o.Version)
		latest, latestOK := update.ParseVersion(cache.Latest)
		switch {
		case cache.Latest == "":
			d.info("update", "checks on, no result yet%s", channel)
		case !latestOK || !curOK:
			d.info("update", "latest %s (checked %s)%s", cache.Latest, age, channel)
		case cur.Compare(latest) < 0:
			d.ok("update", "%s available (checked %s) — portato update check%s", latest, age, channel)
		default:
			d.ok("update", "up to date (checked %s)%s", age, channel)
		}
	case cfg.Defaults.UpdateCheck != nil:
		d.info("update", "checks off (portato update consent on)%s", channel)
	default:
		d.info("update", "not asked yet — portato update consent on|off%s", channel)
	}
}

// checkKnownHosts reports the resolved known_hosts file: auto-created on first
// connect, so absent is only a hint.
func checkKnownHosts(d *collector, cfg *config.Config) {
	hosts := cfg.Defaults.ResolvedKnownHosts()
	if fileExists(hosts) {
		d.ok("known_hosts", "%s", hosts)
	} else {
		d.info("known_hosts", "%s not found (created automatically on first connect)", hosts)
	}
}

// checkSSHAgent inspects SSH_AUTH_SOCK: if it points at a reachable socket,
// good; if set but unreachable, a failure; if unset, only a hint.
func checkSSHAgent(d *collector) {
	sock := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK"))
	if sock == "" {
		d.info("ssh-agent", "SSH_AUTH_SOCK unset (configure an identity key or start ssh-agent)")
		return
	}
	if isReachableSock(sock) {
		d.ok("ssh-agent", "%s", sock)
	} else {
		d.fail("ssh-agent", "SSH_AUTH_SOCK=%s is not reachable", sock)
	}
}

// checkIdentities verifies each tuber's resolved identity file, when one is
// configured.
func checkIdentities(d *collector, cfg *config.Config) {
	for _, t := range cfg.Tubers {
		id := t.ResolvedIdentity(cfg.Defaults)
		if id == "" {
			continue
		}
		if fileExists(id) {
			d.ok("identity", "%s (%s)", id, t.Name)
		} else {
			d.fail("identity", "%s not found (tuber %s)", id, t.Name)
		}
	}
}

// checkForwarding runs the opt-in (--probe) server-side forwarding diagnostic
// (Phase 41): for each configured tuber it dials the SSH host with key-only
// auth and classifies whether SSH forwarding is permitted there — chiefly
// detecting `AllowTcpForwarding no` (a direct-tcpip open rejected with
// ssh.Prohibited). The probe is non-interactive, so a passphrase-protected
// identity that is not in the agent surfaces as auth-unavailable/auth-failed
// and a password-auth account is reported rather than prompted. A non-loopback
// -R bind also prints the GatewayPorts caveat (not verifiable client-side).
func checkForwarding(d *collector, cfg *config.Config) {
	if len(cfg.Tubers) == 0 {
		d.info("forwarding", "no tubers configured")
		return
	}
	// Silent logger: the probe reuses the forward dial path, which logs TOFU
	// and identity-load warnings; the caller owns its own output formatting.
	probeLog := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, t := range cfg.Tubers {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		res := forward.ProbeForwarding(ctx, t, cfg.Defaults, probeLog)
		cancel()
		name := "forward " + t.Name
		switch res.Outcome {
		case forward.ProbeHealthy:
			d.ok(name, "%s", res.Detail)
		case forward.ProbeForwardingDenied:
			d.fail(name, "%s", res.Detail)
		default:
			d.info(name, "%s: %s", res.Outcome, res.Detail)
		}
	}
}

// checkLogs reports the log file + rotation. The daemon/standalone write a
// size-rotated file under the state home; report its path and the most recent
// rotation (evidenced by the newest archive's mtime — doctor is a separate
// process and cannot read the in-memory RotatingWriter state).
func checkLogs(d *collector, o *Options) {
	paths := o.LogStatePaths()
	logPath := paths[0]
	if !fileExists(logPath) {
		d.info("logs", "%s (created when the daemon or standalone runs)", logPath)
		return
	}
	if t, ok := lastRotation(paths...); ok {
		d.ok("logs", "%s (last rotated %s)", logPath, t.Format("2006-01-02 15:04:05"))
	} else {
		d.ok("logs", "%s (no rotation yet)", logPath)
	}
}

// checkDaemon probes daemon reachability (the daemon is optional, so absent is
// informational) and, when reachable, that the IPC socket is owner-only. When
// no socket answers but the marker records an alive portato PID, the daemon is
// wedged (alive, holding the flock + ports, but its socket file was reaped) —
// fail with the PID and the recovery hint instead of the benign "not running".
func checkDaemon(d *collector, o *Options) {
	socket, err := o.ResolveSocket()
	if err != nil || socket == "" {
		if mp, _ := o.DiscoveryPath(); mp != "" {
			if m, merr := daemon.ReadMarker(mp); merr == nil && m.PID > 0 &&
				o.PidAlive(m.PID) && o.ProcessIsPortato(m.PID) {
				d.fail("daemon", "wedged: pid %d alive but its socket is unreachable; run `portato stop`", m.PID)
				return
			}
		}
		d.info("daemon", "not running (start with `portato daemon` or `portato install`)")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), doctorProbeTimeout)
	herr := client.New(socket).HealthzCtx(ctx)
	cancel()
	if herr != nil {
		d.info("daemon", "not reachable at %s (start with `portato daemon` or `portato install`)", socket)
		return
	}
	d.ok("daemon", "reachable at %s", socket)
	checkSocketPerms(d, socket)
}

// checkSocketPerms verifies the IPC socket is owner-only (SPEC §6: 0600). On
// Windows the IPC transport is a named pipe, which has no filesystem mode; its
// security is the pipe security descriptor + the Phase 18 IPC bearer token, so
// the 0600 check is unix-only (a named pipe always stats as 0666, a false fail).
func checkSocketPerms(d *collector, socket string) {
	if runtime.GOOS == "windows" {
		return
	}
	info, statErr := os.Stat(socket)
	if statErr != nil {
		return
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		d.fail("socket perms", "%s mode %o, expected 0600", socket, perm)
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// isReachableSock reports whether the daemon IPC address can be opened (a
// unix-domain socket on darwin/linux, a named pipe on Windows).
func isReachableSock(path string) bool {
	c, err := transport.Default.Dial(context.Background(), path)
	if c != nil {
		_ = c.Close()
	}
	return err == nil
}

// defaultLogStatePaths returns the candidate log paths the logs check
// inspects (the daemon log first, then the standalone one).
func defaultLogStatePaths() []string {
	return []string{routelog.DaemonPath(), routelog.DefaultPath()}
}

// lastRotation reports the mtime of the most recent archive among the given log
// paths (path + ".1"), so the logs check can show when logs last rotated.
// Returns ok=false when no archive exists yet.
func lastRotation(paths ...string) (time.Time, bool) {
	for _, p := range paths {
		if info, err := os.Stat(p + ".1"); err == nil {
			return info.ModTime(), true
		}
	}
	return time.Time{}, false
}

// formatCheckAge renders how long ago the cache was last written ("2h ago",
// "never") for the update line.
func formatCheckAge(now, checked time.Time) string {
	if checked.IsZero() {
		return "never"
	}
	d := now.Sub(checked).Round(time.Minute)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
}

// checkLinger runs `loginctl show-user` and inspects the Linger property.
func checkLinger(d *collector) {
	user := os.Getenv("USER")
	if user == "" {
		user = "current user"
	}
	out, err := exec.Command("loginctl", "show-user", user).Output()
	if err != nil {
		d.info("lingering", "loginctl unavailable (%v)", err)
		return
	}
	if strings.Contains(string(out), "Linger=yes") {
		d.ok("lingering", "enabled for %s", user)
	} else {
		d.info("lingering", "not enabled (run: loginctl enable-linger %s) so the daemon survives logout", user)
	}
}

// DefaultAutostartArtefact returns the autostart definition path for the
// current OS (launchd plist on macOS, systemd --user unit on Linux), or ""
// where autostart is unsupported.
func DefaultAutostartArtefact() string {
	switch runtime.GOOS {
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		return filepath.Join(home, "Library", "LaunchAgents", service.DefaultLabel+".plist")
	case "linux":
		return filepath.Join(xdg.ConfigHome, "systemd", "user", "portato.service")
	case "windows":
		// Since Phase 47 the primary autostart is the SCM service record; the
		// HKCU Run-key is the --legacy-runkey fallback. autostartInstalled
		// checks both; this string is the display path for the SCM record.
		return `HKLM\SYSTEM\CurrentControlSet\Services\Portato`
	default:
		return ""
	}
}

// checkConfigDir verifies the directory holding the config file is writable
// (portato persists enable state and reloads config there).
func checkConfigDir(d *collector, cfgPath string) {
	dir := filepath.Dir(cfgPath)
	probe := filepath.Join(dir, ".doctor-probe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		d.fail("config dir", "%s not writable: %v", dir, err)
		return
	}
	_ = os.Remove(probe)
	d.ok("config dir", "%s (writable)", dir)
}

// checkBinary reports the running binary's path and whether `portato` is
// resolvable on PATH (autostart launches `portato daemon`).
func checkBinary(d *collector, o *Options) {
	exe, err := o.Executable()
	if err != nil {
		d.info("binary", "running path unknown (%v)", err)
		return
	}
	if lp, err := o.LookPath("portato"); err == nil {
		d.ok("binary", "%s (on PATH: %s)", exe, lp)
	} else {
		d.info("binary", "%s (not on PATH; install it so `portato install` can launch the daemon)", exe)
	}
}

// checkAutostart reports whether the autostart definition is installed.
func checkAutostart(d *collector, o *Options) {
	p := o.AutostartArtefact()
	if p == "" {
		return
	}
	if autostartInstalled(p) {
		d.ok("autostart", "%s", p)
	} else {
		d.info("autostart", "not installed (run `portato install`)")
	}
}
