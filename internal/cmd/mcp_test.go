package cmd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/crypto/ssh"

	"github.com/portuber/portato/internal/client"
	"github.com/portuber/portato/internal/forward"
	"github.com/portuber/portato/internal/sshtest"
)

func TestMain(m *testing.M) {
	if os.Getenv("PORTATO_TEST_HELPER") == "1" {
		os.Args = append([]string{"portato"}, os.Args[1:]...)
		if err := Execute(); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func isolatedMCPEnv(t *testing.T) (dir string, env []string) {
	t.Helper()
	dir = shortDir(t)
	cfgDir := filepath.Join(dir, "cfg")
	stateDir := filepath.Join(dir, "state")
	sockPath := filepath.Join(dir, "portato.sock")
	_ = os.MkdirAll(cfgDir, 0o700)
	_ = os.MkdirAll(stateDir, 0o700)

	env = append(os.Environ(),
		"PORTATO_TEST_HELPER=1",
		"XDG_CONFIG_HOME="+cfgDir,
		"XDG_STATE_HOME="+stateDir,
		"PORTATO_SOCKET="+sockPath,
		"TMPDIR="+dir,
	)
	return dir, env
}

func helperCmd(env []string, args ...string) *exec.Cmd {
	c := exec.Command(os.Args[0], args...)
	c.Env = env
	return c
}

func TestMCPNoDaemon(t *testing.T) {
	_, env := isolatedMCPEnv(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := helperCmd(env, "mcp")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	cl := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	sess, err := cl.Connect(ctx, &sdkmcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("Connect failed: %v (stderr: %s)", err, stderr.String())
	}

	if got := sess.InitializeResult().ProtocolVersion; got != "2025-06-18" {
		t.Errorf("negotiated protocolVersion = %q, want 2025-06-18", got)
	}
	if err := sess.Ping(ctx, nil); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}

	listRes, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	names := make([]string, 0, len(listRes.Tools))
	for _, tool := range listRes.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"add_tuber", "disable_tuber", "doctor", "enable_tuber", "get_tuber_logs", "list_tubers", "restart_tuber", "update_tuber"}) {
		t.Fatalf("tools = %v, want the three read-only tools plus the five mutating tools", names)
	}

	calls := []struct {
		name string
		args map[string]any
	}{
		{"list_tubers", nil},
		{"get_tuber_logs", map[string]any{"name": "db"}},
		{"enable_tuber", map[string]any{"name": "db"}},
		{"add_tuber", map[string]any{"name": "db", "ssh": "u@h", "local": "15432", "remote": "127.0.0.1:5432"}},
		{"update_tuber", map[string]any{"name": "db", "local": "15433"}},
	}
	for _, call := range calls {
		res, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{Name: call.name, Arguments: call.args})
		if err != nil {
			t.Fatalf("CallTool(%s) RPC error: %v", call.name, err)
		}
		if !res.IsError {
			t.Fatalf("expected IsError=true for %s when daemon is down", call.name)
		}
		text := res.Content[0].(*sdkmcp.TextContent).Text
		for _, want := range []string{"portato daemon is not running", "portato daemon", "portato install"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s error text %q missing %q", call.name, text, want)
			}
		}
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("expected exit code 0, got %v", cmd.ProcessState)
	}
}

func TestMCPReadonlyFlag(t *testing.T) {
	_, env := isolatedMCPEnv(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := helperCmd(env, "mcp", "--readonly")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	cl := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	sess, err := cl.Connect(ctx, &sdkmcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("Connect failed: %v (stderr: %s)", err, stderr.String())
	}

	listRes, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	names := make([]string, 0, len(listRes.Tools))
	for _, tool := range listRes.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"doctor", "get_tuber_logs", "list_tubers"}) {
		t.Fatalf("tools = %v, want only the read-only tools under --readonly", names)
	}

	// A call to a mutating tool is rejected with the unknown-tool protocol
	// error: the tool is not registered under --readonly. doctor is
	// read-only, so it stays listed.
	res, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{Name: "doctor"})
	if err != nil || res.IsError {
		t.Fatalf("CallTool(doctor) = %v, %v; want a normal answer without a daemon (a down daemon is a finding)", res, err)
	}
	_, err = sess.CallTool(ctx, &sdkmcp.CallToolParams{Name: "update_tuber", Arguments: map[string]any{"name": "db", "local": "1"}})
	if err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("CallTool(update_tuber) err = %v, want the unknown-tool rejection", err)
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("expected exit code 0, got %v", cmd.ProcessState)
	}
}

