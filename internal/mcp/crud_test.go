package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/portuber/portato/internal/config"
	"github.com/portuber/portato/internal/doctor"
	"github.com/portuber/portato/internal/forward"
)

// crudDial returns a dialer over a prefilled fake daemon.
func crudDial(f *fakeDaemon) func() (DaemonClient, error) {
	return func() (DaemonClient, error) { return f, nil }
}

// crudPayload extracts the structuredContent of a successful tool call.
func crudPayload(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	return togglePayload(t, resp)
}

func crudView(t *testing.T, resp map[string]any) tuberConfigView {
	t.Helper()
	raw, err := json.Marshal(crudPayload(t, resp))
	if err != nil {
		t.Fatalf("re-marshal payload: %v", err)
	}
	var out struct {
		Tuber tuberConfigView `json:"tuber"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal tuber view: %v", err)
	}
	return out.Tuber
}

func fakeCrudTuber() config.Tuber {
	authOff := false
	return config.Tuber{
		Name: "db", Type: "local", SSH: "u@h:22", Local: "127.0.0.1:15432",
		Remote: "127.0.0.1:5432", Identity: "id_ed25519", Jump: "bastion:22",
		Tags: []string{"prod"}, Enabled: true, PasswordAuth: &authOff,
		Socks5User: "alice", Socks5Password: "s3cret",
	}
}

func fakeCrudConfig() *config.Config {
	return &config.Config{Tubers: []config.Tuber{fakeCrudTuber()}}
}

func fakeCrudStatuses() []forward.Status {
	return []forward.Status{
		{Name: "db", Type: "local", Local: "127.0.0.1:15432", Remote: "127.0.0.1:5432", State: forward.Connected, Tags: []string{"prod"}},
	}
}

func TestMCPAddTuber(t *testing.T) {
	f := &fakeDaemon{}
	resp := callToggleTool(t, crudDial(f), "add_tuber",
		`{"name":"cache","type":"local","ssh":"u@h:22","local":"16379","remote":"127.0.0.1:6379","tags":["db","nightly"],"password_auth":"off"}`)
	view := crudView(t, resp)

	if view.Name != "cache" || view.Type != "local" || view.SSH != "u@h:22" {
		t.Fatalf("view = %+v", view)
	}
	if view.Local != "16379" || view.Remote != "127.0.0.1:6379" {
		t.Fatalf("view = %+v", view)
	}
	if view.Enabled {
		t.Errorf("the tuber must be created disabled unless enabled is set")
	}
	if view.PasswordAuth != "off" {
		t.Errorf("password_auth = %q, want off", view.PasswordAuth)
	}
	if len(view.Tags) != 2 || view.Tags[0] != "db" || view.Tags[1] != "nightly" {
		t.Errorf("tags = %v", view.Tags)
	}
	if view.State != "off" {
		t.Errorf("state = %q, want the off state the daemon reports for a new disabled tuber", view.State)
	}

	if len(f.added) != 1 {
		t.Fatalf("AddTuber calls = %d, want 1", len(f.added))
	}
	got := f.added[0]
	if got.Name != "cache" || got.Type != "local" || got.Enabled {
		t.Errorf("added tuber = %+v", got)
	}
	if got.PasswordAuth == nil || *got.PasswordAuth {
		t.Errorf("password_auth must persist as an explicit false, got %v", got.PasswordAuth)
	}
}

func TestMCPAddTuberValidation(t *testing.T) {
	f := &fakeDaemon{}
	cases := []struct {
		args string
		want string
	}{
		{`{"name":"db","local":"15432","remote":"127.0.0.1:5432"}`, `missing required argument "ssh"`},
		{`{"name":"db","ssh":"u@h","remote":"127.0.0.1:5432"}`, `missing required argument "local"`},
		{`{"name":"db","ssh":"u@h","local":"15432"}`, `argument "remote" is required for type local`},
		{`{"name":"db","ssh":"u@h","local":"15432","type":"bogus"}`, `argument "type" must be one of local, remote, dynamic`},
		{`{"name":"db","ssh":"u@h","local":"15432","password_auth":"maybe"}`, `argument "password_auth" must be on, off or inherit`},
		{`{"name":"db","ssh":"u@h","local":"15432","tags":["ok",""]}`, `argument "tags" must not contain empty items`},
	}
	for _, tc := range cases {
		text := toolErrorText(t, callToggleTool(t, crudDial(f), "add_tuber", tc.args))
		if !strings.Contains(text, tc.want) {
			t.Errorf("add_tuber %s: error %q, want it to contain %q", tc.args, text, tc.want)
		}
	}

	// A dynamic tunnel has no remote.
	resp := callToggleTool(t, crudDial(&fakeDaemon{}), "add_tuber",
		`{"name":"socks","type":"dynamic","ssh":"u@h","local":"1080"}`)
	if crudView(t, resp).Type != "dynamic" {
		t.Fatal("a dynamic tuber without remote must be accepted")
	}

	// A duplicate name is an argument error that names the argument.
	f = &fakeDaemon{statuses: fakeCrudStatuses()}
	text := toolErrorText(t, callToggleTool(t, crudDial(f), "add_tuber",
		`{"name":"db","ssh":"u@h","local":"15432","remote":"127.0.0.1:5432"}`))
	if !strings.Contains(text, `a tuber is already named "db"`) {
		t.Fatalf("duplicate-name error = %q", text)
	}
}

// TestMCPNullArguments pins the null contract: an explicit JSON null in an
// optional argument is an error, never a silent zero value - enabled:null
// would disable the tuber, tags:null would clear them. The string, enum
// and seconds decoders already rejected null; the boolean and array ones
// now match them.
func TestMCPNullArguments(t *testing.T) {
	f := &fakeDaemon{config: fakeCrudConfig(), statuses: fakeCrudStatuses()}
	cases := []struct {
		tool string
		args string
		want string
	}{
		{"add_tuber", `{"name":"db","ssh":"u@h","local":"15432","enabled":null}`, `argument "enabled" must be a boolean`},
		{"add_tuber", `{"name":"db","ssh":"u@h","local":"15432","tags":null}`, `argument "tags" must be an array of strings`},
		{"update_tuber", `{"name":"db","enabled":null}`, `argument "enabled" must be a boolean`},
		{"update_tuber", `{"name":"db","tags":null}`, `argument "tags" must be an array of strings`},
		{"update_tuber", `{"name":"db","jump":null}`, `argument "jump" must be a string`},
		{"update_tuber", `{"name":"db","password_auth":null}`, `argument "password_auth" must be a string`},
	}
	for _, tc := range cases {
		text := toolErrorText(t, callToggleTool(t, crudDial(f), tc.tool, tc.args))
		if !strings.Contains(text, tc.want) {
			t.Errorf("%s %s: error %q, want it to contain %q", tc.tool, tc.args, text, tc.want)
		}
	}
	if len(f.updated) != 0 {
		t.Fatalf("rejected null arguments must not reach the daemon: %d updates", len(f.updated))
	}
}

func TestMCPNoSecretsArguments(t *testing.T) {
	for _, tool := range []string{"add_tuber", "update_tuber"} {
		args := `{"name":"db","ssh":"u@h","local":"15432","remote":"127.0.0.1:5432","socks5_password":"hunter2"}`
		if tool == "update_tuber" {
			args = `{"name":"db","socks5_password":"hunter2"}`
		}
		text := toolErrorText(t, callToggleTool(t, crudDial(&fakeDaemon{}), tool, args))
		if !strings.Contains(text, "unknown argument") {
			t.Errorf("%s: passing socks5_password must be an unknown-argument error, got %q", tool, text)
		}
	}
}

func TestMCPUpdateTuber(t *testing.T) {
	f := &fakeDaemon{config: fakeCrudConfig(), statuses: fakeCrudStatuses()}
	resp := callToggleTool(t, crudDial(f), "update_tuber",
		`{"name":"db","local":"15433","tags":["cache"],"enabled":false,"password_auth":"inherit","socks5_user":"bob"}`)
	view := crudView(t, resp)

	if view.Local != "15433" || len(view.Tags) != 1 || view.Tags[0] != "cache" {
		t.Fatalf("view = %+v", view)
	}
	if view.Enabled {
		t.Errorf("enabled must flip to false")
	}
	if view.PasswordAuth != "inherit" {
		t.Errorf("password_auth = %q, want inherit (the explicit setting dropped)", view.PasswordAuth)
	}
	if view.Socks5User != "bob" {
		t.Errorf("socks5_user = %q, want bob", view.Socks5User)
	}
	if view.SSH != "u@h:22" || view.Remote != "127.0.0.1:5432" || view.Identity != "id_ed25519" || view.Jump != "bastion:22" {
		t.Errorf("untouched fields changed: %+v", view)
	}
	if view.State != "connected" {
		t.Errorf("state = %q, want the runtime state from the daemon list", view.State)
	}
}

// TestMCPUpdateTuberMergedTuber checks the write side: the tuber handed to
// the daemon is the merged result - the changed fields new, everything else
// carried over from the read.
func TestMCPUpdateTuberMergedTuber(t *testing.T) {
	f := &fakeDaemon{config: fakeCrudConfig(), statuses: fakeCrudStatuses()}
	callToggleTool(t, crudDial(f), "update_tuber",
		`{"name":"db","local":"15433","tags":["cache"],"enabled":false,"password_auth":"inherit","socks5_user":"bob"}`)

	if len(f.updated) != 1 {
		t.Fatalf("UpdateTuber calls = %d, want 1", len(f.updated))
	}
	got := f.updated[0].tuber
	if got.Name != "db" || got.Local != "15433" || got.Enabled {
		t.Errorf("updated tuber = %+v", got)
	}
	if got.SSH != "u@h:22" || got.Remote != "127.0.0.1:5432" || got.Identity != "id_ed25519" || got.Jump != "bastion:22" {
		t.Errorf("untouched fields changed in the persisted tuber: %+v", got)
	}
	if got.PasswordAuth != nil {
		t.Errorf("inherit must drop the explicit setting, got %v", *got.PasswordAuth)
	}
	if len(got.Tags) != 1 || got.Tags[0] != "cache" {
		t.Errorf("tags = %v, want the replacement list", got.Tags)
	}
}

// TestMCPUpdateTuberConcurrent is the mutation-lock check: tools/call
// requests run in separate goroutines, so two updates of one tuber can
// arrive in parallel, and both must survive. The fake's config read
// stalls long enough that, without the lock, both callers would read the
// same base before either writes - the later PUT would then drop the
// earlier call's field.
func TestMCPUpdateTuberConcurrent(t *testing.T) {
	f := &fakeDaemon{
		config:      fakeCrudConfig(),
		statuses:    fakeCrudStatuses(),
		configDelay: 100 * time.Millisecond,
	}
	s := New(Options{Version: "test-ver", Dial: crudDial(f)})

	calls := []string{
		`{"name":"db","jump":"hop"}`,
		`{"name":"db","socks5_user":"bob"}`,
	}
	var wg sync.WaitGroup
	for _, args := range calls {
		wg.Add(1)
		go func(args string) {
			defer wg.Done()
			res := s.toolUpdateTuber(context.Background(), json.RawMessage(args))
			if res.IsError {
				t.Errorf("parallel update %s failed: %v", args, res.Content)
			}
		}(args)
	}
	wg.Wait()

	if len(f.updated) != 2 {
		t.Fatalf("UpdateTuber calls = %d, want 2", len(f.updated))
	}
	final := f.updated[len(f.updated)-1].tuber
	if final.Jump != "hop" || final.Socks5User != "bob" {
		t.Fatalf("the later PUT lost the earlier call's field: jump=%q socks5_user=%q", final.Jump, final.Socks5User)
	}
}

func TestMCPUpdateTuberCarriesSecretThrough(t *testing.T) {
	f := &fakeDaemon{config: fakeCrudConfig(), statuses: fakeCrudStatuses()}
	resp := callToggleTool(t, crudDial(f), "update_tuber", `{"name":"db","tags":["cache"]}`)

	// The carried-over secret reaches the daemon (the same channel the TUI
	// editor uses) but no byte of the answer: the whole JSON-RPC line is
	// checked, not just the structured view.
	if got := f.updated[0].tuber.Socks5Password; got != "s3cret" {
		t.Fatalf("the tuber sent to the daemon lost the socks5 password: %q", got)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "s3cret") {
		t.Fatal("the tool result leaks the socks5 password")
	}
}

func TestMCPUpdateTuberErrors(t *testing.T) {
	f := &fakeDaemon{config: fakeCrudConfig(), statuses: fakeCrudStatuses()}

	text := toolErrorText(t, callToggleTool(t, crudDial(f), "update_tuber", `{"name":"nope","local":"15433"}`))
	if !strings.Contains(text, `no tuber is named "nope"`) || !strings.Contains(text, "list_tubers") {
		t.Fatalf("unknown-tuber error = %q", text)
	}

	text = toolErrorText(t, callToggleTool(t, crudDial(f), "update_tuber", `{"name":"db","enabled":"yes"}`))
	if !strings.Contains(text, `argument "enabled" must be a boolean`) {
		t.Fatalf("bad-boolean error = %q", text)
	}

	// An empty update (name only) is valid: the merged tuber is sent as is.
	view := crudView(t, callToggleTool(t, crudDial(f), "update_tuber", `{"name":"db"}`))
	if view.SSH != "u@h:22" || !view.Enabled {
		t.Fatalf("a name-only update must round-trip the tuber unchanged: %+v", view)
	}

	// The daemon rejecting the write surfaces as a tool error.
	f.crudErr = fmt.Errorf("daemon: tuber %q: name is empty", "db")
	text = toolErrorText(t, callToggleTool(t, crudDial(f), "update_tuber", `{"name":"db","local":"15433"}`))
	if !strings.Contains(text, "update db") {
		t.Fatalf("daemon rejection error = %q, want it to name the action", text)
	}
}

func TestMCPUpdateTuberPasswordAuth(t *testing.T) {
	cases := map[string]string{
		`{"name":"db","password_auth":"on"}`:      "on",
		`{"name":"db","password_auth":"off"}`:     "off",
		`{"name":"db","password_auth":"inherit"}`: "inherit",
	}
	for args, want := range cases {
		f := &fakeDaemon{config: fakeCrudConfig(), statuses: fakeCrudStatuses()}
		view := crudView(t, callToggleTool(t, crudDial(f), "update_tuber", args))
		if view.PasswordAuth != want {
			t.Errorf("%s: password_auth = %q, want %q", args, view.PasswordAuth, want)
		}
	}
}

// TestMCPUpdateTuberClearsFields mirrors the CLI contract: an empty string
// clears an optional field, exactly like `portato set --jump ""`. The
// required fields stay non-empty, and password_auth clears with its own
// value (inherit) instead.
func TestMCPUpdateTuberClearsFields(t *testing.T) {
	f := &fakeDaemon{config: fakeCrudConfig(), statuses: fakeCrudStatuses()}
	resp := callToggleTool(t, crudDial(f), "update_tuber",
		`{"name":"db","jump":"","identity":"","socks5_user":""}`)
	view := crudView(t, resp)
	if view.Jump != "" || view.Identity != "" || view.Socks5User != "" {
		t.Fatalf("the empty strings must clear the fields: %+v", view)
	}
	got := f.updated[0].tuber
	if got.Jump != "" || got.Identity != "" || got.Socks5User != "" {
		t.Fatalf("the cleared fields must persist empty: %+v", got)
	}
	if got.SSH != "u@h:22" || got.Remote != "127.0.0.1:5432" || len(got.Tags) != 1 || got.Tags[0] != "prod" {
		t.Fatalf("untouched fields changed: %+v", got)
	}

	// The required fields reject the empty string: they have no clear
	// state to go to.
	for _, field := range []string{"ssh", "local"} {
		args := fmt.Sprintf(`{"name":"db","%s":""}`, field)
		text := toolErrorText(t, callToggleTool(t, crudDial(f), "update_tuber", args))
		if !strings.Contains(text, fmt.Sprintf("argument %q is required", field)) {
			t.Errorf("%s: error %q, want the required-argument error", args, text)
		}
	}
	// password_auth clears with inherit, not with the empty string.
	text := toolErrorText(t, callToggleTool(t, crudDial(f), "update_tuber", `{"name":"db","password_auth":""}`))
	if !strings.Contains(text, "must be on, off or inherit") {
		t.Errorf("empty password_auth: error %q, want the enum error", text)
	}
	// An empty remote on a non-dynamic tuber hits the same validation the
	// CLI set hits: remote is a required field there.
	text = toolErrorText(t, callToggleTool(t, crudDial(f), "update_tuber", `{"name":"db","remote":""}`))
	if !strings.Contains(text, `argument "remote" is required for type local`) {
		t.Errorf("empty remote: error %q, want the required-argument error", text)
	}
}

func TestMCPBindGuard(t *testing.T) {
	f := &fakeDaemon{statuses: fakeCrudStatuses()}

	// add_tuber: a bare-port remote on a remote tunnel is refused with the
	// fix named.
	text := toolErrorText(t, callToggleTool(t, crudDial(f), "add_tuber",
		`{"name":"win","type":"remote","ssh":"u@h","local":"3389","remote":"3389"}`))
	for _, want := range []string{"all interfaces", "127.0.0.1:3389", "0.0.0.0:3389", "*:3389"} {
		if !strings.Contains(text, want) {
			t.Errorf("bind-guard error %q missing %q", text, want)
		}
	}
	if len(f.added) != 0 {
		t.Fatal("a refused add must not reach the daemon")
	}

	// An explicit address passes; the wildcard is a choice, not a default.
	callToggleTool(t, crudDial(f), "add_tuber",
		`{"name":"win","type":"remote","ssh":"u@h","local":"3389","remote":"127.0.0.1:3389"}`)
	if len(f.added) != 1 {
		t.Fatal("an explicit loopback bind must be accepted")
	}
	callToggleTool(t, crudDial(f), "add_tuber",
		`{"name":"win2","type":"remote","ssh":"u@h","local":"3390","remote":"0.0.0.0:3389"}`)
	if len(f.added) != 2 {
		t.Fatal("an explicit wildcard bind must be accepted")
	}

	// update_tuber: the guard covers the value the call provides.
	bare := fakeCrudTuber()
	bare.Type = "remote"
	bare.Remote = "3389"
	f = &fakeDaemon{config: &config.Config{Tubers: []config.Tuber{bare}}, statuses: fakeCrudStatuses()}
	text = toolErrorText(t, callToggleTool(t, crudDial(f), "update_tuber", `{"name":"db","remote":"8080"}`))
	if !strings.Contains(text, "all interfaces") {
		t.Fatalf("a bare-port remote argument must be refused: %q", text)
	}
	// A call that does not touch remote leaves the user's own bare-port
	// bind alone (it was not chosen here).
	view := crudView(t, callToggleTool(t, crudDial(f), "update_tuber", `{"name":"db","tags":["x"]}`))
	if view.Remote != "3389" {
		t.Fatalf("an untouched bare-port remote must carry over: %+v", view)
	}
}

func TestMCPDoctor(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(v, filepath.Join(dir, v))
	}
	t.Setenv("PORTATO_SOCKET", filepath.Join(dir, "portato.sock"))
	cfgPath := filepath.Join(dir, "portato", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("tubers: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := New(Options{
		Version:    "test-ver",
		ConfigPath: cfgPath,
		Dial:       crudDial(&fakeDaemon{}),
	})
	res := s.toolDoctor(nil, json.RawMessage(`{}`))
	if res.IsError {
		t.Fatalf("doctor errored: %+v", res.Content)
	}
	var out doctorOutput
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatalf("decode doctor output: %v", err)
	}

	want := doctor.Run(doctor.Options{ConfigPath: cfgPath, Version: "test-ver"})
	if out.Failed != want.Failed {
		t.Errorf("failed = %d, want %d", out.Failed, want.Failed)
	}
	if len(out.Findings) != len(want.Findings) || len(out.Findings) == 0 {
		t.Fatalf("findings = %d, want %d (and never empty)", len(out.Findings), len(want.Findings))
	}
	for i, f := range out.Findings {
		if f != want.Findings[i] {
			t.Errorf("finding %d = %+v, want %+v", i, f, want.Findings[i])
		}
	}

	// The tool takes no arguments: probe included.
	text := toolErrorText(t, callToggleTool(t, crudDial(&fakeDaemon{}), "doctor", `{"probe":true}`))
	if !strings.Contains(text, "unknown argument") {
		t.Fatalf("probe argument = %q, want the unknown-argument rejection", text)
	}
}

// TestMCPDoctorNoDaemon proves the doctor tool answers without a daemon:
// every tunnel tool returns the daemon-down error, but a broken daemon is
// one of doctor's findings, so the tool still answers.
func TestMCPDoctorNoDaemon(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(v, filepath.Join(dir, v))
	}
	t.Setenv("PORTATO_SOCKET", filepath.Join(dir, "portato.sock"))
	cfgPath := filepath.Join(dir, "portato", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("tubers: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dial := func() (DaemonClient, error) {
		return nil, fmt.Errorf("portato daemon is not running")
	}
	resp := callToggleTool(t, dial, "doctor", `{}`)
	payload := crudPayload(t, resp)
	failed, _ := payload["failed"].(float64)
	if failed != 0 {
		t.Logf("failed = %d (the environment may carry real failures; the tool must answer either way)", int(failed))
	}
	raw, _ := json.Marshal(payload)
	if !strings.Contains(string(raw), "daemon") || !strings.Contains(string(raw), "portato daemon") {
		t.Fatalf("the daemon finding must name the fix: %s", raw)
	}
}
