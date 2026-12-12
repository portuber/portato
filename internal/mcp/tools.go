package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/portuber/portato/internal/forward"
	"github.com/portuber/portato/internal/health"
)

const (
	defaultLogLines = 50
	maxLogLines     = 200

	defaultWaitSeconds = 15
	maxWaitSeconds     = 60
)

type toolDef struct {
	Name         string
	Description  string
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
	Annotations  *toolAnnotations
	Handler      func(ctx context.Context, args json.RawMessage) callToolResult
}

type toolWire struct {
	Name         string           `json:"name"`
	Description  string           `json:"description,omitempty"`
	InputSchema  json.RawMessage  `json:"inputSchema"`
	OutputSchema json.RawMessage  `json:"outputSchema,omitempty"`
	Annotations  *toolAnnotations `json:"annotations,omitempty"`
}

type toolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

type listToolsResult struct {
	Tools []toolWire `json:"tools"`
}

type callToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type callToolResult struct {
	Content           []textContent `json:"content"`
	StructuredContent any           `json:"structuredContent,omitempty"`
	IsError           bool          `json:"isError,omitempty"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type tuberView struct {
	Name               string   `json:"name"`
	Type               string   `json:"type"`
	Local              string   `json:"local"`
	Remote             string   `json:"remote"`
	State              string   `json:"state"`
	Error              string   `json:"error,omitempty"`
	Tags               []string `json:"tags,omitempty"`
	PendingHost        string   `json:"pending_host,omitempty"`
	PendingFingerprint string   `json:"pending_fingerprint,omitempty"`
}

type listTubersOutput struct {
	Tubers []tuberView `json:"tubers"`
}

type logEntryView struct {
	Time  time.Time `json:"time"`
	Level string    `json:"level"`
	Msg   string    `json:"msg"`
	Attrs string    `json:"attrs,omitempty"`
}

type getTuberLogsOutput struct {
	Lines []logEntryView `json:"lines"`
}

// toggleResult is the per-tuber answer of the toggle tools: the state the
// tuber settled into and why the wait ended (outcome), the error text when
// the dial fails, and the pending host key with the TUI hint when a host-key
// decision blocks the tuber.
type toggleResult struct {
	Name               string `json:"name"`
	State              string `json:"state"`
	Outcome            string `json:"outcome"`
	Error              string `json:"error,omitempty"`
	PendingHost        string `json:"pending_host,omitempty"`
	PendingFingerprint string `json:"pending_fingerprint,omitempty"`
	Hint               string `json:"hint,omitempty"`
}

type toggleOutput struct {
	Tubers []toggleResult `json:"tubers"`
}

var (
	listTubersInputSchema  = json.RawMessage(`{"type":"object","additionalProperties":false}`)
	listTubersOutputSchema = json.RawMessage(`{
		"type":"object",
		"properties":{
			"tubers":{
				"type":"array",
				"items":{
					"type":"object",
					"properties":{
						"name":{"type":"string"},
						"type":{"type":"string"},
						"local":{"type":"string"},
						"remote":{"type":"string"},
						"state":{"type":"string"},
						"error":{"type":"string"},
						"tags":{"type":"array","items":{"type":"string"}},
						"pending_host":{"type":"string"},
						"pending_fingerprint":{"type":"string"}
					},
					"required":["name","type","local","remote","state"]
				}
			}
		},
		"required":["tubers"]
	}`)

	getTuberLogsInputSchema = json.RawMessage(`{
		"type":"object",
		"properties":{
			"name":{"type":"string","minLength":1,"description":"Tuber name, one of those listed by list_tubers"},
			"lines":{"type":"integer","minimum":1,"maximum":200,"default":50,"description":"Maximum number of recent log lines (default 50, max 200)"}
		},
		"required":["name"],
		"additionalProperties":false
	}`)
	getTuberLogsOutputSchema = json.RawMessage(`{
		"type":"object",
		"properties":{
			"lines":{
				"type":"array",
				"items":{
					"type":"object",
					"properties":{
						"time":{"type":"string"},
						"level":{"type":"string"},
						"msg":{"type":"string"},
						"attrs":{"type":"string"}
					},
					"required":["time","level","msg"]
				}
			}
		},
		"required":["lines"]
	}`)

	toggleWaitInputSchema = json.RawMessage(`{
		"type":"object",
		"properties":{
			"name":{"type":"string","minLength":1,"description":"Tuber name, one of those listed by list_tubers"},
			"tag":{"type":"string","minLength":1,"description":"Act on every tuber that carries this tag"},
			"wait_seconds":{"type":"integer","minimum":1,"maximum":60,"default":15,"description":"How long to wait for the settled state after the call (default 15, max 60)"}
		},
		"oneOf":[{"required":["name"]},{"required":["tag"]}],
		"additionalProperties":false
	}`)

	disableTuberInputSchema = json.RawMessage(`{
		"type":"object",
		"properties":{
			"name":{"type":"string","minLength":1,"description":"Tuber name, one of those listed by list_tubers"},
			"tag":{"type":"string","minLength":1,"description":"Act on every tuber that carries this tag"}
		},
		"oneOf":[{"required":["name"]},{"required":["tag"]}],
		"additionalProperties":false
	}`)

	toggleOutputSchema = json.RawMessage(`{
		"type":"object",
		"properties":{
			"tubers":{
				"type":"array",
				"items":{
					"type":"object",
					"properties":{
						"name":{"type":"string"},
						"state":{"type":"string","enum":["off","connecting","connected","reconnecting","error"]},
						"outcome":{"type":"string","enum":["connected","timeout","pending-host","off"]},
						"error":{"type":"string"},
						"pending_host":{"type":"string"},
						"pending_fingerprint":{"type":"string"},
						"hint":{"type":"string"}
					},
					"required":["name","state","outcome"]
				}
			}
		},
		"required":["tubers"]
	}`)
)

func readOnlyAnnotations() *toolAnnotations {
	return &toolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: false,
		IdempotentHint:  true,
		OpenWorldHint:   false,
	}
}

// toggleAnnotations marks the toggle tools: not read-only, never destructive,
// idempotent only where repeating is a no-op (enable and disable;
// a restart is a real state transition).
func toggleAnnotations(idempotent bool) *toolAnnotations {
	return &toolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: false,
		IdempotentHint:  idempotent,
		OpenWorldHint:   false,
	}
}

func (s *Server) registerTools() {
	defs := []toolDef{
		{
			Name:         "list_tubers",
			Description:  "List all configured SSH port-forwarding tubers and their current status from the running portato daemon.",
			InputSchema:  compactJSON(listTubersInputSchema),
			OutputSchema: compactJSON(listTubersOutputSchema),
			Annotations:  readOnlyAnnotations(),
			Handler:      s.toolListTubers,
		},
		{
			Name:         "get_tuber_logs",
			Description:  "Return recent Info-and-above log lines for a single tuber from the running portato daemon.",
			InputSchema:  compactJSON(getTuberLogsInputSchema),
			OutputSchema: compactJSON(getTuberLogsOutputSchema),
			Annotations:  readOnlyAnnotations(),
			Handler:      s.toolGetTuberLogs,
		},
		{
			Name:         "doctor",
			Description:  "Diagnose the local portato setup and return the findings: config validity, identity keys and ssh-agent, known_hosts, daemon reachability and socket permissions, autostart, logs, the update state. The same checks as `portato doctor --json`; no SSH connections are made. A failed check does not fail the call - read the findings.",
			InputSchema:  compactJSON(doctorInputSchema),
			OutputSchema: compactJSON(doctorOutputSchema),
			Annotations:  readOnlyAnnotations(),
			Handler:      s.toolDoctor,
		},
	}
	if !s.readonly {
		defs = append(defs,
			toolDef{
				Name:         "enable_tuber",
				Description:  "Enable a tuber, or every tuber with a tag, on the running portato daemon, then wait until it is connected, an unknown host key is pending, or wait_seconds pass. The enabled state is saved to config.yaml. Pass exactly one of name or tag.",
				InputSchema:  compactJSON(toggleWaitInputSchema),
				OutputSchema: compactJSON(toggleOutputSchema),
				Annotations:  toggleAnnotations(true),
				Handler:      s.toolEnableTuber,
			},
			toolDef{
				Name:         "disable_tuber",
				Description:  "Disable a tuber, or every tuber with a tag, on the running portato daemon and return its off state. The disabled state is saved to config.yaml. Pass exactly one of name or tag.",
				InputSchema:  compactJSON(disableTuberInputSchema),
				OutputSchema: compactJSON(toggleOutputSchema),
				Annotations:  toggleAnnotations(true),
				Handler:      s.toolDisableTuber,
			},
			toolDef{
				Name:         "restart_tuber",
				Description:  "Restart a tuber, or every tuber with a tag, on the running portato daemon and wait for the settled state like enable_tuber. config.yaml is not written. Pass exactly one of name or tag.",
				InputSchema:  compactJSON(toggleWaitInputSchema),
				OutputSchema: compactJSON(toggleOutputSchema),
				Annotations:  toggleAnnotations(false),
				Handler:      s.toolRestartTuber,
			},
			toolDef{
				Name:         "add_tuber",
				Description:  "Create a tuber in config.yaml from the arguments and apply it on the running portato daemon (created disabled unless enabled is true). Mirrors `portato add`. There is no socks5_password argument: set SOCKS5 credentials outside the MCP session.",
				InputSchema:  compactJSON(addTuberInputSchema),
				OutputSchema: compactJSON(tuberConfigOutputSchema),
				Annotations:  crudAnnotations(false),
				Handler:      s.toolAddTuber,
			},
			toolDef{
				Name:         "update_tuber",
				Description:  "Change the given fields of an existing tuber on the running portato daemon: read-modify-persist, so every untouched field carries over (socks5 credentials included, and no secret is ever returned). Mirrors `portato set`. For a remote tunnel the remote argument must be an explicit host:port - a bare port binds all interfaces.",
				InputSchema:  compactJSON(updateTuberInputSchema),
				OutputSchema: compactJSON(tuberConfigOutputSchema),
				Annotations:  crudAnnotations(true),
				Handler:      s.toolUpdateTuber,
			},
		)
	}
	s.tools = defs
	for _, d := range defs {
		s.toolsByName[d.Name] = d
	}
}

func compactJSON(raw json.RawMessage) json.RawMessage {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return raw
	}
	return buf.Bytes()
}

func (s *Server) handleToolsList() listToolsResult {
	structured := s.supportsStructured()
	out := make([]toolWire, 0, len(s.tools))
	for _, t := range s.tools {
		w := toolWire{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.InputSchema,
			Annotations: t.Annotations,
		}
		if structured {
			w.OutputSchema = t.OutputSchema
		}
		out = append(out, w)
	}
	return listToolsResult{Tools: out}
}

func (s *Server) handleToolsCall(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var p callToolParams
	if err := json.Unmarshal(raw, &p); err != nil || p.Name == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: "invalid tools/call params"}
	}
	t, ok := s.toolsByName[p.Name]
	if !ok {
		return nil, &rpcError{Code: codeInvalidParams, Message: "unknown tool: " + p.Name}
	}
	res := t.Handler(ctx, p.Arguments)
	if warn := s.versionWarning(); warn != "" {
		res.Content = append([]textContent{{Type: "text", Text: warn}}, res.Content...)
	}
	if !s.supportsStructured() {
		res.StructuredContent = nil
	}
	return res, nil
}

func (s *Server) toolListTubers(_ context.Context, raw json.RawMessage) callToolResult {
	if _, err := decodeArgs(raw, nil); err != nil {
		return toolError(err.Error())
	}
	c, err := s.dial()
	if err != nil {
		return toolError(err.Error())
	}
	statuses, err := c.List()
	if err != nil {
		return toolError(err.Error())
	}
	views := make([]tuberView, 0, len(statuses))
	for _, st := range statuses {
		views = append(views, statusToView(st))
	}
	return toolJSON(listTubersOutput{Tubers: views})
}

func statusToView(st forward.Status) tuberView {
	return tuberView{
		Name:               st.Name,
		Type:               st.Type,
		Local:              st.Local,
		Remote:             st.Remote,
		State:              st.State.String(),
		Error:              st.Error,
		Tags:               st.Tags,
		PendingHost:        st.PendingHost,
		PendingFingerprint: st.PendingFingerprint,
	}
}

func (s *Server) toolGetTuberLogs(_ context.Context, raw json.RawMessage) callToolResult {
	args, err := decodeArgs(raw, map[string]bool{"name": true, "lines": true})
	if err != nil {
		return toolError(err.Error())
	}
	name, err := decodeRequiredString(args, "name")
	if err != nil {
		return toolError(err.Error())
	}
	limit, err := decodeOptionalLines(args)
	if err != nil {
		return toolError(err.Error())
	}

	c, err := s.dial()
	if err != nil {
		return toolError(err.Error())
	}
	known, err := tuberKnown(c, name)
	if err != nil {
		return toolError(err.Error())
	}
	if !known {
		return toolError(fmt.Sprintf("argument %q: no tuber is named %q (call list_tubers for the names)", "name", name))
	}
	entries, err := c.Logs(name)
	if err != nil {
		return toolError(err.Error())
	}

	filtered := make([]logEntryView, 0, len(entries))
	for _, e := range entries {
		if e.Level < slog.LevelInfo {
			continue
		}
		filtered = append(filtered, logEntryView{
			Time:  e.Time,
			Level: e.Level.String(),
			Msg:   e.Msg,
			Attrs: e.Attrs,
		})
	}
	if len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	return toolJSON(getTuberLogsOutput{Lines: filtered})
}

type toggleAction int

const (
	actionEnable toggleAction = iota
	actionDisable
	actionRestart
)

var actionVerbs = [...]string{actionEnable: "enable", actionDisable: "disable", actionRestart: "restart"}

func (s *Server) toolEnableTuber(ctx context.Context, raw json.RawMessage) callToolResult {
	return s.runToggle(ctx, raw, actionEnable)
}

func (s *Server) toolDisableTuber(ctx context.Context, raw json.RawMessage) callToolResult {
	return s.runToggle(ctx, raw, actionDisable)
}

func (s *Server) toolRestartTuber(ctx context.Context, raw json.RawMessage) callToolResult {
	return s.runToggle(ctx, raw, actionRestart)
}

// decodeToggleArgs validates the shared name-or-tag contract and the wait
// budget: exactly one of name or tag (the CLI enable/disable/restart
// contract), wait_seconds only on the waiting tools (default 15, capped at
// 60).
func decodeToggleArgs(raw json.RawMessage, action toggleAction) (name, tag string, waitSeconds int, err error) {
	allowed := map[string]bool{"name": true, "tag": true}
	if action != actionDisable {
		allowed["wait_seconds"] = true
	}
	args, err := decodeArgs(raw, allowed)
	if err != nil {
		return "", "", 0, err
	}
	name, hasName, err := decodeOptionalString(args, "name")
	if err != nil {
		return "", "", 0, err
	}
	tag, hasTag, err := decodeOptionalString(args, "tag")
	if err != nil {
		return "", "", 0, err
	}
	switch {
	case hasName && hasTag:
		return "", "", 0, fmt.Errorf(`argument "name"/"tag": pass exactly one, not both`)
	case !hasName && !hasTag:
		return "", "", 0, fmt.Errorf(`argument "name"/"tag": one of them is required`)
	}
	if action == actionDisable {
		return name, tag, 0, nil
	}
	waitSeconds, err = decodeOptionalSeconds(args)
	if err != nil {
		return "", "", 0, err
	}
	return name, tag, waitSeconds, nil
}

// runToggle is the shared body of the three toggle tools: strict argument
// decode, exactly one of name or tag, one daemon call per tuber, and the
// settled state per tuber. A canceled request stops the batch mid-way -
// the answer is undeliverable, so the remaining calls must not fire.
func (s *Server) runToggle(ctx context.Context, raw json.RawMessage, action toggleAction) callToolResult {
	name, tag, waitSeconds, err := decodeToggleArgs(raw, action)
	if err != nil {
		return toolError(err.Error())
	}

	c, err := s.dial()
	if err != nil {
		return toolError(err.Error())
	}
	names, err := toggleTargets(c, name, tag)
	if err != nil {
		return toolError(err.Error())
	}

	results := make([]toggleResult, 0, len(names))
	for _, n := range names {
		// A canceled request (notifications/cancelled, or the server
		// shutting down) stops the batch: the answer is already
		// undeliverable, so no more side effects may leave either.
		if ctx.Err() != nil {
			break
		}
		if err := s.lockedToggle(c, action, n); err != nil {
			return toolError(err.Error())
		}
		entry, err := toggleSettled(ctx, c, action, n, waitSeconds)
		if err != nil {
			return toolError(err.Error())
		}
		results = append(results, entry)
	}
	return toolJSON(toggleOutput{Tubers: results})
}

// lockedToggle performs one toggle POST under the mutation lock, so it
// cannot interleave with an update's read-merge-write in another
// tools/call goroutine. The settle wait that follows stays outside: a
// slow batch must not hold up every other mutating tool.
func (s *Server) lockedToggle(c DaemonClient, action toggleAction, name string) error {
	s.mut.Lock()
	defer s.mut.Unlock()
	return toggleCall(c, action, name)
}

// toggleCall performs the daemon call for one tuber. The daemon owns the
// persistence: enable and disable save config.yaml, restart does not.
func toggleCall(c DaemonClient, action toggleAction, name string) error {
	var err error
	switch action {
	case actionEnable:
		err = c.Enable(name)
	case actionDisable:
		err = c.Disable(name)
	case actionRestart:
		err = c.Restart(name)
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w", actionVerbs[action], name, err)
	}
	return nil
}

// toggleTargets resolves the name-or-tag argument into the tuber names to
// act on, mirroring the CLI's exactly-one-of contract: a name must exist (a
// misspelling is a tool error that names the argument), a tag must match at
// least one tuber (case-insensitive exact, like the CLI --tag and the TUI
// #tag filter), and a tag acts on every tuber that carries it.
func toggleTargets(c DaemonClient, name, tag string) ([]string, error) {
	statuses, err := c.List()
	if err != nil {
		return nil, err
	}
	if name != "" {
		for _, st := range statuses {
			if st.Name == name {
				return []string{name}, nil
			}
		}
		return nil, fmt.Errorf("argument %q: no tuber is named %q (call list_tubers for the names)", "name", name)
	}
	want := strings.ToLower(strings.TrimSpace(tag))
	var names []string
	for _, st := range statuses {
		for _, t := range st.Tags {
			if strings.ToLower(t) == want {
				names = append(names, st.Name)
				break
			}
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("argument %q: no tuber carries tag %q (call list_tubers for the tags)", "tag", tag)
	}
	return names, nil
}

// toggleSettled reports the per-tuber answer. disable returns the off state
// (the daemon's Disable is synchronous); enable and restart wait through
// health.WaitSettled until the tuber is connected, a host-key decision is
// pending, or wait_seconds pass. A pending host key is reported with its
// fingerprint and left to the TUI; no tool accepts a key.
func toggleSettled(ctx context.Context, c DaemonClient, action toggleAction, name string, waitSeconds int) (toggleResult, error) {
	if action == actionDisable {
		st, err := health.Find(c, name)
		if err != nil {
			return toggleResult{}, fmt.Errorf("list tubers: %w", err)
		}
		return toggleResult{Name: name, State: st.State.String(), Outcome: "off", Error: st.Error}, nil
	}
	res, err := health.WaitSettled(ctx, c, name, time.Duration(waitSeconds)*time.Second)
	if err != nil {
		return toggleResult{}, fmt.Errorf("wait for %s: %w", name, err)
	}
	entry := toggleResult{
		Name:    name,
		State:   res.Status.State.String(),
		Outcome: res.Outcome.String(),
		Error:   res.Status.Error,
	}
	if res.Status.PendingHost != "" {
		entry.PendingHost = res.Status.PendingHost
		entry.PendingFingerprint = res.Status.PendingFingerprint
		entry.Hint = "unknown host key: accept it in the portato TUI (run portato attach and select the tuber); no MCP tool accepts host keys"
	}
	return entry, nil
}

func tuberKnown(c DaemonClient, name string) (bool, error) {
	statuses, err := c.List()
	if err != nil {
		return false, err
	}
	for _, st := range statuses {
		if st.Name == name {
			return true, nil
		}
	}
	return false, nil
}

func decodeArgs(raw json.RawMessage, allowed map[string]bool) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]json.RawMessage{}, nil
	}
	if trimmed[0] != '{' {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	for k := range m {
		if !allowed[k] {
			return nil, fmt.Errorf("unknown argument %q", k)
		}
	}
	return m, nil
}

func decodeRequiredString(args map[string]json.RawMessage, field string) (string, error) {
	raw, ok := args[field]
	if !ok {
		return "", fmt.Errorf("missing required argument %q", field)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", fmt.Errorf("argument %q must be a non-empty string", field)
	}
	var val string
	if err := json.Unmarshal(trimmed, &val); err != nil {
		return "", fmt.Errorf("argument %q must be a non-empty string", field)
	}
	if strings.TrimSpace(val) == "" {
		return "", fmt.Errorf("argument %q must be a non-empty string", field)
	}
	return val, nil
}

func decodeOptionalLines(args map[string]json.RawMessage) (int, error) {
	raw, ok := args["lines"]
	if !ok {
		return defaultLogLines, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, fmt.Errorf("argument %q must be a positive integer", "lines")
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err != nil || n < 1 {
		return 0, fmt.Errorf("argument %q must be a positive integer", "lines")
	}
	if n > maxLogLines {
		n = maxLogLines
	}
	return n, nil
}

// decodeOptionalString decodes an optional string argument, reporting
// whether it was present. An empty string is a valid value: update_tuber
// clears an optional field with it, mirroring `portato set --jump ""`.
// The strict non-empty contract stays with decodeRequiredString.
func decodeOptionalString(args map[string]json.RawMessage, field string) (string, bool, error) {
	raw, ok := args[field]
	if !ok {
		return "", false, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false, fmt.Errorf("argument %q must be a string", field)
	}
	var val string
	if err := json.Unmarshal(trimmed, &val); err != nil {
		return "", false, fmt.Errorf("argument %q must be a string", field)
	}
	return val, true, nil
}

// decodeOptionalSeconds decodes the optional wait_seconds argument: default
// 15, 1..60, values above the cap clamped to it (the get_tuber_logs lines
// pattern). A present-but-invalid value is an error naming the argument.
func decodeOptionalSeconds(args map[string]json.RawMessage) (int, error) {
	raw, ok := args["wait_seconds"]
	if !ok {
		return defaultWaitSeconds, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, fmt.Errorf("argument %q must be a positive integer", "wait_seconds")
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err != nil || n < 1 {
		return 0, fmt.Errorf("argument %q must be a positive integer", "wait_seconds")
	}
	if n > maxWaitSeconds {
		n = maxWaitSeconds
	}
	return n, nil
}

func toolError(msg string) callToolResult {
	return callToolResult{
		Content: []textContent{{Type: "text", Text: msg}},
		IsError: true,
	}
}

func toolJSON(v any) callToolResult {
	b, err := json.Marshal(v)
	if err != nil {
		return toolError(err.Error())
	}
	return callToolResult{
		Content:           []textContent{{Type: "text", Text: string(b)}},
		StructuredContent: v,
	}
}