func TestMCPRawSession(t *testing.T) {
	_, env := isolatedMCPEnv(t)

	var input bytes.Buffer
	for _, frame := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"recorded","version":"0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_tubers"}}`,
		`{"jsonrpc":"2.0","id":"four","method":"tools/call","params":{"name":"get_tuber_logs","arguments":{"name":"db"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"get_tuber_logs","arguments":{"name":"db","lines":"many"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"no_such_tool"}}`,
		`not json`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":404}}`,
		`{"jsonrpc":"2.0","id":7,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":8,"method":"no/such_method"}`,
		``,
	} {
		input.WriteString(frame + "\n")
	}
	input.WriteString(`{"jsonrpc":"2.0","id":9,"method":"ping"}`)

	cmd := helperCmd(env, "mcp")
	cmd.Stdin = &input
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("mcp exited with %v (stderr: %q)", err, stderr.String())
	}
	if code := cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("exit code %d, want 0", code)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr not empty: %q", stderr.String())
	}

	want := map[string]int{
		"1": 1, "2": 1, "3": 1, `"four"`: 1, "5": 1, "6": 1,
		"null": 1, "7": 1, "8": 1, "9": 1,
	}
	got := make(map[string]int)
	for _, line := range strings.Split(stdout.String(), "\n") {
		if line == "" {
			continue
		}
		var resp struct {
			JSONRPC string           `json:"jsonrpc"`
			ID      json.RawMessage  `json:"id"`
			Result  *json.RawMessage `json:"result"`
			Error   *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil || resp.JSONRPC != "2.0" || len(resp.ID) == 0 {
			t.Errorf("stdout line is not a JSON-RPC response: %q", line)
			continue
		}
		if (resp.Result == nil) == (resp.Error == nil) {
			t.Errorf("response with id %s has result and error, or neither", resp.ID)
		}
		got[string(resp.ID)]++
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("responses by id = %v, want %v", got, want)
	}
}

func TestMCPSignalEndsServe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM is not delivered to a Windows console process")
	}
	signals := []struct {
		name string
		sig  os.Signal
	}{
		{"SIGTERM", syscall.SIGTERM},
		{"SIGINT", os.Interrupt},
	}
	for _, tc := range signals {
		t.Run(tc.name, func(t *testing.T) {
			_, env := isolatedMCPEnv(t)

			cmd := helperCmd(env, "mcp")
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatalf("stdin pipe: %v", err)
			}
			outR, outW := io.Pipe()
			cmd.Stdout = outW
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatalf("start: %v", err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill() })

			if _, err := io.WriteString(stdin, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"); err != nil {
				t.Fatalf("write ping: %v", err)
			}
			first := make(chan string, 1)
			go func() {
				line, _ := bufio.NewReader(outR).ReadString('\n')
				first <- line
			}()
			select {
			case line := <-first:
				if !strings.Contains(line, `"id":1`) {
					t.Fatalf("ping response %q", line)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("no ping response (stderr: %s)", stderr.String())
			}

			if err := cmd.Process.Signal(tc.sig); err != nil {
				t.Fatalf("send %s: %v", tc.name, err)
			}
			waitErr := make(chan error, 1)
			go func() { waitErr <- cmd.Wait() }()
			select {
			case err := <-waitErr:
				if err != nil {
					t.Fatalf("Wait: %v (stderr: %s)", err, stderr.String())
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("server still running 5s after %s", tc.name)
			}
			_ = outW.Close()
			rest, _ := io.ReadAll(outR)
			if strings.TrimSpace(string(rest)) != "" {
				t.Errorf("unexpected output after %s: %q", tc.name, rest)
			}
			if code := cmd.ProcessState.ExitCode(); code != 0 {
				t.Errorf("exit code %d after %s, want 0 (stderr: %s)", code, tc.name, stderr.String())
			}
		})
	}
}

