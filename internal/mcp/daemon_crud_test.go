package mcp_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/portuber/portato/internal/config"
	"github.com/portuber/portato/internal/doctor"
	"github.com/portuber/portato/internal/sshtest"
)

// mcpHelperCall drives the real `portato mcp` binary as a subprocess over
// one session and returns the parsed JSON-RPC responses, one map per stdout
// line. Both the doctor tool and the CLI helper then see the same isolated
// environment from process start (the xdg paths are resolved at init).
func mcpHelperCall(t *testing.T, env []string, mcpArgs []string, lines ...string) []map[string]any {
	t.Helper()
	c := helperCmd(env, append([]string{"mcp"}, mcpArgs...)...)
	c.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	var out bytes.Buffer
	c.Stdout = &out
	c.Stderr = os.Stderr
	if err := c.Run(); err != nil {
		t.Fatalf("mcp helper: %v (stdout: %s)", err, out.String())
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

// crudEntry is the sanitized tuber view the add and update tools return.
type crudEntry struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	SSH          string   `json:"ssh"`
	Local        string   `json:"local"`
	Remote       string   `json:"remote"`
	Identity     string   `json:"identity"`
	Jump         string   `json:"jump"`
	Enabled      bool     `json:"enabled"`
	PasswordAuth string   `json:"password_auth"`
	Tags         []string `json:"tags"`
	Socks5User   string   `json:"socks5_user"`
	State        string   `json:"state"`
}

func crudEntryOf(t *testing.T, resp map[string]any) crudEntry {
	t.Helper()
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("response carries no tool result: %v", resp)
	}
	if isErr, _ := result["isError"].(bool); isErr {
		content, _ := result["content"].([]any)
		t.Fatalf("unexpected tool error: %v", content)
	}
	sc, ok := result["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("no structuredContent (the session negotiates 2025-06-18 by default): %v", result)
	}
	raw, err := json.Marshal(sc)
	if err != nil {
		t.Fatalf("re-marshal payload: %v", err)
	}
	var out struct {
		Tuber crudEntry `json:"tuber"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal tuber view: %v", err)
	}
	return out.Tuber
}

// toolErrText returns the text of a tool error answer.
func toolErrText(t *testing.T, resp map[string]any) string {
	t.Helper()
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("response carries no tool result: %v", resp)
	}
	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("expected a tool error, got a result: %v", result)
	}
	content, _ := result["content"].([]any)
	text, _ := content[0].(map[string]any)["text"].(string)
	return text
}

// crudFixture starts a daemon over a config with one disabled local tuber
// tagged db, plus the comment that must survive every write.
func crudFixture(t *testing.T) (dir string, env []string, cfgPath, sockPath, sshdAddr string) {
	t.Helper()
	dir, env = isolatedEnv(t)
	pub, keyPath := writeTestKey(t, dir)
	sshd := sshtest.NewSSHD(t, pub)
	sshd.Start()
	t.Cleanup(sshd.Stop)
	sshdAddr = sshd.Addr()

	cfgPath = filepath.Join(dir, "config.yaml")
	writeConfig(t, cfgPath, fmt.Sprintf(`# managed by hand - comments must survive tool writes
defaults:
  identity: %s
  known_hosts: %s
  accept_new_hosts: true
tubers:
  # the db tunnel
  - name: test-db
    type: local
    local: 127.0.0.1:%d
    remote: 127.0.0.1:5432
    ssh: test@%s
    socks5_user: alice
    socks5_password: hunter2
    enabled: false
`, keyPath, filepath.Join(dir, "known_hosts"), freeTCPPort(t), sshd.Addr()))

	sockPath = filepath.Join(dir, "portato.sock")
	startDaemon(t, env, cfgPath, sockPath)
	return dir, env, cfgPath, sockPath, sshdAddr
}

func crudConfigTuber(t *testing.T, cfgPath, name string) config.Tuber {
	t.Helper()
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	for _, tn := range cfg.Tubers {
		if tn.Name == name {
			return tn
		}
	}
	t.Fatalf("tuber %q not in config", name)
	return config.Tuber{}
}

func TestMCPAddTuberViaDaemon(t *testing.T) {
	_, env, cfgPath, sockPath, _ := crudFixture(t)

	resp := callTool(t, sockPath, "add_tuber", fmt.Sprintf(
		`{"name":"test-cache","type":"local","ssh":"test@127.0.0.1:1","local":"127.0.0.1:%d","remote":"127.0.0.1:6379","tags":["db"]}`,
		freeTCPPort(t)))
	entry := crudEntryOf(t, resp)
	if entry.Name != "test-cache" || entry.Type != "local" {
		t.Fatalf("entry = %+v", entry)
	}
	if entry.Enabled || entry.State != "off" {
		t.Fatalf("entry = %+v: a new tuber is disabled unless enabled is set", entry)
	}
	if entry.PasswordAuth != "inherit" {
		t.Errorf("password_auth = %q, want inherit", entry.PasswordAuth)
	}

	// The DoD: the tuber is visible to `portato list` (the real CLI, not
	// another tool call).
	out, err := helperCmdOutput(t, env, "list", "--config", cfgPath, "--socket", sockPath)
	if err != nil {
		t.Fatalf("portato list: %v (output: %s)", err, out)
	}
	if !strings.Contains(out, "test-cache") || !strings.Contains(out, "off") {
		t.Fatalf("portato list does not show the added tuber: %s", out)
	}

	// Comments elsewhere survive the write (the comment-preserving persist).
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# managed by hand", "# the db tunnel"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("comment %q did not survive the add: %s", want, data)
		}
	}
	if got := crudConfigTuber(t, cfgPath, "test-cache"); got.SSH != "test@127.0.0.1:1" || got.Enabled {
		t.Fatalf("persisted tuber = %+v", got)
	}

	// A duplicate name is refused.
	text := toolErrText(t, callTool(t, sockPath, "add_tuber",
		`{"name":"test-cache","ssh":"u@h","local":"16379","remote":"127.0.0.1:6379"}`))
	if !strings.Contains(text, `a tuber is already named "test-cache"`) {
		t.Fatalf("duplicate add error = %q", text)
	}
}

// helperCmdOutput runs the helper CLI and returns stdout.
func helperCmdOutput(t *testing.T, env []string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	c := helperCmd(env, args...)
	c.Stdout = &out
	c.Stderr = os.Stderr
	err := c.Run()
	return out.String(), err
}

func TestMCPAddTuberEnabledStartsTunnel(t *testing.T) {
	_, _, _, sockPath, sshdAddr := crudFixture(t)

	localPort := freeTCPPort(t)
	resp := callTool(t, sockPath, "add_tuber", fmt.Sprintf(
		`{"name":"test-live","type":"local","ssh":"test@%s","local":"127.0.0.1:%d","remote":"127.0.0.1:5432","enabled":true}`,
		sshdAddr, localPort))
	entry := crudEntryOf(t, resp)
	if !entry.Enabled {
		t.Fatalf("entry = %+v: enabled must persist", entry)
	}
	// The daemon's reload starts an enabled new tuber; the answer's state
	// snapshot may still say connecting, so the port answering is the
	// settled proof.
	deadline := time.Now().Add(10 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", localPort), 500*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			lastErr = nil
			break
		}
		lastErr = err
		time.Sleep(50 * time.Millisecond)
	}
	if lastErr != nil {
		t.Fatalf("the enabled tuber never came up: %v", lastErr)
	}
}

func TestMCPUpdateTuberViaDaemon(t *testing.T) {
	_, _, cfgPath, sockPath, _ := crudFixture(t)

	newPort := freeTCPPort(t)
	resp := callTool(t, sockPath, "update_tuber",
		fmt.Sprintf(`{"name":"test-db","local":"127.0.0.1:%d","tags":["db","cache"],"password_auth":"off"}`, newPort))
	entry := crudEntryOf(t, resp)
	if entry.Local != fmt.Sprintf("127.0.0.1:%d", newPort) {
		t.Fatalf("entry = %+v", entry)
	}
	if entry.PasswordAuth != "off" {
		t.Errorf("password_auth = %q, want off", entry.PasswordAuth)
	}
	if len(entry.Tags) != 2 {
		t.Errorf("tags = %v", entry.Tags)
	}

	// Only the given fields changed; everything else survived the
	// read-modify-persist, socks5 credentials included.
	got := crudConfigTuber(t, cfgPath, "test-db")
	if got.Local != fmt.Sprintf("127.0.0.1:%d", newPort) {
		t.Fatalf("persisted local = %q", got.Local)
	}
	if got.Socks5User != "alice" || got.Socks5Password != "hunter2" {
		t.Fatalf("socks5 credentials did not carry over: %+v", got)
	}
	if got.Enabled || got.Remote != "127.0.0.1:5432" {
		t.Fatalf("untouched fields changed: %+v", got)
	}
	if got.PasswordAuth == nil || *got.PasswordAuth {
		t.Fatalf("password_auth did not persist as an explicit false: %v", got.PasswordAuth)
	}

	// An unknown name is an argument error.
	text := toolErrText(t, callTool(t, sockPath, "update_tuber", `{"name":"nope","local":"1234"}`))
	if !strings.Contains(text, `no tuber is named "nope"`) {
		t.Fatalf("unknown-tuber error = %q", text)
	}
}

// TestMCPNoSecretsResults is the DoD sweep: after an update_tuber carries a
// SOCKS5 password through the read-modify-persist, no tool the session can
// call returns it. Every answer's whole JSON-RPC line is checked, not just
// the structured view - the error and text channels are part of a result.
func TestMCPNoSecretsResults(t *testing.T) {
	_, _, _, sockPath, _ := crudFixture(t)

	resp := callTool(t, sockPath, "update_tuber", `{"name":"test-db","tags":["db"]}`)
	if entry := crudEntryOf(t, resp); entry.Name != "test-db" {
		t.Fatalf("entry = %+v: the update must succeed before the sweep", entry)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hunter2") {
		t.Fatal("the update result leaks the socks5 password")
	}
	assertNoSecretInResults(t, sockPath, "test-db", "hunter2")
}

// assertNoSecretInResults calls the other tools the session can reach and
// fails when any answer's JSON-RPC line contains the secret.
func assertNoSecretInResults(t *testing.T, sockPath, tuber, secret string) {
	t.Helper()
	tools := []struct{ name, args string }{
		{"list_tubers", `{}`},
		{"get_tuber_logs", fmt.Sprintf(`{"name":%q}`, tuber)},
		{"doctor", `{}`},
		{"enable_tuber", fmt.Sprintf(`{"name":%q,"wait_seconds":1}`, tuber)},
	}
	for _, tool := range tools {
		resp := callTool(t, sockPath, tool.name, tool.args)
		raw, err := json.Marshal(resp)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), secret) {
			t.Fatalf("%s result leaks %q", tool.name, secret)
		}
	}
}

// TestMCPUpdateTuberClearsFieldsViaDaemon is the CLI-parity check through
// the real daemon: an empty string clears the optional field, the secret
// next to it is none of the clear's business and carries over.
func TestMCPUpdateTuberClearsFieldsViaDaemon(t *testing.T) {
	_, _, cfgPath, sockPath, _ := crudFixture(t)

	resp := callTool(t, sockPath, "update_tuber", `{"name":"test-db","socks5_user":"","jump":""}`)
	entry := crudEntryOf(t, resp)
	if entry.Socks5User != "" || entry.Jump != "" {
		t.Fatalf("entry = %+v: the empty strings must clear the fields", entry)
	}
	got := crudConfigTuber(t, cfgPath, "test-db")
	if got.Socks5User != "" || got.Jump != "" {
		t.Fatalf("cleared fields did not persist empty: %+v", got)
	}
	if got.Socks5Password != "hunter2" {
		t.Fatalf("socks5_password = %q, want the carried-over value", got.Socks5Password)
	}
}

func TestMCPBindGuardViaDaemon(t *testing.T) {
	_, _, cfgPath, sockPath, _ := crudFixture(t)
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	text := toolErrText(t, callTool(t, sockPath, "add_tuber",
		`{"name":"test-win","type":"remote","ssh":"test@127.0.0.1:1","local":"3389","remote":"3389"}`))
	for _, want := range []string{"all interfaces", "127.0.0.1:3389", "*:3389"} {
		if !strings.Contains(text, want) {
			t.Errorf("bind-guard error %q missing %q", text, want)
		}
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("a refused add wrote to config.yaml")
	}

	// An explicit address passes and persists.
	callTool(t, sockPath, "add_tuber",
		`{"name":"test-win","type":"remote","ssh":"test@127.0.0.1:1","local":"3389","remote":"127.0.0.1:3389"}`)
	if got := crudConfigTuber(t, cfgPath, "test-win"); got.Remote != "127.0.0.1:3389" {
		t.Fatalf("persisted remote = %q", got.Remote)
	}

	// update_tuber refuses a bare-port remote argument on a remote tunnel.
	callTool(t, sockPath, "update_tuber", `{"name":"test-win","tags":["x"]}`)
	text = toolErrText(t, callTool(t, sockPath, "update_tuber", `{"name":"test-win","remote":"3390"}`))
	if !strings.Contains(text, "all interfaces") {
		t.Fatalf("bare-port remote argument must be refused: %q", text)
	}
	if got := crudConfigTuber(t, cfgPath, "test-win"); got.Remote != "127.0.0.1:3389" {
		t.Fatalf("a refused update changed the tuber: %+v", got)
	}
}

// TestMCPDoctorEqualsCLI is the DoD check: the doctor tool returns the same
// findings as `portato doctor --json`. Both run as subprocesses of the test
// binary over the same isolated environment, so the corpora match.
func TestMCPDoctorEqualsCLI(t *testing.T) {
	_, env, cfgPath, _, _ := crudFixture(t)

	res := mcpHelperCall(t, env, []string{"--config", cfgPath},
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"doctor"}}`)
	if len(res) != 1 {
		t.Fatalf("got %d responses, want 1: %v", len(res), res)
	}
	resp := res[0]
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("response carries no tool result: %v", resp)
	}
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("doctor errored: %v", result["content"])
	}
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("doctor answer has no content: %v", result)
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	var toolOut struct {
		Findings []doctor.Finding `json:"findings"`
		Failed   int              `json:"failed"`
	}
	if err := json.Unmarshal([]byte(text), &toolOut); err != nil {
		t.Fatalf("decode doctor tool output: %v", err)
	}

	out, err := helperCmdOutput(t, env, "doctor", "--json", "--config", cfgPath)
	if err != nil {
		t.Fatalf("portato doctor --json: %v (output: %s)", err, out)
	}
	var cliOut struct {
		Findings []doctor.Finding `json:"findings"`
		Failed   int              `json:"failed"`
	}
	if err := json.Unmarshal([]byte(out), &cliOut); err != nil {
		t.Fatalf("decode doctor --json output: %v", err)
	}

	if toolOut.Failed != cliOut.Failed {
		t.Errorf("failed: tool %d, CLI %d", toolOut.Failed, cliOut.Failed)
	}
	if len(toolOut.Findings) == 0 {
		t.Fatal("the doctor tool returned no findings")
	}
	if !reflect.DeepEqual(toolOut.Findings, cliOut.Findings) {
		t.Fatalf("findings differ:\ntool: %+v\nCLI:  %+v", toolOut.Findings, cliOut.Findings)
	}
}

