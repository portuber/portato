package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/portuber/portato/internal/config"
	"github.com/portuber/portato/internal/doctor"
	"github.com/portuber/portato/internal/health"
)

// The add_tuber / update_tuber / doctor tools. add and update mirror
// `portato add` / `portato set` on purpose - one set of names and validation
// rules, so a user reading the README recognizes both. Neither tool takes
// or returns a secret: there is no socks5_password, SSH password or
// passphrase argument, and the result view has no field for one. A dynamic
// tunnel inherits defaults.socks5_*; if it needs its own, the user sets it
// outside the MCP session.

const (
	passAuthOn       = "on"
	passAuthOff      = "off"
	passAuthInherit  = "inherit"
	crudTypeLocal    = "local"
	crudTypeRemote   = "remote"
	crudTypeDynamic  = "dynamic"
	tuberRemoteField = "remote"
)

// tuberConfigView is the sanitized tuber shape add_tuber and update_tuber
// return: the persisted non-secret fields plus the runtime state. There is
// deliberately no socks5_password field - no tool result carries a secret.
type tuberConfigView struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	SSH          string   `json:"ssh"`
	Local        string   `json:"local"`
	Remote       string   `json:"remote"`
	Identity     string   `json:"identity,omitempty"`
	Jump         string   `json:"jump,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	Enabled      bool     `json:"enabled"`
	PasswordAuth string   `json:"password_auth"`
	Socks5User   string   `json:"socks5_user,omitempty"`
	State        string   `json:"state,omitempty"`
	Error        string   `json:"error,omitempty"`
}

type addTuberOutput struct {
	Tuber tuberConfigView `json:"tuber"`
}

type updateTuberOutput struct {
	Tuber tuberConfigView `json:"tuber"`
}

type doctorOutput struct {
	Findings []doctor.Finding `json:"findings"`
	Failed   int              `json:"failed"`
}

var (
	addTuberInputSchema = json.RawMessage(`{
		"type":"object",
		"properties":{
			"name":{"type":"string","minLength":1,"description":"Name of the new tuber (alphanumeric, dashes, underscores)"},
			"type":{"type":"string","enum":["local","remote","dynamic"],"default":"local","description":"Tunnel type: local (-L), remote (-R) or dynamic (-D, SOCKS5)"},
			"ssh":{"type":"string","minLength":1,"description":"SSH target user@host[:port]; an ~/.ssh/config alias works"},
			"local":{"type":"string","minLength":1,"description":"Local address: a port, host:port, or 0 for a free port"},
			"remote":{"type":"string","description":"Remote target host:port (type local) or the server-side bind host:port (type remote); unused for dynamic. For type remote an explicit host is required - a bare port binds all interfaces"},
			"identity":{"type":"string","description":"Path to a private key (optional, overrides the default identity)"},
			"jump":{"type":"string","description":"ProxyJump hop or comma-chain, user@host[:port] (optional)"},
			"tags":{"type":"array","items":{"type":"string","minLength":1},"description":"Tags for grouping, e.g. [\"db\",\"prod\"] (optional)"},
			"enabled":{"type":"boolean","default":false,"description":"Create the tuber enabled (default false: created disabled)"},
			"password_auth":{"type":"string","enum":["on","off","inherit"],"default":"inherit","description":"SSH password-auth fallback for this tuber (default inherit)"},
			"socks5_user":{"type":"string","description":"SOCKS5 username for type dynamic, overriding defaults (optional; there is no password argument - set SOCKS5 credentials outside the MCP session)"}
		},
		"required":["name","ssh","local"],
		"additionalProperties":false
	}`)

	updateTuberInputSchema = json.RawMessage(`{
		"type":"object",
		"properties":{
			"name":{"type":"string","minLength":1,"description":"Tuber name, one of those listed by list_tubers"},
			"ssh":{"type":"string","minLength":1,"description":"New SSH target user@host[:port]"},
			"local":{"type":"string","minLength":1,"description":"New local address: a port, host:port, or 0 for a free port"},
			"remote":{"type":"string","description":"New remote host:port (type local) or server-side bind host:port (type remote); for type remote an explicit host is required - a bare port binds all interfaces; an empty string is only valid for dynamic, whose remote is unused"},
			"identity":{"type":"string","description":"New private key path (an explicit value is required: pass the default or the ssh-config value to change it back; an empty string clears it, falling back to the default identity)"},
			"jump":{"type":"string","description":"New ProxyJump hop or comma-chain (an empty string clears it)"},
			"tags":{"type":"array","items":{"type":"string","minLength":1},"description":"Replacement tag list (an empty array clears the tags)"},
			"enabled":{"type":"boolean","description":"New enabled state (the daemon starts or stops the tuber accordingly)"},
			"password_auth":{"type":"string","enum":["on","off","inherit"],"description":"SSH password-auth fallback: on, off, or inherit to drop the setting"},
			"socks5_user":{"type":"string","description":"New SOCKS5 username for type dynamic (an empty string clears it, falling back to defaults)"}
		},
		"required":["name"],
		"additionalProperties":false
	}`)

	doctorInputSchema = json.RawMessage(`{"type":"object","additionalProperties":false}`)

	tuberConfigOutputSchema = json.RawMessage(`{
		"type":"object",
		"properties":{
			"tuber":{
				"type":"object",
				"properties":{
					"name":{"type":"string"},
					"type":{"type":"string","enum":["local","remote","dynamic"]},
					"ssh":{"type":"string"},
					"local":{"type":"string"},
					"remote":{"type":"string"},
					"identity":{"type":"string"},
					"jump":{"type":"string"},
					"tags":{"type":"array","items":{"type":"string"}},
					"enabled":{"type":"boolean"},
					"password_auth":{"type":"string","enum":["on","off","inherit"]},
					"socks5_user":{"type":"string"},
					"state":{"type":"string","enum":["off","connecting","connected","reconnecting","error"]},
					"error":{"type":"string"}
				},
				"required":["name","type","ssh","local","remote","enabled","password_auth"]
			}
		},
		"required":["tuber"]
	}`)

	doctorOutputSchema = json.RawMessage(`{
		"type":"object",
		"properties":{
			"findings":{
				"type":"array",
				"items":{
					"type":"object",
					"properties":{
						"check":{"type":"string"},
						"status":{"type":"string","enum":["ok","info","fail"]},
						"detail":{"type":"string"}
					},
					"required":["check","status","detail"]
				}
			},
			"failed":{"type":"integer","minimum":0}
		},
		"required":["findings","failed"]
	}`)
)

// crudAnnotations marks the add and update tools: not read-only, never
// destructive (neither removes data - deleting stays with `portato rm`),
// idempotent only for update, where repeating the same partial update
// converges instead of conflicting.
func crudAnnotations(idempotent bool) *toolAnnotations {
	return &toolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: false,
		IdempotentHint:  idempotent,
		OpenWorldHint:   false,
	}
}

func (s *Server) toolAddTuber(_ context.Context, raw json.RawMessage) callToolResult {
	args, err := decodeArgs(raw, map[string]bool{
		"name": true, "type": true, "ssh": true, "local": true, tuberRemoteField: true,
		"identity": true, "jump": true, "tags": true, "enabled": true,
		"password_auth": true, "socks5_user": true,
	})
	if err != nil {
		return toolError(err.Error())
	}
	t, err := tuberFromAddArgs(args)
	if err != nil {
		return toolError(err.Error())
	}

	c, err := s.dial()
	if err != nil {
		return toolError(err.Error())
	}
	// The known-check and the POST share the mutation lock: two parallel
	// adds of one name cannot both pass the check, and no update's
	// read-merge-write interleaves between them.
	s.mut.Lock()
	defer s.mut.Unlock()
	known, err := tuberKnown(c, t.Name)
	if err != nil {
		return toolError(err.Error())
	}
	if known {
		return toolError(fmt.Sprintf("argument %q: a tuber is already named %q", "name", t.Name))
	}
	if err := c.AddTuber(t); err != nil {
		return toolError(fmt.Sprintf("add %s: %v", t.Name, err))
	}
	return toolJSON(addTuberOutput{Tuber: crudViewWithState(c, t)})
}

func (s *Server) toolUpdateTuber(_ context.Context, raw json.RawMessage) callToolResult {
	args, err := decodeArgs(raw, map[string]bool{
		"name": true, "ssh": true, "local": true, tuberRemoteField: true,
		"identity": true, "jump": true, "tags": true, "enabled": true,
		"password_auth": true, "socks5_user": true,
	})
	if err != nil {
		return toolError(err.Error())
	}
	name, err := decodeRequiredString(args, "name")
	if err != nil {
		return toolError(err.Error())
	}
	patch, err := updatePatchFromArgs(args)
	if err != nil {
		return toolError(err.Error())
	}

	c, err := s.dial()
	if err != nil {
		return toolError(err.Error())
	}
	// The read-merge-write runs under the mutation lock: without it two
	// parallel updates read the same base config and the second PUT
	// silently drops the first's fields. The window against other
	// processes (CLI, TUI, another server) stays - it is the same one
	// `portato set` and the TUI editor have.
	s.mut.Lock()
	defer s.mut.Unlock()
	cfg, err := c.Config()
	if err != nil {
		return toolError(fmt.Sprintf("read config: %v", err))
	}
	var cur *config.Tuber
	for i := range cfg.Tubers {
		if cfg.Tubers[i].Name == name {
			cur = &cfg.Tubers[i]
			break
		}
	}
	if cur == nil {
		return toolError(fmt.Sprintf("argument %q: no tuber is named %q (call list_tubers for the names)", "name", name))
	}
	merged := *cur
	patch.Apply(&merged)
	if err := validateCrudTuber(merged); err != nil {
		return toolError(err.Error())
	}
	// The guard covers only the value this call provides: an existing
	// bare-port bind the caller leaves untouched is the user's own config.
	if patch.Remote != nil {
		if err := bindGuard(merged.Type, *patch.Remote); err != nil {
			return toolError(err.Error())
		}
	}
	if err := c.UpdateTuber(name, merged); err != nil {
		return toolError(fmt.Sprintf("update %s: %v", name, err))
	}
	return toolJSON(updateTuberOutput{Tuber: crudViewWithState(c, merged)})
}

// toolDoctor runs the local setup diagnostics corpus and returns its
// findings - the same ones `portato doctor --json` prints, minus the binary
// identity envelope the CLI adds. No probe: that would open an SSH
// connection to every configured host, and no argument turns it on. The
// corpus is local by design, so unlike the other tools this one does not
// dial the daemon: a broken daemon is one of the findings.
func (s *Server) toolDoctor(_ context.Context, raw json.RawMessage) callToolResult {
	if _, err := decodeArgs(raw, nil); err != nil {
		return toolError(err.Error())
	}
	path := s.configPath
	if path == "" {
		path = config.DefaultPath()
	}
	rep := doctor.Run(doctor.Options{
		ConfigPath: path,
		Version:    s.version,
	})
	return toolJSON(doctorOutput{Findings: rep.Findings, Failed: rep.Failed})
}

// tuberFromAddArgs builds the tuber for add_tuber and runs the same shallow
// validation as `portato add` (the daemon re-validates the prospective
// config before persisting): the required fields, and the bare-port bind
// guard for a remote tunnel.
func tuberFromAddArgs(args map[string]json.RawMessage) (config.Tuber, error) {
	t := config.Tuber{}
	var err error
	if t.Name, err = decodeRequiredString(args, "name"); err != nil {
		return t, err
	}
	if t.SSH, err = decodeRequiredString(args, "ssh"); err != nil {
		return t, err
	}
	if t.Local, err = decodeRequiredString(args, "local"); err != nil {
		return t, err
	}
	t.Type, err = decodeOptionalEnum(args, "type", crudTypeLocal,
		[]string{crudTypeLocal, crudTypeRemote, crudTypeDynamic})
	if err != nil {
		return t, err
	}
	t.Remote, _, err = decodeOptionalString(args, tuberRemoteField)
	if err != nil {
		return t, err
	}
	t.Identity, _, err = decodeOptionalString(args, "identity")
	if err != nil {
		return t, err
	}
	t.Jump, _, err = decodeOptionalString(args, "jump")
	if err != nil {
		return t, err
	}
	tags, hasTags, err := decodeOptionalStringArray(args, "tags")
	if err != nil {
		return t, err
	}
	if hasTags {
		t.Tags = tags
	}
	enabled, _, err := decodeOptionalBool(args, "enabled")
	if err != nil {
		return t, err
	}
	t.Enabled = enabled
	t.PasswordAuth, err = decodeOptionalPassAuth(args, "password_auth")
	if err != nil {
		return t, err
	}
	t.Socks5User, _, err = decodeOptionalString(args, "socks5_user")
	if err != nil {
		return t, err
	}
	if err := validateCrudTuber(t); err != nil {
		return t, err
	}
	if err := bindGuard(t.Type, t.Remote); err != nil {
		return t, err
	}
	return t, nil
}

// updatePatchFromArgs builds the field patch for update_tuber from the
// arguments the caller actually passed: only they land in the patch, so
// untouched fields survive the read-modify-persist by construction.
func updatePatchFromArgs(args map[string]json.RawMessage) (config.TuberPatch, error) {
	var p config.TuberPatch
	var err error
	if p.SSH, err = optStringPtr(args, "ssh"); err != nil {
		return p, err
	}
	if p.Local, err = optStringPtr(args, "local"); err != nil {
		return p, err
	}
	if p.Remote, err = optStringPtr(args, tuberRemoteField); err != nil {
		return p, err
	}
	if p.Identity, err = optStringPtr(args, "identity"); err != nil {
		return p, err
	}
	if p.Jump, err = optStringPtr(args, "jump"); err != nil {
		return p, err
	}
	tags, hasTags, err := decodeOptionalStringArray(args, "tags")
	if err != nil {
		return p, err
	}
	if hasTags {
		p.Tags = &tags
	}
	enabled, hasEnabled, err := decodeOptionalBool(args, "enabled")
	if err != nil {
		return p, err
	}
	if hasEnabled {
		p.Enabled = &enabled
	}
	p.PasswordAuth, err = decodeOptionalPassAuthPatch(args, "password_auth")
	if err != nil {
		return p, err
	}
	if p.Socks5User, err = optStringPtr(args, "socks5_user"); err != nil {
		return p, err
	}
	return p, nil
}

// optStringPtr decodes an optional string argument into a patch pointer:
// nil when absent, a pointer to the value when present.
func optStringPtr(args map[string]json.RawMessage, field string) (*string, error) {
	val, present, err := decodeOptionalString(args, field)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	return &val, nil
}

// validateCrudTuber is the shallow field check `portato add` / `set` make
// before any write: the fields the daemon also requires. Deeper validation
// (name alphabet, duplicate names, the ssh target, tags, jump) is the
// daemon's, surfaced as the tool error text.
func validateCrudTuber(t config.Tuber) error {
	if strings.TrimSpace(t.SSH) == "" {
		return fmt.Errorf("argument %q is required", "ssh")
	}
	if strings.TrimSpace(t.Local) == "" {
		return fmt.Errorf("argument %q is required", "local")
	}
	if t.Type != crudTypeDynamic && strings.TrimSpace(t.Remote) == "" {
		return fmt.Errorf("argument %q is required for type %s", tuberRemoteField, t.Type)
	}
	return nil
}

// bindGuard refuses a bare-port remote for a type remote tunnel: the config
// layer expands it to the all-interfaces wildcard, and a value chosen here
// must pick the bind deliberately. The message names the fix.
func bindGuard(tuberType, remote string) error {
	if tuberType != crudTypeRemote || !config.RemoteBindsWildcard(remote) {
		return nil
	}
	port, ok := config.LocalPort(remote)
	if !ok {
		port = 0
	}
	return fmt.Errorf(
		"argument %q: a bare port binds all interfaces on the SSH server (it means *:%d); "+
			"give an explicit address instead, e.g. 127.0.0.1:%d for loopback or 0.0.0.0:%d for every interface",
		tuberRemoteField, port, port, port)
}

// crudViewWithState renders the sanitized tuber view and, best effort,
// appends the runtime state the daemon reports after the write.
func crudViewWithState(c DaemonClient, t config.Tuber) tuberConfigView {
	view := tuberConfigView{
		Name:         t.Name,
		Type:         t.Type,
		SSH:          t.SSH,
		Local:        t.Local,
		Remote:       t.Remote,
		Identity:     t.Identity,
		Jump:         t.Jump,
		Tags:         t.Tags,
		Enabled:      t.Enabled,
		PasswordAuth: passAuthString(t.PasswordAuth),
		Socks5User:   t.Socks5User,
	}
	if st, err := health.Find(c, t.Name); err == nil {
		view.State = st.State.String()
		view.Error = st.Error
	}
	return view
}

// passAuthString renders the tri-state for results: "on", "off" or
// "inherit".
func passAuthString(pa *bool) string {
	switch {
	case pa == nil:
		return passAuthInherit
	case *pa:
		return passAuthOn
	default:
		return passAuthOff
	}
}

// decodeOptionalPassAuth decodes the password_auth argument for add_tuber:
// nil when absent, the explicit value otherwise ("inherit" maps to nil,
// dropping the setting).
func decodeOptionalPassAuth(args map[string]json.RawMessage, field string) (*bool, error) {
	patch, err := decodeOptionalPassAuthPatch(args, field)
	if err != nil {
		return nil, err
	}
	return patch.Value, nil
}

// decodeOptionalPassAuthPatch decodes the password_auth argument into the
// patch tri-state: Set distinguishes "not passed" from "set to inherit".
func decodeOptionalPassAuthPatch(args map[string]json.RawMessage, field string) (config.PassAuthPatch, error) {
	val, present, err := decodeOptionalString(args, field)
	if err != nil || !present {
		return config.PassAuthPatch{}, err
	}
	switch val {
	case passAuthOn, passAuthOff, passAuthInherit:
	default:
		return config.PassAuthPatch{}, fmt.Errorf("argument %q must be on, off or inherit", field)
	}
	v, err := config.ParsePassAuth(val)
	if err != nil {
		return config.PassAuthPatch{}, fmt.Errorf("argument %q: %v", field, err)
	}
	return config.PassAuthPatch{Set: true, Value: v}, nil
}

// decodeOptionalEnum decodes an optional string argument restricted to the
// given values, returning def when absent.
func decodeOptionalEnum(args map[string]json.RawMessage, field, def string, allowed []string) (string, error) {
	if _, ok := args[field]; !ok {
		return def, nil
	}
	val, err := decodeRequiredString(args, field)
	if err != nil {
		return "", err
	}
	for _, a := range allowed {
		if val == a {
			return val, nil
		}
	}
	return "", fmt.Errorf("argument %q must be one of %s", field, strings.Join(allowed, ", "))
}

// decodeOptionalBool decodes an optional boolean argument, reporting
// whether it was present. An explicit null is an error: Unmarshal would
// silently leave the zero value and read as a disable.
func decodeOptionalBool(args map[string]json.RawMessage, field string) (bool, bool, error) {
	raw, ok := args[field]
	if !ok {
		return false, false, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false, true, fmt.Errorf("argument %q must be a boolean", field)
	}
	var v bool
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return false, true, fmt.Errorf("argument %q must be a boolean", field)
	}
	return v, true, nil
}

// decodeOptionalStringArray decodes an optional array-of-strings argument
// (the tags), reporting whether it was present. Empty tags are rejected -
// each one is a filter token - and so is an explicit null, which would
// otherwise decode as an empty list and clear them.
func decodeOptionalStringArray(args map[string]json.RawMessage, field string) ([]string, bool, error) {
	raw, ok := args[field]
	if !ok {
		return nil, false, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, true, fmt.Errorf("argument %q must be an array of strings", field)
	}
	var vals []string
	if err := json.Unmarshal(trimmed, &vals); err != nil {
		return nil, true, fmt.Errorf("argument %q must be an array of strings", field)
	}
	for _, v := range vals {
		if strings.TrimSpace(v) == "" {
			return nil, true, fmt.Errorf("argument %q must not contain empty items", field)
		}
	}
	return vals, true, nil
}
