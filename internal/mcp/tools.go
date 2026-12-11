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
)

const (
	defaultLogLines = 50
	maxLogLines     = 200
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
)

func readOnlyAnnotations() *toolAnnotations {
	return &toolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: false,
		IdempotentHint:  true,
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