// resolveCrudSchemas resolves the add/update/doctor output schemas from a
// tools/list answer, the way the go-sdk conformance test resolves tool
// schemas.
func resolveCrudSchemas(t *testing.T, listResp map[string]any, names ...string) map[string]*jsonschema.Resolved {
	t.Helper()
	result, ok := listResp["result"].(map[string]any)
	if !ok {
		t.Fatalf("tools/list carries no result: %v", listResp)
	}
	tools, _ := result["tools"].([]any)
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[n] = true
	}
	out := make(map[string]*jsonschema.Resolved)
	for _, tl := range tools {
		tm, _ := tl.(map[string]any)
		name, _ := tm["name"].(string)
		if !want[name] {
			continue
		}
		raw, err := json.Marshal(tm["outputSchema"])
		if err != nil {
			t.Fatalf("outputSchema of %s: %v", name, err)
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("outputSchema of %s: %v", name, err)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			t.Fatalf("resolve outputSchema of %s: %v", name, err)
		}
		out[name] = resolved
	}
	if len(out) != len(names) {
		t.Fatalf("resolved %d output schemas, want %d", len(out), len(names))
	}
	return out
}

func TestMCPAddUpdateDoctorOutputSchema(t *testing.T) {
	_, _, _, sockPath, _ := crudFixture(t)

	list := runMCP(t, sockPath, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if len(list) != 1 {
		t.Fatalf("got %d tools/list answers, want 1", len(list))
	}
	schemas := resolveCrudSchemas(t, list[0], "add_tuber", "update_tuber", "doctor")

	newPort := freeTCPPort(t)
	calls := []struct {
		tool string
		args string
	}{
		{"add_tuber", fmt.Sprintf(`{"name":"schema-add","ssh":"test@127.0.0.1:1","local":"127.0.0.1:%d","remote":"127.0.0.1:6379"}`, newPort)},
		{"update_tuber", fmt.Sprintf(`{"name":"test-db","local":"127.0.0.1:%d"}`, freeTCPPort(t))},
		{"doctor", `{}`},
	}
	for _, call := range calls {
		resp := callTool(t, sockPath, call.tool, call.args)
		result, ok := resp["result"].(map[string]any)
		if !ok {
			t.Fatalf("%s carries no tool result: %v", call.tool, resp)
		}
		sc, ok := result["structuredContent"].(map[string]any)
		if !ok {
			t.Fatalf("%s sent no structuredContent (the session negotiates 2025-06-18 by default)", call.tool)
		}
		if err := schemas[call.tool].Validate(sc); err != nil {
			t.Errorf("%s: structuredContent does not match its outputSchema: %v", call.tool, err)
		}
	}
}
