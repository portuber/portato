package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/portuber/portato/internal/config"
	"github.com/portuber/portato/internal/forward"
	routelog "github.com/portuber/portato/internal/log"
)

type fakeDaemon struct {
	statuses []forward.Status
	listErr  error
	logs     map[string][]routelog.Entry
	logsErr  error
	onList   func()

	enabled   []string
	disabled  []string
	restarted []string
	onToggle  func(name string)
	toggleErr error

	config      *config.Config
	configErr   error
	configDelay time.Duration
	added       []config.Tuber
	updated     []updatedCall
	crudErr     error

	// daemonVersion is what DaemonVersion reports; the zero value ("") is
	// not comparable, so by default no version warning is prepended.
	// daemonVerErr, when set, makes DaemonVersion fail (a daemon that
	// answers /healthz with a transport error); the warning is suppressed
	// there too.
	daemonVersion string
	daemonVerErr  error
}

// updatedCall records one UpdateTuber call: the name asked for and the
// full tuber sent (the merged result of the read-modify-persist).
type updatedCall struct {
	name  string
	tuber config.Tuber
}

func (f *fakeDaemon) DaemonVersion() (string, error) {
	return f.daemonVersion, f.daemonVerErr
}

func (f *fakeDaemon) List() ([]forward.Status, error) {
	if f.onList != nil {
		f.onList()
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.statuses, nil
}

func (f *fakeDaemon) Logs(name string) ([]routelog.Entry, error) {
	if f.logsErr != nil {
		return nil, f.logsErr
	}
	return f.logs[name], nil
}

func (f *fakeDaemon) Enable(name string) error {
	f.enabled = append(f.enabled, name)
	if f.onToggle != nil {
		f.onToggle(name)
	}
	return f.toggleErr
}

func (f *fakeDaemon) Disable(name string) error {
	f.disabled = append(f.disabled, name)
	if f.onToggle != nil {
		f.onToggle(name)
	}
	return f.toggleErr
}

func (f *fakeDaemon) Restart(name string) error {
	f.restarted = append(f.restarted, name)
	if f.onToggle != nil {
		f.onToggle(name)
	}
	return f.toggleErr
}

func (f *fakeDaemon) Config() (*config.Config, error) {
	if f.configErr != nil {
		return nil, f.configErr
	}
	if f.configDelay > 0 {
		time.Sleep(f.configDelay)
	}
	return f.config, nil
}

func (f *fakeDaemon) AddTuber(t config.Tuber) error {
	f.added = append(f.added, t)
	// The daemon's reload creates the tuber in the engine: a disabled one
	// shows up as off, which the tool result reports as its state.
	f.statuses = append(f.statuses, forward.Status{
		Name: t.Name, Type: t.Type, Local: t.Local, Remote: t.Remote,
		State: forward.Off, Tags: t.Tags,
	})
	return f.crudErr
}

func (f *fakeDaemon) UpdateTuber(name string, t config.Tuber) error {
	f.updated = append(f.updated, updatedCall{name: name, tuber: t})
	// The daemon's PUT is the write a later GET /config reads back, so
	// the fake keeps its config in step for the next read-merge-write.
	if f.config != nil {
		for i := range f.config.Tubers {
			if f.config.Tubers[i].Name == name {
				f.config.Tubers[i] = t
				break
			}
		}
	}
	return f.crudErr
}

func runSession(t *testing.T, dial func() (DaemonClient, error), lines ...string) []map[string]any {
	t.Helper()
	input := strings.Join(lines, "\n") + "\n"
	var out bytes.Buffer
	srv := New(Options{
		In:      strings.NewReader(input),
		Out:     &out,
		Version: "test-ver",
		Dial:    dial,
	})
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve returned error: %v", err)
	}
	rawLines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if out.Len() == 0 {
		return nil
	}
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

func TestNegotiateVersion(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"2025-06-18", "2025-06-18"},
		{"2025-03-26", "2025-03-26"},
		{"2024-11-05", "2024-11-05"},
		{"2026-07-28", "2025-06-18"},
		{"", "2025-06-18"},
	}
	for _, tc := range cases {
		if got := negotiateVersion(tc.in); got != tc.want {
			t.Errorf("negotiateVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestProtocolErrorsAndRecovery(t *testing.T) {
	res := runSession(t, func() (DaemonClient, error) { return &fakeDaemon{}, nil },
		`{not valid json`,
		`{"jsonrpc":"1.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"unknown/method"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"no_such_tool"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":4,"method":"ping"}`,
	)
	if len(res) != 5 {
		t.Fatalf("got %d responses, want 5: %v", len(res), res)
	}
	wantCodes := map[string]float64{
		"<nil>": -32700,
		"1":     -32600,
		"2":     -32601,
		"3":     -32602,
	}
	for _, r := range res {
		if r["id"] == float64(4) {
			if r["error"] != nil {
				t.Fatalf("ping after parse error failed: %v", r)
			}
			continue
		}
		key := "<nil>"
		if r["id"] != nil {
			key = string(mustMarshal(t, r["id"]))
		}
		errObj, ok := r["error"].(map[string]any)
		if !ok {
			t.Fatalf("expected error for id=%s, got %v", key, r)
		}
		if errObj["code"] != wantCodes[key] {
			t.Errorf("id=%s code=%v, want %v", key, errObj["code"], wantCodes[key])
		}
	}
}

func TestVersionGatingStructuredContent(t *testing.T) {
	fd := &fakeDaemon{
		statuses: []forward.Status{{Name: "db", Type: "local", Local: "127.0.0.1:5432", Remote: "db:5432", State: forward.Connected}},
	}
	dial := func() (DaemonClient, error) { return fd, nil }

	for _, ver := range []string{"2025-03-26", "2025-06-18"} {
		res := runSession(t, dial,
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"`+ver+`","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_tubers"}}`,
		)
		byID := indexByID(t, res)
		initRes := byID[1]["result"].(map[string]any)
		if initRes["protocolVersion"] != ver {
			t.Fatalf("ver=%s: got protocolVersion=%v", ver, initRes["protocolVersion"])
		}
		tools := byID[2]["result"].(map[string]any)["tools"].([]any)
		firstTool := tools[0].(map[string]any)
		callRes := byID[3]["result"].(map[string]any)

		wantStructured := ver == "2025-06-18"
		_, hasOutSchema := firstTool["outputSchema"]
		_, hasStructured := callRes["structuredContent"]
		if hasOutSchema != wantStructured {
			t.Errorf("ver=%s: outputSchema present=%v, want %v", ver, hasOutSchema, wantStructured)
		}
		if hasStructured != wantStructured {
			t.Errorf("ver=%s: structuredContent present=%v, want %v", ver, hasStructured, wantStructured)
		}
	}
}

func TestListTubersRedactsSensitiveFields(t *testing.T) {
	fd := &fakeDaemon{
		statuses: []forward.Status{
			{
				Name:               "prod-db",
				Type:               "local",
				Local:              "127.0.0.1:5432",
				Remote:             "db.internal:5432",
				State:              forward.Connected,
				ConnectedAt:        time.Now(),
				Tags:               []string{"prod"},
				PendingHost:        "bastion:22",
				PendingFingerprint: "SHA256:abc",
				PendingHostLine:    "bastion ssh-ed25519 AAAA...",
				PendingPassphrase:  "/home/user/.ssh/id_ed25519",
				PassphraseAttempts: 2,
				PendingPassword:    "password:u@h:22",
				PasswordAttempts:   1,
			},
		},
	}
	res := runSession(t, func() (DaemonClient, error) { return fd, nil },
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tubers"}}`,
	)
	callRes := res[0]["result"].(map[string]any)
	if callRes["isError"] == true {
		t.Fatalf("unexpected tool error: %v", callRes)
	}
	raw := string(mustMarshal(t, callRes))
	for _, forbidden := range []string{
		"pending_host_line",
		"pending_passphrase",
		"passphrase_attempts",
		"pending_password",
		"password_attempts",
		"connected_at",
	} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("list_tubers leaked forbidden field %q in %s", forbidden, raw)
		}
	}
	sc := callRes["structuredContent"].(map[string]any)
	tubers := sc["tubers"].([]any)
	if len(tubers) != 1 {
		t.Fatalf("got %d tubers, want 1", len(tubers))
	}
	content := callRes["content"].([]any)
	text := content[0].(map[string]any)["text"].(string)
	var textObj map[string]any
	if err := json.Unmarshal([]byte(text), &textObj); err != nil {
		t.Fatalf("text content is not valid JSON: %v", err)
	}
	if !reflect.DeepEqual(textObj, sc) {
		t.Errorf("text content %v != structuredContent %v", textObj, sc)
	}
}

