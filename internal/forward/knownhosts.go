package forward

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// maxKnownHostsLineLen is the longest line knownhosts.New can read before its
// bufio.Scanner gives up with "token too long" — an error without a line
// number, which the recovery path below cannot attribute to a line. Lines
// past it are skipped up front; real known_hosts entries never come close.
const maxKnownHostsLineLen = bufio.MaxScanTokenSize - 2

// warnedKnownHostsLines deduplicates malformed-line warnings per process: the
// loader runs on every dial, so a restarting tuber would otherwise repeat the
// same complaint on each attempt.
var warnedKnownHostsLines sync.Map

// loadKnownHosts builds the host-key callback from the known_hosts file the
// same way knownhosts.New does, except that a file with no valid entries
// still loads as an empty database instead of failing every tunnel: every
// host is then unknown, and TOFU can offer to re-add it. x/crypto skips
// malformed lines on its own, as OpenSSH does, and stays silent about them;
// a file with no valid entries left reports its first broken line, which
// becomes one warning here. Lines past the bufio.Scanner limit are x/crypto's
// blind spot ("token too long" carries no line number), so the file is
// retried from a temp copy with those lines emptied out, line numbers
// preserved, and each of them gets a warning. Unreadable files and
// unexpected failures stay fatal, as before.
func loadKnownHosts(hosts string, log *slog.Logger) (ssh.HostKeyCallback, error) {
	base, err := knownhosts.New(hosts)
	if err == nil {
		return base, nil
	}
	fatal := fmt.Errorf("load known_hosts %s: %w", hosts, err)

	if num, reason, ok := parseKnownHostsNoValidEntries(err, hosts); ok {
		warnMalformedKnownHostsLine(log, hosts, num, reason)
		return knownhosts.New()
	}

	data, err := os.ReadFile(hosts)
	if err != nil {
		return nil, fatal
	}
	lines := strings.Split(string(data), "\n")

	tmp, err := os.CreateTemp("", "portato-knownhosts-*")
	if err != nil {
		return nil, fatal
	}
	path := tmp.Name()
	tmp.Close()
	defer os.Remove(path)

	skip := make([]bool, len(lines))
	for i, line := range lines {
		if len(line) > maxKnownHostsLineLen {
			skip[i] = true
			warnMalformedKnownHostsLine(log, hosts, i+1, errors.New("line too long"))
		}
	}

	if err := writeSanitizedKnownHosts(path, lines, skip); err != nil {
		return nil, fatal
	}
	base, err = knownhosts.New(path)
	if err == nil {
		return base, nil
	}
	if num, reason, ok := parseKnownHostsNoValidEntries(err, path); ok {
		warnMalformedKnownHostsLine(log, hosts, num, reason)
		return knownhosts.New()
	}
	return nil, fatal
}

// writeSanitizedKnownHosts writes lines to path with the flagged ones emptied
// out: knownhosts.New skips blank lines, while the line count — and therefore
// the numbering reported back in errors — stays identical to the original.
// (A skipped line cannot be "# "-commented instead: a line past the scanner
// limit trips bufio.Scanner before the comment is even seen.)
func writeSanitizedKnownHosts(path string, lines []string, skip []bool) error {
	var buf bytes.Buffer
	for i, line := range lines {
		if !skip[i] {
			buf.WriteString(line)
		}
		buf.WriteByte('\n')
	}
	return os.WriteFile(path, buf.Bytes(), 0o600)
}

// parseKnownHostsNoValidEntries extracts the line number and the inner error
// from a whole-file knownhosts failure, whose shape is
// "knownhosts: <file>: no valid entries, line N: <err>". Any other error
// shape reports false, telling the caller the failure is not the
// no-valid-entries case it can turn into an empty database.
func parseKnownHostsNoValidEntries(err error, path string) (int, error, bool) {
	prefix := "knownhosts: " + path + ": no valid entries, line "
	msg := err.Error()
	if !strings.HasPrefix(msg, prefix) {
		return 0, nil, false
	}
	rest := msg[len(prefix):]
	sep := strings.IndexByte(rest, ':')
	if sep < 0 {
		return 0, nil, false
	}
	num, convErr := strconv.Atoi(rest[:sep])
	if convErr != nil || num < 1 {
		return 0, nil, false
	}
	return num, errors.New(strings.TrimSpace(rest[sep+1:])), true
}

// warnMalformedKnownHostsLine logs one warning per file line per process.
func warnMalformedKnownHostsLine(log *slog.Logger, hosts string, line int, reason error) {
	key := hosts + ":" + strconv.Itoa(line)
	if _, dup := warnedKnownHostsLines.LoadOrStore(key, struct{}{}); dup {
		return
	}
	log.Warn("known_hosts: skipping malformed line", "file", hosts, "line", line, "err", reason)
}