func TestMCPConformanceWithDaemon(t *testing.T) {
	dir, env := isolatedMCPEnv(t)
	sockPath := filepath.Join(dir, "portato.sock")

	pub, keyPath := writeTestKey(t, dir)
	sshd := sshtest.NewSSHD(t, pub)
	sshd.Start()
	t.Cleanup(sshd.Stop)

	localPort := freeTCPPort(t)
	sparePort := freeTCPPort(t)
	cfgPath := filepath.Join(dir, "config.yaml")
	cfgYAML := fmt.Sprintf(`defaults:
  identity: %s
  known_hosts: %s
  accept_new_hosts: true
tubers:
  - name: test-db
    type: local
    local: 127.0.0.1:%d
    remote: 127.0.0.1:5432
    ssh: test@%s
    tags: [db]
    enabled: true
  - name: test-cache
    type: local
    local: 127.0.0.1:%d
    remote: 127.0.0.1:6379
    ssh: test@%s
    enabled: false
`, keyPath, filepath.Join(dir, "known_hosts"), localPort, sshd.Addr(), sparePort, sshd.Addr())
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	daemonCmd := helperCmd(env, "daemon", "--config", cfgPath, "--socket", sockPath)
	var daemonErr bytes.Buffer
	daemonCmd.Stderr = &daemonErr
	if err := daemonCmd.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		stopCmd := helperCmd(env, "stop", "--socket", sockPath)
		_ = stopCmd.Run()
		_ = daemonCmd.Wait()
	})

	waitForDaemonConnected(t, sockPath, "test-db", &daemonErr)

	listOut, err := helperCmd(env, "list", "--json", "--socket", sockPath).Output()
	if err != nil {
		t.Fatalf("portato list --json failed: %v", err)
	}
	var cliStatuses []forward.Status
	if err := json.Unmarshal(listOut, &cliStatuses); err != nil {
		t.Fatalf("unmarshal list --json: %v", err)
	}
	if len(cliStatuses) != 2 {
		t.Fatalf("got %d tubers from list --json, want 2", len(cliStatuses))
	}

	modes := []struct {
		reqVer  string
		wantVer string
	}{
		{"", "2025-06-18"},
		{"2025-06-18", "2025-06-18"},
		{"2025-03-26", "2025-03-26"},
	}

	for _, mode := range modes {
		name := mode.reqVer
		if name == "" {
			name = "default"
		}
		t.Run(name, func(t *testing.T) {
			runMCPConformanceMode(t, env, sockPath, cliStatuses, mode.reqVer, mode.wantVer)
		})
	}
}

type tuberViewJSON struct {
	Name               string   `json:"name"`
	Type               string   `json:"type"`
	Local              string   `json:"local"`
	Remote             string   `json:"remote"`
	State              string   `json:"state"`
	Error              string   `json:"error"`
	Tags               []string `json:"tags"`
	PendingHost        string   `json:"pending_host"`
	PendingFingerprint string   `json:"pending_fingerprint"`
}

func runMCPConformanceMode(t *testing.T, env []string, sockPath string, cliStatuses []forward.Status, reqVer, wantVer string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := helperCmd(env, "mcp", "--socket", sockPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	cl := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "conformance", Version: "1.0.0"}, nil)
	var opts *sdkmcp.ClientSessionOptions
	if reqVer != "" {
		opts = &sdkmcp.ClientSessionOptions{ProtocolVersion: reqVer}
	}
	sess, err := cl.Connect(ctx, &sdkmcp.CommandTransport{Command: cmd}, opts)
	if err != nil {
		t.Fatalf("Connect failed: %v (stderr: %s)", err, stderr.String())
	}

	if got := sess.InitializeResult().ProtocolVersion; got != wantVer {
		t.Errorf("protocolVersion = %q, want %q", got, wantVer)
	}
	if err := sess.Ping(ctx, nil); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}
	schemas := outputSchemas(t, ctx, sess, wantVer == "2025-06-18")

	res, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{Name: "list_tubers"})
	if err != nil {
		t.Fatalf("list_tubers RPC error: %v", err)
	}
	if res.IsError {
		t.Fatalf("list_tubers tool error: %s", res.Content[0].(*sdkmcp.TextContent).Text)
	}
	var parsed struct {
		Tubers []tuberViewJSON `json:"tubers"`
	}
	text := res.Content[0].(*sdkmcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("unmarshal list_tubers text: %v", err)
	}
	want := make([]tuberViewJSON, 0, len(cliStatuses))
	for _, st := range cliStatuses {
		want = append(want, tuberViewJSON{
			Name:               st.Name,
			Type:               st.Type,
			Local:              st.Local,
			Remote:             st.Remote,
			State:              st.State.String(),
			Error:              st.Error,
			Tags:               st.Tags,
			PendingHost:        st.PendingHost,
			PendingFingerprint: st.PendingFingerprint,
		})
	}
	if !reflect.DeepEqual(parsed.Tubers, want) {
		t.Fatalf("list_tubers %+v != list --json %+v", parsed.Tubers, want)
	}
	checkStructuredContent(t, schemas, "list_tubers", res)

	for _, tc := range []struct {
		tuber   string
		label   string
		lines   int
		wantMin int
		wantMax int
	}{
		{"test-db", "default", 0, 1, 50},
		{"test-db", "lines=5", 5, 1, 5},
		{"test-cache", "disabled tuber", 0, 0, 50},
	} {
		checkTuberLogs(t, ctx, sess, schemas, tc.tuber, tc.label, tc.lines, tc.wantMin, tc.wantMax)
	}
	checkUnknownTuber(t, ctx, sess)

	if err := sess.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("expected exit code 0, got %v", cmd.ProcessState)
	}
}