func TestListTubersFieldValues(t *testing.T) {
	fd := &fakeDaemon{
		statuses: []forward.Status{
			{
				Name:               "prod-db",
				Type:               "local",
				Local:              "127.0.0.1:5432",
				Remote:             "db.internal:5432",
				State:              forward.Error,
				Error:              "ssh: host key mismatch",
				Tags:               []string{"prod", "db"},
				PendingHost:        "bastion:22",
				PendingFingerprint: "SHA256:abc",
				PendingHostLine:    "bastion ssh-ed25519 AAAA...",
			},
			{
				Name:   "cache",
				Type:   "remote",
				Local:  "127.0.0.1:6379",
				Remote: "cache.internal:6379",
				State:  forward.Off,
			},
		},
	}
	res := runSession(t, func() (DaemonClient, error) { return fd, nil },
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tubers"}}`,
	)
	callRes := res[0]["result"].(map[string]any)
	if callRes["isError"] == true {
		t.Fatalf("unexpected tool error: %v", callRes)
	}
	text := callRes["content"].([]any)[0].(map[string]any)["text"].(string)
	var got listTubersOutput
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("text content is not valid JSON: %v", err)
	}
	want := listTubersOutput{Tubers: []tuberView{
		{
			Name:               "prod-db",
			Type:               "local",
			Local:              "127.0.0.1:5432",
			Remote:             "db.internal:5432",
			State:              "error",
			Error:              "ssh: host key mismatch",
			Tags:               []string{"prod", "db"},
			PendingHost:        "bastion:22",
			PendingFingerprint: "SHA256:abc",
		},
		{
			Name:   "cache",
			Type:   "remote",
			Local:  "127.0.0.1:6379",
			Remote: "cache.internal:6379",
			State:  "off",
		},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("list_tubers = %+v, want %+v", got, want)
	}
}

