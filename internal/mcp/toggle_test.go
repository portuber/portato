package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/portuber/portato/internal/forward"
)

// runSessionOpts drives a full Server over one in-memory session, like
// runSession but with every Options field under the test's control.
func runSessionOpts(t *testing.T, opts Options, lines ...string) []map[string]any {
	t.Helper()
	input := strings.Join(lines, "\n") + "\n"
	var out strings.Builder
	opts.In = strings.NewReader(input)
	opts.Out = &out
	if opts.Version == "" {
		opts.Version = "test-ver"
	}
	srv := New(opts)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve returned error: %v", err)
	}
	if out.Len() == 0 {
		return nil
	}
	rawLines := strings.Split(strings.TrimSpace(out.String()), "\n")
	res := make([]map[string]any, 0, len(rawLines))
	for _, rl := range rawLines {
		if strings.TrimSpace(rl) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(rl), &m); err != nil {
			t.Fatalf("invalid JSON response line %q: %v", rl, err)
		}
		res = append(res, m)
	}
	return res
}

// callToggleTool runs a single tools/call and returns the one response.
func callToggleTool(t *testing.T, dial func() (DaemonClient, error), tool, args string) map[string]any {
	t.Helper()
	line := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args)
	res := runSession(t, dial, line)
	if len(res) != 1 {
		t.Fatalf("got %d responses, want 1: %v", len(res), res)
	}
	return res[0]
}

func togglePayload(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("response carries no tool result: %v", resp)
	}
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("unexpected tool error: %v", result["content"])
	}
	sc, ok := result["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("no structuredContent (the session negotiates 2025-06-18 by default): %v", result)
	}
	return sc
}

func toolErrorText(t *testing.T, resp map[string]any) string {
	t.Helper()
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("response carries no tool result: %v", resp)
	}
	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("expected a tool error, got a result: %v", result)
	}
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("tool error has no content: %v", result)
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	return text
}

func toggleEntries(t *testing.T, resp map[string]any) []toggleResult {
	t.Helper()
	raw, err := json.Marshal(togglePayload(t, resp))
	if err != nil {
		t.Fatalf("re-marshal payload: %v", err)
	}
	var out toggleOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal toggle payload: %v", err)
	}
	return out.Tubers
}

func fakeStatus(name string, state forward.State, tags ...string) forward.Status {
	return forward.Status{
		Name:   name,
		Type:   "local",
		Local:  "127.0.0.1:15432",
		Remote: "127.0.0.1:5432",
		State:  state,
		Tags:   tags,
	}
}

// setState returns an onToggle hook that flips the named tuber's state.
func setState(f *fakeDaemon, state forward.State) func(string) {
	return func(name string) {
		for i := range f.statuses {
			if f.statuses[i].Name == name {
				f.statuses[i].State = state
			}
		}
	}
}