func outputSchemas(t *testing.T, ctx context.Context, sess *sdkmcp.ClientSession, expected bool) map[string]*jsonschema.Resolved {
	t.Helper()
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	schemas := make(map[string]*jsonschema.Resolved)
	for _, tool := range res.Tools {
		if tool.OutputSchema == nil {
			if expected {
				t.Errorf("%s came without outputSchema", tool.Name)
			}
			continue
		}
		if !expected {
			t.Errorf("%s came with outputSchema on revision %s", tool.Name, sess.InitializeResult().ProtocolVersion)
			continue
		}
		data, err := json.Marshal(tool.OutputSchema)
		if err != nil {
			t.Fatalf("outputSchema of %s: %v", tool.Name, err)
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatalf("outputSchema of %s: %v", tool.Name, err)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			t.Fatalf("outputSchema of %s: %v", tool.Name, err)
		}
		schemas[tool.Name] = resolved
	}
	return schemas
}

func checkStructuredContent(t *testing.T, schemas map[string]*jsonschema.Resolved, tool string, res *sdkmcp.CallToolResult) {
	t.Helper()
	schema := schemas[tool]
	if schema == nil {
		if res.StructuredContent != nil {
			t.Errorf("%s sent structuredContent without an outputSchema", tool)
		}
		return
	}
	if res.StructuredContent == nil {
		t.Errorf("%s sent no structuredContent", tool)
		return
	}
	if err := schema.Validate(res.StructuredContent); err != nil {
		t.Errorf("structuredContent of %s does not match its outputSchema: %v", tool, err)
	}
}

func checkTuberLogs(t *testing.T, ctx context.Context, sess *sdkmcp.ClientSession, schemas map[string]*jsonschema.Resolved, tuber, label string, lines, wantMin, wantMax int) {
	t.Helper()
	args := map[string]any{"name": tuber}
	if lines > 0 {
		args["lines"] = lines
	}
	res, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{Name: "get_tuber_logs", Arguments: args})
	if err != nil {
		t.Fatalf("get_tuber_logs (%s) RPC error: %v", label, err)
	}
	if res.IsError {
		t.Fatalf("get_tuber_logs (%s) tool error: %s", label, res.Content[0].(*sdkmcp.TextContent).Text)
	}
	var parsed struct {
		Lines []struct {
			Level string `json:"level"`
		} `json:"lines"`
	}
	text := res.Content[0].(*sdkmcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("unmarshal get_tuber_logs (%s) text: %v", label, err)
	}
	if n := len(parsed.Lines); n < wantMin || n > wantMax {
		t.Errorf("get_tuber_logs (%s) returned %d lines, want %d..%d", label, n, wantMin, wantMax)
	}
	for _, l := range parsed.Lines {
		switch l.Level {
		case "INFO", "WARN", "ERROR":
		default:
			t.Errorf("get_tuber_logs (%s) returned a %s entry", label, l.Level)
		}
	}
	checkStructuredContent(t, schemas, "get_tuber_logs", res)
}

func checkUnknownTuber(t *testing.T, ctx context.Context, sess *sdkmcp.ClientSession) {
	t.Helper()
	res, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "get_tuber_logs",
		Arguments: map[string]any{"name": "no-such-tuber"},
	})
	if err != nil {
		t.Fatalf("get_tuber_logs for an unknown name: RPC error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("get_tuber_logs for an unknown name returned: %s", res.Content[0].(*sdkmcp.TextContent).Text)
	}
	text := res.Content[0].(*sdkmcp.TextContent).Text
	if !strings.Contains(text, `"name"`) || !strings.Contains(text, "no-such-tuber") {
		t.Errorf("get_tuber_logs for an unknown name: error text %q does not name the argument", text)
	}
}

func writeTestKey(t *testing.T, dir string) (ssh.PublicKey, string) {
	t.Helper()
	pubRaw, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519: %v", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	keyPath := filepath.Join(dir, "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	pub, err := ssh.NewPublicKey(pubRaw)
	if err != nil {
		t.Fatalf("ssh public key: %v", err)
	}
	return pub, keyPath
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func waitForDaemonConnected(t *testing.T, sockPath, tuberName string, daemonErr *bytes.Buffer) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c := client.New(sockPath)
		if err := c.Healthz(); err == nil {
			if statuses, err := c.List(); err == nil {
				for _, st := range statuses {
					if st.Name == tuberName && st.State == forward.Connected {
						return
					}
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("daemon or tuber %q did not reach Connected in time (stderr: %s)", tuberName, daemonErr.String())
}