func TestGetTuberLogsFilteringAndCap(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	entries := make([]routelog.Entry, 0, 260)
	entries = append(entries, routelog.Entry{Time: now, Level: slog.LevelDebug, Tuber: "api", Msg: "debug-only"})
	for i := 0; i < 250; i++ {
		entries = append(entries, routelog.Entry{Time: now, Level: slog.LevelInfo, Tuber: "api", Msg: "line"})
	}
	fd := &fakeDaemon{
		statuses: []forward.Status{{Name: "api", Type: "local", State: forward.Connected}},
		logs:     map[string][]routelog.Entry{"api": entries},
	}
	dial := func() (DaemonClient, error) { return fd, nil }

	res := runSession(t, dial,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_tuber_logs","arguments":{"name":"api"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_tuber_logs","arguments":{"name":"api","lines":500}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_tuber_logs","arguments":{"name":"api","lines":3}}}`,
	)
	byID := indexByID(t, res)
	checkCount := func(id int, want int) {
		t.Helper()
		sc := byID[id]["result"].(map[string]any)["structuredContent"].(map[string]any)
		lines := sc["lines"].([]any)
		if len(lines) != want {
			t.Errorf("id=%d got %d lines, want %d", id, len(lines), want)
		}
		for _, l := range lines {
			if l.(map[string]any)["level"] == "DEBUG" {
				t.Errorf("id=%d leaked DEBUG entry", id)
			}
		}
	}
	checkCount(1, defaultLogLines)
	checkCount(2, maxLogLines)
	checkCount(3, 3)
}