func TestMCPToggleValidation(t *testing.T) {
	f := &fakeDaemon{statuses: []forward.Status{fakeStatus("db", forward.Off, "prod")}}
	dial := func() (DaemonClient, error) { return f, nil }

	cases := []struct {
		name string
		tool string
		args string
		want string
	}{
		{"both name and tag", "enable_tuber", `{"name":"db","tag":"prod"}`, `"name"/"tag"`},
		{"neither name nor tag", "enable_tuber", `{}`, `"name"/"tag"`},
		{"numeric name", "enable_tuber", `{"name":123}`, `"name"`},
		{"unknown name", "enable_tuber", `{"name":"nope"}`, `no tuber is named "nope"`},
		{"tag matching nothing", "enable_tuber", `{"tag":"nope"}`, `no tuber carries tag "nope"`},
		{"wait_seconds zero", "enable_tuber", `{"name":"db","wait_seconds":0}`, `"wait_seconds"`},
		{"wait_seconds negative", "enable_tuber", `{"name":"db","wait_seconds":-1}`, `"wait_seconds"`},
		{"wait_seconds not a number", "enable_tuber", `{"name":"db","wait_seconds":"soon"}`, `"wait_seconds"`},
		{"wait_seconds fractional", "enable_tuber", `{"name":"db","wait_seconds":2.5}`, `"wait_seconds"`},
		{"wait_seconds null", "enable_tuber", `{"name":"db","wait_seconds":null}`, `"wait_seconds"`},
		{"wait_seconds on disable", "disable_tuber", `{"name":"db","wait_seconds":5}`, `unknown argument "wait_seconds"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := callToggleTool(t, dial, tc.tool, tc.args)
			text := toolErrorText(t, resp)
			if !strings.Contains(text, tc.want) {
				t.Errorf("error text %q missing %q", text, tc.want)
			}
		})
	}
}

func TestDecodeOptionalSeconds(t *testing.T) {
	if n, err := decodeOptionalSeconds(nil); err != nil || n != defaultWaitSeconds {
		t.Errorf("missing wait_seconds = %d, %v; want the default 15", n, err)
	}
	if n, err := decodeOptionalSeconds(map[string]json.RawMessage{"wait_seconds": json.RawMessage("61")}); err != nil || n != maxWaitSeconds {
		t.Errorf("wait_seconds 61 = %d, %v; want the clamp to 60", n, err)
	}
	for _, raw := range []string{"0", "-1", `"soon"`, "2.5", "null"} {
		if _, err := decodeOptionalSeconds(map[string]json.RawMessage{"wait_seconds": json.RawMessage(raw)}); err == nil {
			t.Errorf("wait_seconds %s accepted, want an argument error", raw)
		}
	}
}

func TestMCPToggleDisable(t *testing.T) {
	f := &fakeDaemon{statuses: []forward.Status{fakeStatus("db", forward.Connected, "prod")}}
	f.onToggle = setState(f, forward.Off)
	dial := func() (DaemonClient, error) { return f, nil }

	resp := callToggleTool(t, dial, "disable_tuber", `{"name":"db"}`)
	entries := toggleEntries(t, resp)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1: %v", len(entries), entries)
	}
	e := entries[0]
	if e.Name != "db" || e.State != "off" || e.Outcome != "off" {
		t.Fatalf("entry = %+v, want db off/off", e)
	}
	if len(f.disabled) != 1 || f.disabled[0] != "db" {
		t.Errorf("daemon Disable calls = %v, want [db]", f.disabled)
	}
	if len(f.enabled) != 0 || len(f.restarted) != 0 {
		t.Errorf("unexpected calls: enabled=%v restarted=%v", f.enabled, f.restarted)
	}
}

func TestMCPToggleEnableConnected(t *testing.T) {
	f := &fakeDaemon{statuses: []forward.Status{fakeStatus("db", forward.Off, "prod")}}
	f.onToggle = setState(f, forward.Connected)
	dial := func() (DaemonClient, error) { return f, nil }

	resp := callToggleTool(t, dial, "enable_tuber", `{"name":"db"}`)
	entries := toggleEntries(t, resp)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1: %v", len(entries), entries)
	}
	e := entries[0]
	if e.Name != "db" || e.State != "connected" || e.Outcome != "connected" {
		t.Fatalf("entry = %+v, want db connected/connected", e)
	}
	if e.Error != "" || e.PendingHost != "" || e.Hint != "" {
		t.Errorf("entry = %+v, want no error or pending fields", e)
	}
	if len(f.enabled) != 1 || f.enabled[0] != "db" {
		t.Errorf("daemon Enable calls = %v, want [db]", f.enabled)
	}
}

func TestMCPToggleRestart(t *testing.T) {
	f := &fakeDaemon{statuses: []forward.Status{fakeStatus("db", forward.Connected)}}
	f.onToggle = setState(f, forward.Connected)
	dial := func() (DaemonClient, error) { return f, nil }

	resp := callToggleTool(t, dial, "restart_tuber", `{"name":"db"}`)
	entries := toggleEntries(t, resp)
	if len(entries) != 1 || entries[0].Name != "db" {
		t.Fatalf("entries = %v, want one for db", entries)
	}
	if entries[0].State != "connected" || entries[0].Outcome != "connected" {
		t.Fatalf("entry = %+v, want db settled at connected", entries[0])
	}
	if len(f.restarted) != 1 || f.restarted[0] != "db" {
		t.Errorf("daemon Restart calls = %v, want [db]", f.restarted)
	}
}

func TestMCPToggleTag(t *testing.T) {
	f := &fakeDaemon{statuses: []forward.Status{
		fakeStatus("db-prod", forward.Off, "prod"),
		fakeStatus("db-stage", forward.Off, "prod"),
		fakeStatus("web", forward.Off, "web"),
	}}
	f.onToggle = setState(f, forward.Connected)
	dial := func() (DaemonClient, error) { return f, nil }

	resp := callToggleTool(t, dial, "enable_tuber", `{"tag":"prod"}`)
	entries := toggleEntries(t, resp)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2 (one per matching tuber): %v", len(entries), entries)
	}
	for _, e := range entries {
		if e.Name != "db-prod" && e.Name != "db-stage" {
			t.Errorf("entry %+v: only prod-tagged tubers were asked for", e)
		}
		if e.State != "connected" || e.Outcome != "connected" {
			t.Errorf("entry %+v: want connected/connected", e)
		}
	}
	if len(f.enabled) != 2 || f.enabled[0] != "db-prod" || f.enabled[1] != "db-stage" {
		t.Errorf("daemon Enable calls = %v, want [db-prod db-stage]", f.enabled)
	}
}

// TestMCPToggleBatchStopsOnCancel is the cancellation contract: after
// notifications/cancelled (or the server shutting down), a tag batch stops
// issuing its daemon calls - the answer is already undeliverable, so the
// remaining toggles must not fire either.
func TestMCPToggleBatchStopsOnCancel(t *testing.T) {
	f := &fakeDaemon{statuses: []forward.Status{
		fakeStatus("db-prod", forward.Off, "prod"),
		fakeStatus("db-stage", forward.Off, "prod"),
		fakeStatus("db-dev", forward.Off, "prod"),
	}}
	ctx, cancel := context.WithCancel(context.Background())
	f.onToggle = func(name string) {
		if name == "db-prod" {
			cancel()
		}
	}
	s := New(Options{Version: "test-ver", Dial: func() (DaemonClient, error) { return f, nil }})

	res := s.runToggle(ctx, json.RawMessage(`{"tag":"prod"}`), actionEnable)
	if res.IsError {
		t.Fatalf("canceled batch = %+v, want the partial result", res.Content)
	}
	if len(f.enabled) != 1 || f.enabled[0] != "db-prod" {
		t.Fatalf("daemon Enable calls = %v, want the batch stopped after the first tuber", f.enabled)
	}
}

func TestMCPToggleEnableTimeout(t *testing.T) {
	// The tuber never leaves Connecting: the wait burns its 1s budget and
	// reports the timeout with the last-seen state.
	f := &fakeDaemon{statuses: []forward.Status{fakeStatus("db", forward.Connecting)}}
	dial := func() (DaemonClient, error) { return f, nil }

	resp := callToggleTool(t, dial, "enable_tuber", `{"name":"db","wait_seconds":1}`)
	entries := toggleEntries(t, resp)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1: %v", len(entries), entries)
	}
	e := entries[0]
	if e.State != "connecting" || e.Outcome != "timeout" {
		t.Fatalf("entry = %+v, want connecting/timeout", e)
	}
	if len(f.enabled) != 1 {
		t.Errorf("daemon Enable calls = %v, want one", f.enabled)
	}
}

func TestMCPToggleEnableError(t *testing.T) {
	// A dial failure lands in Error with the error text; the wait runs its
	// budget out (Error backs off and retries) and the answer carries both.
	st := fakeStatus("db", forward.Connecting)
	st.Error = "dial tcp 127.0.0.1:2: connect: connection refused"
	f := &fakeDaemon{statuses: []forward.Status{st}}
	f.onToggle = func(name string) {
		for i := range f.statuses {
			if f.statuses[i].Name == name {
				f.statuses[i].State = forward.Error
			}
		}
	}
	dial := func() (DaemonClient, error) { return f, nil }

	resp := callToggleTool(t, dial, "enable_tuber", `{"name":"db","wait_seconds":1}`)
	entries := toggleEntries(t, resp)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1: %v", len(entries), entries)
	}
	e := entries[0]
	if e.State != "error" || e.Outcome != "timeout" {
		t.Fatalf("entry = %+v, want error/timeout", e)
	}
	if !strings.Contains(e.Error, "connection refused") {
		t.Errorf("entry = %+v, want the dial error text carried", e)
	}
}

func TestMCPTogglePendingHost(t *testing.T) {
	st := fakeStatus("db", forward.Connecting)
	st.Error = "ssh: host key for bastion is unknown"
	st.PendingHost = "bastion:2222"
	st.PendingFingerprint = "SHA256:abc123"
	f := &fakeDaemon{statuses: []forward.Status{st}}
	f.onToggle = func(name string) {
		for i := range f.statuses {
			if f.statuses[i].Name == name {
				f.statuses[i].State = forward.Error
			}
		}
	}
	dial := func() (DaemonClient, error) { return f, nil }

	resp := callToggleTool(t, dial, "enable_tuber", `{"name":"db"}`)
	entries := toggleEntries(t, resp)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1: %v", len(entries), entries)
	}
	e := entries[0]
	if e.Outcome != "pending-host" {
		t.Fatalf("entry = %+v, want outcome pending-host", e)
	}
	if e.PendingHost != "bastion:2222" || e.PendingFingerprint != "SHA256:abc123" {
		t.Errorf("entry = %+v, want the pending host and fingerprint", e)
	}
	if !strings.Contains(e.Hint, "TUI") {
		t.Errorf("entry = %+v, want the hint pointing at the TUI", e)
	}
}

func TestMCPToggleDaemonDown(t *testing.T) {
	down := errors.New("portato daemon is not running.\nStart it with 'portato daemon' or set up autostart with 'portato install'.")
	dial := func() (DaemonClient, error) { return nil, down }

	resp := callToggleTool(t, dial, "enable_tuber", `{"name":"db"}`)
	if text := toolErrorText(t, resp); !strings.Contains(text, "portato daemon") {
		t.Errorf("error text %q missing the daemon-down hint", text)
	}
}

func toolNames(t *testing.T, resp map[string]any) []string {
	t.Helper()
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("tools/list carries no result: %v", resp)
	}
	tools, _ := result["tools"].([]any)
	names := make([]string, 0, len(tools))
	for _, tl := range tools {
		tm, _ := tl.(map[string]any)
		name, _ := tm["name"].(string)
		names = append(names, name)
	}
	return names
}

func annotationsOf(t *testing.T, resp map[string]any, tool string) map[string]any {
	t.Helper()
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("tools/list carries no result: %v", resp)
	}
	tools, _ := result["tools"].([]any)
	for _, tl := range tools {
		tm, _ := tl.(map[string]any)
		if name, _ := tm["name"].(string); name == tool {
			ann, _ := tm["annotations"].(map[string]any)
			return ann
		}
	}
	t.Fatalf("tool %q not in tools/list", tool)
	return nil
}

func TestMCPToggleAnnotations(t *testing.T) {
	dial := func() (DaemonClient, error) { return &fakeDaemon{}, nil }
	res := runSessionOpts(t, Options{Dial: dial}, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if len(res) != 1 {
		t.Fatalf("got %d responses, want 1", len(res))
	}

	want := []struct {
		tool                              string
		readOnly, destructive, idempotent bool
	}{
		{"list_tubers", true, false, true},
		{"get_tuber_logs", true, false, true},
		{"doctor", true, false, true},
		{"enable_tuber", false, false, true},
		{"disable_tuber", false, false, true},
		{"restart_tuber", false, false, false},
		{"add_tuber", false, false, false},
		{"update_tuber", false, false, true},
	}
	for _, w := range want {
		ann := annotationsOf(t, res[0], w.tool)
		if ann == nil {
			t.Fatalf("tool %q carries no annotations", w.tool)
		}
		if got, _ := ann["readOnlyHint"].(bool); got != w.readOnly {
			t.Errorf("%s readOnlyHint = %v, want %v", w.tool, got, w.readOnly)
		}
		if got, _ := ann["destructiveHint"].(bool); got != w.destructive {
			t.Errorf("%s destructiveHint = %v, want %v", w.tool, got, w.destructive)
		}
		if got, _ := ann["idempotentHint"].(bool); got != w.idempotent {
			t.Errorf("%s idempotentHint = %v, want %v", w.tool, got, w.idempotent)
		}
	}
}

func TestMCPReadonly(t *testing.T) {
	dial := func() (DaemonClient, error) { return &fakeDaemon{}, nil }

	res := runSessionOpts(t, Options{Dial: dial}, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if len(res) != 1 {
		t.Fatalf("got %d responses, want 1", len(res))
	}
	names := toolNames(t, res[0])
	if len(names) != 8 {
		t.Fatalf("default tools/list = %v, want all 8 tools", names)
	}

	res = runSessionOpts(t, Options{Dial: dial, ReadOnly: true},
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"enable_tuber","arguments":{"name":"db"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"disable_tuber","arguments":{"name":"db"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"restart_tuber","arguments":{"name":"db"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"add_tuber","arguments":{"name":"db","ssh":"u@h","local":"15432","remote":"127.0.0.1:5432"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"update_tuber","arguments":{"name":"db","local":"15433"}}}`,
	)
	byID := make(map[float64]map[string]any, len(res))
	for _, r := range res {
		id, ok := r["id"].(float64)
		if !ok {
			t.Fatalf("response without a numeric id: %v", r)
		}
		byID[id] = r
	}

	list, ok := byID[1]
	if !ok {
		t.Fatalf("no tools/list answer: %v", res)
	}
	names = toolNames(t, list)
	slices.Sort(names)
	if len(names) != 3 || names[0] != "doctor" || names[1] != "get_tuber_logs" || names[2] != "list_tubers" {
		t.Fatalf("readonly tools/list = %v, want only the three read-only tools", names)
	}

	mutating := map[float64]string{
		2: "enable_tuber", 3: "disable_tuber", 4: "restart_tuber",
		5: "add_tuber", 6: "update_tuber",
	}
	for id, tool := range mutating {
		resp, ok := byID[id]
		if !ok {
			t.Fatalf("no answer for the %s call: %v", tool, res)
		}
		errObj, ok := resp["error"].(map[string]any)
		if !ok {
			t.Fatalf("%s under --readonly answered with a result, want the unknown-tool protocol error: %v", tool, resp)
		}
		if code, _ := errObj["code"].(float64); code != -32602 {
			t.Errorf("%s under --readonly: error code = %v, want -32602", tool, errObj["code"])
		}
		if msg, _ := errObj["message"].(string); !strings.Contains(msg, "unknown tool") {
			t.Errorf("%s under --readonly: error message = %q, want the unknown-tool rejection", tool, msg)
		}
	}
}
