package mcp

import (
	"errors"
	"strings"
	"testing"

	"github.com/portuber/portato/internal/forward"
)

// The Phase 64 version warning: a registry bundle ships its own copy of the
// binary, which can be older or newer than the daemon it talks to, so every
// tool result carries a one-line warning while the two differ.

const mismatchWarnPrefix = "warning: this portato binary (1.10.0) and the daemon (1.8.0) are different releases"

func TestMCPVersionMismatchWarnsInEveryToolResult(t *testing.T) {
	fd := &fakeDaemon{
		statuses:      []forward.Status{{Name: "db", Type: "local", Local: "127.0.0.1:5432", Remote: "db:5432", State: forward.Connected}},
		daemonVersion: "1.8.0",
	}
	opts := Options{
		Version: "1.10.0",
		Dial:    func() (DaemonClient, error) { return fd, nil },
	}
	res := runSessionOpts(t, opts,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_tubers"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_tuber_logs","arguments":{"name":"nope"}}}`,
	)
	byID := indexByID(t, res)

	// Every tool result carries the warning, including the error result of
	// a call the daemon answered with "no such tuber".
	for _, id := range []int{2, 3} {
		call := byID[id]["result"].(map[string]any)
		content, ok := call["content"].([]any)
		if !ok || len(content) < 2 {
			t.Fatalf("id=%d: expected the warning plus the payload, got %v", id, call["content"])
		}
		first, ok := content[0].(map[string]any)
		if !ok || first["type"] != "text" || !strings.HasPrefix(first["text"].(string), mismatchWarnPrefix) {
			t.Errorf("id=%d: first content block = %v, want the version warning %q...", id, content[0], mismatchWarnPrefix)
		}
	}

	// The payload stays intact behind the warning: the structured content
	// carries the tubers, and only the text layer gains a block.
	structured, ok := byID[2]["result"].(map[string]any)["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("id=2: no structuredContent: %v", byID[2])
	}
	tubers, ok := structured["tubers"].([]any)
	if !ok || len(tubers) != 1 || tubers[0].(map[string]any)["name"] != "db" {
		t.Errorf("structuredContent tubers = %v, want the one tuber unchanged behind the warning", structured["tubers"])
	}

	// The daemon is consulted per tools/call, so the warning follows a
	// daemon that catches up mid-session instead of caching one answer.
	fd.daemonVersion = "1.10.0"
	res = runSessionOpts(t, opts,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tubers"}}`,
	)
	call := res[0]["result"].(map[string]any)
	for _, block := range call["content"].([]any) {
		text, _ := block.(map[string]any)["text"].(string)
		if strings.HasPrefix(text, "warning: this portato binary") {
			t.Errorf("matching versions: tool result still carries a warning: %v", call["content"])
		}
	}
}

func TestMCPVersionWarningSuppressed(t *testing.T) {
	cases := []struct {
		name      string
		serverVer string
		daemonVer string
	}{
		{"matching versions", "1.10.0", "1.10.0"},
		{"same version, one side v-prefixed", "1.10.0", "v1.10.0"},
		{"daemon is a dev build", "1.10.0", "dev"},
		{"daemon did not report a version", "1.10.0", ""},
		{"server is a dev build", "dev", "1.8.0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fd := &fakeDaemon{
				statuses:      []forward.Status{{Name: "db", Type: "local", Local: "127.0.0.1:5432", Remote: "db:5432", State: forward.Connected}},
				daemonVersion: tc.daemonVer,
			}
			opts := Options{
				Version: tc.serverVer,
				Dial:    func() (DaemonClient, error) { return fd, nil },
			}
			res := runSessionOpts(t, opts,
				`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tubers"}}`,
			)
			call := res[0]["result"].(map[string]any)
			content, ok := call["content"].([]any)
			if !ok || len(content) != 1 {
				t.Fatalf("expected exactly the payload content, got %v", call["content"])
			}
			text, _ := content[0].(map[string]any)["text"].(string)
			if strings.HasPrefix(text, "warning: this portato binary") {
				t.Errorf("suppressed case %q: tool result carries a warning: %q", tc.name, text)
			}
		})
	}
}

func TestMCPVersionWarningNeedsDaemon(t *testing.T) {
	// An unreachable daemon answers with the tool's own error text and no
	// version warning: there is no version to compare.
	opts := Options{
		Version: "1.10.0",
		Dial:    func() (DaemonClient, error) { return nil, errDaemonDownTest },
	}
	res := runSessionOpts(t, opts,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tubers"}}`,
	)
	call := res[0]["result"].(map[string]any)
	content, ok := call["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("expected only the dial error, got %v", call["content"])
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	if strings.HasPrefix(text, "warning: this portato binary") {
		t.Errorf("daemon unreachable: tool result carries a warning: %q", text)
	}
}

func TestMCPVersionWarningDaemonVersionError(t *testing.T) {
	// The dial succeeds but /healthz itself fails: no version to compare,
	// so the result carries only the tool's own error, no warning.
	fd := &fakeDaemon{
		daemonVerErr: errors.New("healthz transport error"),
	}
	opts := Options{
		Version: "1.10.0",
		Dial:    func() (DaemonClient, error) { return fd, nil },
	}
	res := runSessionOpts(t, opts,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tubers"}}`,
	)
	call := res[0]["result"].(map[string]any)
	content, ok := call["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("expected only the tool error, got %v", call["content"])
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	if strings.HasPrefix(text, "warning: this portato binary") {
		t.Errorf("DaemonVersion failed: tool result carries a warning: %q", text)
	}
}

func TestMCPVersionComparable(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"", false},
		{"dev", false},
		{"1.10.0", true},
		{"v1.10.0", true},
		{"1.10.0-next", true},
	}
	for _, tc := range cases {
		if got := comparableVersion(tc.in); got != tc.want {
			t.Errorf("comparableVersion(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// errDaemonDownTest stands in for the daemon-down dial error (the real one
// is cmd's unexported errDaemonDown, not importable from here).
var errDaemonDownTest = errors.New("portato daemon is not running")