func TestGetTuberLogsUnknownName(t *testing.T) {
	fd := &fakeDaemon{
		statuses: []forward.Status{{Name: "db", Type: "local", State: forward.Connected}},
		logs: map[string][]routelog.Entry{
			"ghost": {{Level: slog.LevelInfo, Msg: "left in the ring"}},
		},
	}
	res := runSession(t, func() (DaemonClient, error) { return fd, nil },
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_tuber_logs","arguments":{"name":"ghost"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_tuber_logs","arguments":{"name":"DB"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_tuber_logs","arguments":{"name":"db"}}}`,
	)
	byID := indexByID(t, res)

	for _, unknown := range []struct {
		id   int
		name string
	}{{1, "ghost"}, {2, "DB"}} {
		callRes := byID[unknown.id]["result"].(map[string]any)
		if callRes["isError"] != true {
			t.Errorf("name %q: expected isError=true, got %v", unknown.name, callRes)
			continue
		}
		text := callRes["content"].([]any)[0].(map[string]any)["text"].(string)
		for _, want := range []string{`"name"`, `"` + unknown.name + `"`, "list_tubers"} {
			if !strings.Contains(text, want) {
				t.Errorf("name %q: error text %q does not contain %q", unknown.name, text, want)
			}
		}
	}

	known := byID[3]["result"].(map[string]any)
	if known["isError"] == true {
		t.Fatalf("a tuber without Info lines must not be an error: %v", known)
	}
	if got := string(mustMarshal(t, known["structuredContent"])); got != `{"lines":[]}` {
		t.Errorf("a tuber without Info lines: structuredContent = %s, want {\"lines\":[]}", got)
	}
}

func TestToolArgumentValidationAndDaemonDown(t *testing.T) {
	dialDown := func() (DaemonClient, error) {
		return nil, errors.New("portato daemon is not running")
	}
	cases := []struct {
		name     string
		call     string
		wantSub  string
		dialFunc func() (DaemonClient, error)
	}{
		{"list unknown arg", `{"name":"list_tubers","arguments":{"foo":1}}`, "foo", func() (DaemonClient, error) { return &fakeDaemon{}, nil }},
		{"logs missing name", `{"name":"get_tuber_logs","arguments":{}}`, "name", func() (DaemonClient, error) { return &fakeDaemon{}, nil }},
		{"logs empty name", `{"name":"get_tuber_logs","arguments":{"name":"  "}}`, "name", func() (DaemonClient, error) { return &fakeDaemon{}, nil }},
		{"logs non-string name", `{"name":"get_tuber_logs","arguments":{"name":123}}`, "name", func() (DaemonClient, error) { return &fakeDaemon{}, nil }},
		{"logs float lines", `{"name":"get_tuber_logs","arguments":{"name":"db","lines":5.5}}`, "lines", func() (DaemonClient, error) { return &fakeDaemon{}, nil }},
		{"logs zero lines", `{"name":"get_tuber_logs","arguments":{"name":"db","lines":0}}`, "lines", func() (DaemonClient, error) { return &fakeDaemon{}, nil }},
		{"logs null lines", `{"name":"get_tuber_logs","arguments":{"name":"db","lines":null}}`, "lines", func() (DaemonClient, error) { return &fakeDaemon{}, nil }},
		{"logs unknown arg", `{"name":"get_tuber_logs","arguments":{"name":"db","extra":true}}`, "extra", func() (DaemonClient, error) { return &fakeDaemon{}, nil }},
		{"logs array args", `{"name":"get_tuber_logs","arguments":[1]}`, "object", func() (DaemonClient, error) { return &fakeDaemon{}, nil }},
		{"daemon down list", `{"name":"list_tubers"}`, "daemon is not running", dialDown},
		{"daemon down logs", `{"name":"get_tuber_logs","arguments":{"name":"db"}}`, "daemon is not running", dialDown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runSession(t, tc.dialFunc, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+tc.call+`}`)
			callRes := res[0]["result"].(map[string]any)
			if callRes["isError"] != true {
				t.Fatalf("expected isError=true, got %v", callRes)
			}
			text := callRes["content"].([]any)[0].(map[string]any)["text"].(string)
			if !strings.Contains(text, tc.wantSub) {
				t.Errorf("error text %q does not contain %q", text, tc.wantSub)
			}
		})
	}
}

func TestCancelledRequestIsNotAnswered(t *testing.T) {
	t.Run("while in flight", func(t *testing.T) { runCancelledRequest(t, true) })
	t.Run("right behind the request", func(t *testing.T) { runCancelledRequest(t, false) })
}

func runCancelledRequest(t *testing.T, cancelAfterStart bool) {
	t.Helper()
	started := make(chan struct{})
	release := make(chan struct{})
	fd := &fakeDaemon{
		onList: func() {
			close(started)
			<-release
		},
	}
	s, stop := startPipedSession(t, func() (DaemonClient, error) { return fd, nil })

	request := `{"jsonrpc":"2.0","id":99,"method":"tools/call","params":{"name":"list_tubers"}}` + "\n"
	cancel := `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":99}}` + "\n"
	if cancelAfterStart {
		_, _ = io.WriteString(s.in, request)
		<-started
		_, _ = io.WriteString(s.in, cancel)
	} else {
		_, _ = io.WriteString(s.in, request+cancel)
	}
	_, _ = io.WriteString(s.in, `{"jsonrpc":"2.0","id":100,"method":"ping"}`+"\n")

	if line := readFrame(t, s.out); !strings.Contains(line, `"id":100`) {
		t.Fatalf("expected the ping response first, got %q", line)
	}
	close(release)
	stop()
}

