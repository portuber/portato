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
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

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
	if len(listRes.Tools) != 2 {
		t.Fatalf("got %d tools, want 2", len(listRes.Tools))
	}

	res, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{Name: "list_tubers"})
	if err != nil {
		t.Fatalf("CallTool(list_tubers) RPC error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected IsError=true when daemon is down")
	}
	text := res.Content[0].(*sdkmcp.TextContent).Text
	if !strings.Contains(text, "portato daemon is not running") {
		t.Errorf("error text %q missing daemon-down hint", text)
	}

	logRes, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "get_tuber_logs",
		Arguments: map[string]any{"name": "db"},
	})
	if err != nil {
		t.Fatalf("CallTool(get_tuber_logs) RPC error: %v", err)
	}
	if !logRes.IsError {
		t.Fatalf("expected IsError=true when daemon is down")
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("expected exit code 0, got %v", cmd.ProcessState)
	}
}

// TestMCPSignalEndsServe holds stdin open, so the server is blocked in a
// read, and checks that SIGTERM and SIGINT each end it with exit code 0.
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
    enabled: true
`, keyPath, filepath.Join(dir, "known_hosts"), localPort, sshd.Addr())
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
	if len(cliStatuses) != 1 || cliStatuses[0].Name != "test-db" {
		t.Fatalf("unexpected cli statuses: %+v", cliStatuses)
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

	res, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{Name: "list_tubers"})
	if err != nil {
		t.Fatalf("list_tubers RPC error: %v", err)
	}
	if res.IsError {
		t.Fatalf("list_tubers tool error: %s", res.Content[0].(*sdkmcp.TextContent).Text)
	}
	var parsed struct {
		Tubers []struct {
			Name   string `json:"name"`
			Type   string `json:"type"`
			Local  string `json:"local"`
			Remote string `json:"remote"`
			State  string `json:"state"`
		} `json:"tubers"`
	}
	text := res.Content[0].(*sdkmcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("unmarshal list_tubers text: %v", err)
	}
	if len(parsed.Tubers) != 1 || parsed.Tubers[0].Name != cliStatuses[0].Name || parsed.Tubers[0].State != cliStatuses[0].State.String() {
		t.Fatalf("list_tubers %+v != list --json %+v", parsed.Tubers, cliStatuses)
	}

	logRes, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "get_tuber_logs",
		Arguments: map[string]any{"name": "test-db", "lines": 10},
	})
	if err != nil {
		t.Fatalf("get_tuber_logs RPC error: %v", err)
	}
	if logRes.IsError {
		t.Fatalf("get_tuber_logs tool error: %s", logRes.Content[0].(*sdkmcp.TextContent).Text)
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("expected exit code 0, got %v", cmd.ProcessState)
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
