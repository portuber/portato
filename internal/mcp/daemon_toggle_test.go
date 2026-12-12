package mcp_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"golang.org/x/crypto/ssh"

	"github.com/portuber/portato/internal/client"
	"github.com/portuber/portato/internal/cmd"
	"github.com/portuber/portato/internal/config"
	"github.com/portuber/portato/internal/mcp"
	"github.com/portuber/portato/internal/sshtest"
)

// TestMain re-executes the test binary as the portato CLI when
// PORTATO_TEST_HELPER=1: the daemon-backed tests spawn "themselves" as a real
// daemon subprocess, the same seam internal/cmd/mcp_test.go uses. This is the
// external test package so internal/cmd (which imports internal/mcp) stays
// importable here without a cycle.
func TestMain(m *testing.M) {
	if os.Getenv("PORTATO_TEST_HELPER") == "1" {
		os.Args = append([]string{"portato"}, os.Args[1:]...)
		if err := cmd.Execute(); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// shortDir returns a short temp directory for the unix socket, avoiding the
// macOS SUN_LEN (103 byte) limit that long t.TempDir() paths can exceed.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mcp62")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// isolatedEnv redirects every XDG path and the socket override into a scratch
// dir so the helper daemon never touches the host's real portato state.
func isolatedEnv(t *testing.T) (dir string, env []string) {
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

// startDaemon spawns the helper daemon over cfgPath and blocks until it
// answers healthz. The cleanup stops it through the CLI stop path.
func startDaemon(t *testing.T, env []string, cfgPath, sockPath string) {
	t.Helper()
	c := helperCmd(env, "daemon", "--config", cfgPath, "--socket", sockPath)
	var errBuf bytes.Buffer
	c.Stderr = &errBuf
	if err := c.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = helperCmd(env, "stop", "--socket", sockPath).Run()
		_ = c.Wait()
	})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := client.New(sockPath).Healthz(); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("daemon did not come up (stderr: %s)", errBuf.String())
}

// runMCP drives the mcp server in-process against the daemon at sockPath and
// returns the parsed JSON-RPC responses, one map per stdout line.
func runMCP(t *testing.T, sockPath string, lines ...string) []map[string]any {
	t.Helper()
	input := strings.Join(lines, "\n") + "\n"
	var out bytes.Buffer
	srv := mcp.New(mcp.Options{
		In:      strings.NewReader(input),
		Out:     &out,
		Version: "test-ver",
		Dial: func() (mcp.DaemonClient, error) {
			return client.New(sockPath), nil
		},
	})
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("mcp Serve: %v", err)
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

// callTool runs a single tools/call against the daemon and returns the one
// response.
func callTool(t *testing.T, sockPath, tool, args string) map[string]any {
	t.Helper()
	line := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args)
	res := runMCP(t, sockPath, line)
	if len(res) != 1 {
		t.Fatalf("got %d responses, want 1: %v", len(res), res)
	}
	return res[0]
}

type toggleEntry struct {
	Name               string `json:"name"`
	State              string `json:"state"`
	Outcome            string `json:"outcome"`
	Error              string `json:"error"`
	PendingHost        string `json:"pending_host"`
	PendingFingerprint string `json:"pending_fingerprint"`
	Hint               string `json:"hint"`
}

func toggleEntries(t *testing.T, resp map[string]any) []toggleEntry {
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
		Tubers []toggleEntry `json:"tubers"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal toggle payload: %v", err)
	}
	return out.Tubers
}

func tuberEnabled(t *testing.T, cfgPath, name string) bool {
	t.Helper()
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	for _, tn := range cfg.Tubers {
		if tn.Name == name {
			return tn.Enabled
		}
	}
	t.Fatalf("tuber %q not in config", name)
	return false
}

// writeConfig writes the scratch config the daemon runs on.
func writeConfig(t *testing.T, cfgPath string, yaml string) {
	t.Helper()
	if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func TestMCPToggleEnableConnected(t *testing.T) {
	dir, env := isolatedEnv(t)
	pub, keyPath := writeTestKey(t, dir)
	sshd := sshtest.NewSSHD(t, pub)
	sshd.Start()
	t.Cleanup(sshd.Stop)

	localPort := freeTCPPort(t)
	sparePort := freeTCPPort(t)
	cfgPath := filepath.Join(dir, "config.yaml")
	writeConfig(t, cfgPath, fmt.Sprintf(`defaults:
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
    enabled: false
  - name: test-cache
    type: local
    local: 127.0.0.1:%d
    remote: 127.0.0.1:6379
    ssh: test@%s
    tags: [db]
    enabled: false
`, keyPath, filepath.Join(dir, "known_hosts"), localPort, sshd.Addr(), sparePort, sshd.Addr()))

	sockPath := filepath.Join(dir, "portato.sock")
	startDaemon(t, env, cfgPath, sockPath)

	resp := callTool(t, sockPath, "enable_tuber", `{"tag":"db"}`)
	entries := toggleEntries(t, resp)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want one per matching tuber: %v", len(entries), entries)
	}
	for _, e := range entries {
		if e.Name != "test-db" && e.Name != "test-cache" {
			t.Errorf("entry %+v: only db-tagged tubers were asked for", e)
		}
		if e.State != "connected" || e.Outcome != "connected" {
			t.Errorf("entry %+v: want connected/connected", e)
		}
	}

	// The wait answered only when the tunnels were up, so the local
	// listener must accept a connection now.
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", localPort), 2*time.Second)
	if err != nil {
		t.Fatalf("dial the forwarded local port: %v", err)
	}
	_ = conn.Close()

	for _, name := range []string{"test-db", "test-cache"} {
		if !tuberEnabled(t, cfgPath, name) {
			t.Errorf("%s: enable did not flip enabled in config.yaml", name)
		}
	}
}

func TestMCPToggleEnableDialFailure(t *testing.T) {
	dir, env := isolatedEnv(t)
	_, keyPath := writeTestKey(t, dir)

	// A port nothing listens on: the dial fails fast with a refused
	// connection, and the tool answer carries the error text.
	closedPort := freeTCPPort(t)
	cfgPath := filepath.Join(dir, "config.yaml")
	writeConfig(t, cfgPath, fmt.Sprintf(`defaults:
  identity: %s
  known_hosts: %s
  accept_new_hosts: true
tubers:
  - name: test-dead
    type: local
    local: 127.0.0.1:%d
    remote: 127.0.0.1:5432
    ssh: test@127.0.0.1:%d
    enabled: false
`, keyPath, filepath.Join(dir, "known_hosts"), freeTCPPort(t), closedPort))

	sockPath := filepath.Join(dir, "portato.sock")
	startDaemon(t, env, cfgPath, sockPath)

	resp := callTool(t, sockPath, "enable_tuber", `{"name":"test-dead","wait_seconds":1}`)
	entries := toggleEntries(t, resp)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1: %v", len(entries), entries)
	}
	e := entries[0]
	if e.State != "error" {
		t.Fatalf("entry %+v: want state error", e)
	}
	if e.Error == "" {
		t.Errorf("entry %+v: the dial error text is missing", e)
	}
	if !tuberEnabled(t, cfgPath, "test-dead") {
		t.Errorf("enable did not flip enabled in config.yaml")
	}
}

func TestMCPTogglePendingHostKey(t *testing.T) {
	dir, env := isolatedEnv(t)
	pub, keyPath := writeTestKey(t, dir)
	sshd := sshtest.NewSSHD(t, pub)
	sshd.Start()
	t.Cleanup(sshd.Stop)

	knownHosts := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(knownHosts, nil, 0o600); err != nil {
		t.Fatalf("touch known_hosts: %v", err)
	}
	before, err := os.ReadFile(knownHosts)
	if err != nil {
		t.Fatalf("read known_hosts: %v", err)
	}

	cfgPath := filepath.Join(dir, "config.yaml")
	writeConfig(t, cfgPath, fmt.Sprintf(`defaults:
  identity: %s
  known_hosts: %s
  accept_new_hosts: false
tubers:
  - name: test-key
    type: local
    local: 127.0.0.1:%d
    remote: 127.0.0.1:5432
    ssh: test@%s
    enabled: false
`, keyPath, knownHosts, freeTCPPort(t), sshd.Addr()))

	sockPath := filepath.Join(dir, "portato.sock")
	startDaemon(t, env, cfgPath, sockPath)

	resp := callTool(t, sockPath, "enable_tuber", `{"name":"test-key"}`)
	entries := toggleEntries(t, resp)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1: %v", len(entries), entries)
	}
	e := entries[0]
	if e.Outcome != "pending-host" {
		t.Fatalf("entry %+v: want outcome pending-host", e)
	}
	if !strings.Contains(e.PendingHost, strconv.Itoa(sshd.Port)) {
		t.Errorf("entry %+v: pending_host does not name the SSH server address", e)
	}
	if !strings.HasPrefix(e.PendingFingerprint, "SHA256:") {
		t.Errorf("entry %+v: pending_fingerprint is not a SHA256 fingerprint", e)
	}
	if !strings.Contains(e.Hint, "TUI") {
		t.Errorf("entry %+v: the hint does not point at the TUI", e)
	}

	after, err := os.ReadFile(knownHosts)
	if err != nil {
		t.Fatalf("read known_hosts: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("known_hosts changed across the call (no tool accepts a host key)")
	}
}

func TestMCPToggleDisableAndRestart(t *testing.T) {
	dir, env := isolatedEnv(t)
	pub, keyPath := writeTestKey(t, dir)
	sshd := sshtest.NewSSHD(t, pub)
	sshd.Start()
	t.Cleanup(sshd.Stop)

	cfgPath := filepath.Join(dir, "config.yaml")
	writeConfig(t, cfgPath, fmt.Sprintf(`defaults:
  identity: %s
  known_hosts: %s
  accept_new_hosts: true
tubers:
  - name: test-db
    type: local
    local: 127.0.0.1:%d
    remote: 127.0.0.1:5432
    ssh: test@%s
    enabled: false
`, keyPath, filepath.Join(dir, "known_hosts"), freeTCPPort(t), sshd.Addr()))

	sockPath := filepath.Join(dir, "portato.sock")
	startDaemon(t, env, cfgPath, sockPath)

	entries := toggleEntries(t, callTool(t, sockPath, "enable_tuber", `{"name":"test-db"}`))
	if len(entries) != 1 || entries[0].State != "connected" {
		t.Fatalf("enable entries = %v, want test-db connected", entries)
	}
	if !tuberEnabled(t, cfgPath, "test-db") {
		t.Fatal("enable did not flip enabled in config.yaml")
	}

	entries = toggleEntries(t, callTool(t, sockPath, "disable_tuber", `{"name":"test-db"}`))
	if len(entries) != 1 || entries[0].State != "off" || entries[0].Outcome != "off" {
		t.Fatalf("disable entries = %v, want test-db off/off", entries)
	}
	if tuberEnabled(t, cfgPath, "test-db") {
		t.Fatal("disable did not flip enabled back to false in config.yaml")
	}

	// restart starts the tuber again but writes nothing: the file must stay
	// byte-identical across the call.
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	entries = toggleEntries(t, callTool(t, sockPath, "restart_tuber", `{"name":"test-db"}`))
	if len(entries) != 1 || entries[0].State != "connected" || entries[0].Outcome != "connected" {
		t.Fatalf("restart entries = %v, want test-db settled at connected", entries)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("restart wrote to config.yaml (the daemon's handleRestart must not persist)")
	}
	if tuberEnabled(t, cfgPath, "test-db") {
		t.Fatal("restart flipped enabled in config.yaml")
	}
}

// resolveToggleSchemas resolves the three toggle tools' output schemas from a
// tools/list answer, the way the go-sdk conformance test resolves the
// phase-61 tools' schemas.
func resolveToggleSchemas(t *testing.T, listResp map[string]any) map[string]*jsonschema.Resolved {
	t.Helper()
	result, ok := listResp["result"].(map[string]any)
	if !ok {
		t.Fatalf("tools/list carries no result: %v", listResp)
	}
	tools, _ := result["tools"].([]any)
	out := make(map[string]*jsonschema.Resolved)
	for _, tl := range tools {
		tm, _ := tl.(map[string]any)
		name, _ := tm["name"].(string)
		if name != "enable_tuber" && name != "disable_tuber" && name != "restart_tuber" {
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
	if len(out) != 3 {
		t.Fatalf("resolved %d toggle output schemas, want 3", len(out))
	}
	return out
}

func TestMCPToggleOutputSchema(t *testing.T) {
	dir, env := isolatedEnv(t)
	pub, keyPath := writeTestKey(t, dir)
	sshd := sshtest.NewSSHD(t, pub)
	sshd.Start()
	t.Cleanup(sshd.Stop)

	cfgPath := filepath.Join(dir, "config.yaml")
	writeConfig(t, cfgPath, fmt.Sprintf(`defaults:
  identity: %s
  known_hosts: %s
  accept_new_hosts: true
tubers:
  - name: test-db
    type: local
    local: 127.0.0.1:%d
    remote: 127.0.0.1:5432
    ssh: test@%s
    enabled: false
`, keyPath, filepath.Join(dir, "known_hosts"), freeTCPPort(t), sshd.Addr()))

	sockPath := filepath.Join(dir, "portato.sock")
	startDaemon(t, env, cfgPath, sockPath)

	list := runMCP(t, sockPath, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if len(list) != 1 {
		t.Fatalf("got %d tools/list answers, want 1", len(list))
	}
	schemas := resolveToggleSchemas(t, list[0])

	for _, tool := range []string{"enable_tuber", "disable_tuber", "restart_tuber"} {
		resp := callTool(t, sockPath, tool, `{"name":"test-db"}`)
		result, ok := resp["result"].(map[string]any)
		if !ok {
			t.Fatalf("%s carries no tool result: %v", tool, resp)
		}
		sc, ok := result["structuredContent"].(map[string]any)
		if !ok {
			t.Fatalf("%s sent no structuredContent (the session negotiates 2025-06-18 by default)", tool)
		}
		if err := schemas[tool].Validate(sc); err != nil {
			t.Errorf("%s: structuredContent does not match its outputSchema: %v", tool, err)
		}
	}
}