func TestCancellationForOtherRequestsIsIgnored(t *testing.T) {
	s, stop := startPipedSession(t, func() (DaemonClient, error) { return &fakeDaemon{}, nil })

	unknown := `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":404}}` + "\n"
	_, _ = io.WriteString(s.in, unknown)
	_, _ = io.WriteString(s.in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tubers"}}`+"\n")
	if line := readFrame(t, s.out); !strings.Contains(line, `"id":1`) || strings.Contains(line, `"error"`) {
		t.Fatalf("expected the list_tubers result after cancelling an unknown id, got %q", line)
	}

	_, _ = io.WriteString(s.in, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`+"\n")
	_, _ = io.WriteString(s.in, `{"jsonrpc":"2.0","id":2,"method":"ping"}`+"\n")
	if line := readFrame(t, s.out); !strings.Contains(line, `"id":2`) {
		t.Fatalf("expected the ping response after cancelling a finished request, got %q", line)
	}

	_, _ = io.WriteString(s.in, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`+"\n")
	_, _ = io.WriteString(s.in, `{"jsonrpc":"2.0","id":3,"method":"ping"}`+"\n")
	if line := readFrame(t, s.out); !strings.Contains(line, `"id":3`) {
		t.Fatalf("expected request 3 to be answered when its cancellation came first, got %q", line)
	}
	stop()
}

type pipedSession struct {
	in  *io.PipeWriter
	out *bufio.Reader
}

func startPipedSession(t *testing.T, dial func() (DaemonClient, error)) (*pipedSession, func()) {
	t.Helper()
	pr, pw := io.Pipe()
	outR, outW := io.Pipe()
	srv := New(Options{
		In:      pr,
		Out:     outW,
		Version: "test",
		Dial:    dial,
	})
	done := make(chan error, 1)
	go func() {
		err := srv.Serve(context.Background())
		_ = outW.Close()
		done <- err
	}()
	t.Cleanup(func() { _ = pw.Close() })
	s := &pipedSession{in: pw, out: bufio.NewReader(outR)}
	stop := func() {
		_ = pw.Close()
		rest, _ := io.ReadAll(outR)
		if err := <-done; err != nil {
			t.Fatalf("Serve error: %v", err)
		}
		if strings.TrimSpace(string(rest)) != "" {
			t.Fatalf("expected nothing more on stdout, got %q", string(rest))
		}
	}
	return s, stop
}

func TestAnswersComeInCompletionOrder(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var lists atomic.Int32
	fd := &fakeDaemon{
		statuses: []forward.Status{{Name: "db", Type: "local", State: forward.Connected}},
		logs:     map[string][]routelog.Entry{"db": {{Msg: "one"}}},
		onList: func() {
			if lists.Add(1) == 1 {
				close(started)
				<-release
			}
		},
	}
	s, stop := startPipedSession(t, func() (DaemonClient, error) { return fd, nil })

	_, _ = io.WriteString(s.in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tubers"}}`+"\n")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("list_tubers did not reach the daemon")
	}
	_, _ = io.WriteString(s.in, `{"jsonrpc":"2.0","id":"second","method":"tools/call","params":{"name":"get_tuber_logs","arguments":{"name":"db"}}}`+"\n")
	if got := responseID(t, readFrame(t, s.out)); got != `"second"` {
		t.Fatalf("first answer has id %s, want \"second\" while request 1 is still in flight", got)
	}
	close(release)
	if got := responseID(t, readFrame(t, s.out)); got != "1" {
		t.Fatalf("second answer has id %s, want 1", got)
	}
	stop()
}

func responseID(t *testing.T, frame string) string {
	t.Helper()
	var r struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal([]byte(frame), &r); err != nil {
		t.Fatalf("frame is not a JSON-RPC response %q: %v", frame, err)
	}
	return string(r.ID)
}

func readFrame(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	type read struct {
		line string
		err  error
	}
	ch := make(chan read, 1)
	go func() {
		line, err := br.ReadString('\n')
		ch <- read{line, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("read frame: %v", r.err)
		}
		return r.line
	case <-time.After(5 * time.Second):
		t.Fatalf("no frame within 5s")
	}
	return ""
}

func indexByID(t *testing.T, res []map[string]any) map[int]map[string]any {
	t.Helper()
	m := make(map[int]map[string]any, len(res))
	for _, r := range res {
		id := int(r["id"].(float64))
		m[id] = r
	}
	return m
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}
