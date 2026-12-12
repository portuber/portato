package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/portuber/portato/internal/config"
	"github.com/portuber/portato/internal/forward"
	routelog "github.com/portuber/portato/internal/log"
)

const (
	protocolLatest = "2025-06-18"
	serverName     = "portato"

	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternalError  = -32603
)

var supportedVersions = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
}

// DaemonClient is the daemon surface the MCP tools use. It is satisfied by
// internal/client.Client and by test fakes; the mutating calls are the same
// ones the CLI enable/disable/restart and add/set commands make.
type DaemonClient interface {
	List() ([]forward.Status, error)
	Logs(name string) ([]routelog.Entry, error)
	Enable(name string) error
	Disable(name string) error
	Restart(name string) error
	Config() (*config.Config, error)
	AddTuber(t config.Tuber) error
	UpdateTuber(name string, t config.Tuber) error
	DaemonVersion() (string, error)
}

// Options configures a Server. ReadOnly drops the mutating tools:
// they are neither registered nor callable, so tools/list carries only the
// read-only ones. ConfigPath feeds the doctor tool; empty means the XDG
// default.
type Options struct {
	In         io.Reader
	Out        io.Writer
	Version    string
	ConfigPath string
	Dial       func() (DaemonClient, error)
	ReadOnly   bool
}

type Server struct {
	in          io.Reader
	out         io.Writer
	version     string
	configPath  string
	dial        func() (DaemonClient, error)
	readonly    bool
	tools       []toolDef
	toolsByName map[string]toolDef

	writeMu sync.Mutex

	// mut serializes the mutating tools' write windows (add's
	// known-check plus POST, update's read-merge-write, each toggle
	// POST): tools/call goroutines run in parallel, and interleaving
	// those windows loses the earlier write's fields. Waits and
	// read-only GETs stay outside, so one slow settle never blocks
	// the rest.
	mut sync.Mutex

	mu                sync.Mutex
	inflight          map[string]context.CancelFunc
	negotiatedVersion string
}

type rpcRequest struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id"`
	Method  string           `json:"method"`
	Params  json.RawMessage  `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type initializeParams struct {
	ProtocolVersion string `json:"protocolVersion"`
}

type initializeResult struct {
	ProtocolVersion string             `json:"protocolVersion"`
	Capabilities    serverCapabilities `json:"capabilities"`
	ServerInfo      serverInfo         `json:"serverInfo"`
}

type serverCapabilities struct {
	Tools *toolsCapability `json:"tools,omitempty"`
}

type toolsCapability struct {
	ListChanged bool `json:"listChanged"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type cancelledParams struct {
	RequestID json.RawMessage `json:"requestId"`
}

func New(opts Options) *Server {
	s := &Server{
		in:                opts.In,
		out:               opts.Out,
		version:           opts.Version,
		configPath:        opts.ConfigPath,
		dial:              opts.Dial,
		readonly:          opts.ReadOnly,
		toolsByName:       make(map[string]toolDef),
		inflight:          make(map[string]context.CancelFunc),
		negotiatedVersion: protocolLatest,
	}
	s.registerTools()
	return s
}

func (s *Server) Serve(ctx context.Context) error {
	type frame struct {
		line []byte
		err  error
	}
	frames := make(chan frame)
	done := make(chan struct{})
	defer close(done)

	go func() {
		br := bufio.NewReader(s.in)
		for {
			line, err := br.ReadBytes('\n')
			select {
			case frames <- frame{line, err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	var wg sync.WaitGroup
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case f := <-frames:
			if len(f.line) > 0 {
				s.handleLine(ctx, f.line, &wg)
			}
			if f.err != nil {
				wg.Wait()
				if errors.Is(f.err, io.EOF) {
					return nil
				}
				return f.err
			}
		}
	}
	s.cancelAll()
	wg.Wait()
	return nil
}

func (s *Server) handleLine(ctx context.Context, raw []byte, wg *sync.WaitGroup) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return
	}

	var req rpcRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		s.writeError(json.RawMessage("null"), codeParseError, "parse error")
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		if req.ID != nil {
			s.writeError(*req.ID, codeInvalidRequest, "invalid request")
		}
		return
	}
	if req.ID == nil {
		s.handleNotification(req)
		return
	}

	id := append(json.RawMessage(nil), (*req.ID)...)
	if req.Method == "initialize" {
		res, rpcErr := s.handleInitialize(req.Params)
		if rpcErr != nil {
			s.writeError(id, rpcErr.Code, rpcErr.Message)
			return
		}
		s.writeResult(id, res)
		return
	}

	idKey := string(bytes.TrimSpace(id))
	reqCtx, cancel := context.WithCancel(ctx)
	s.registerInflight(idKey, cancel)

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer s.finishInflight(idKey, cancel)
		res, rpcErr := s.dispatch(reqCtx, req)
		if reqCtx.Err() != nil {
			return
		}
		if rpcErr != nil {
			s.writeError(id, rpcErr.Code, rpcErr.Message)
			return
		}
		s.writeResult(id, res)
	}()
}

func (s *Server) handleNotification(req rpcRequest) {
	if req.Method != "notifications/cancelled" {
		return
	}
	var p cancelledParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return
	}
	idKey := string(bytes.TrimSpace(p.RequestID))
	if idKey == "" {
		return
	}
	s.mu.Lock()
	cancel, ok := s.inflight[idKey]
	s.mu.Unlock()
	if ok {
		cancel()
	}
}

func (s *Server) dispatch(ctx context.Context, req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return s.handleInitialize(req.Params)
	case "ping":
		return struct{}{}, nil
	case "tools/list":
		return s.handleToolsList(), nil
	case "tools/call":
		return s.handleToolsCall(ctx, req.Params)
	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found: " + req.Method}
	}
}

func (s *Server) handleInitialize(raw json.RawMessage) (any, *rpcError) {
	var p initializeParams
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: "invalid initialize params"}
		}
	}
	ver := negotiateVersion(p.ProtocolVersion)
	s.mu.Lock()
	s.negotiatedVersion = ver
	s.mu.Unlock()

	return initializeResult{
		ProtocolVersion: ver,
		Capabilities: serverCapabilities{
			Tools: &toolsCapability{ListChanged: false},
		},
		ServerInfo: serverInfo{
			Name:    serverName,
			Version: s.version,
		},
	}, nil
}

func negotiateVersion(clientVersion string) string {
	if supportedVersions[clientVersion] {
		return clientVersion
	}
	return protocolLatest
}

// versionWarning is the one-line notice every tool result carries when this
// binary's embedded version differs from the daemon's (Phase 64: a registry
// bundle ships its own copy of the binary, which can be older or newer than
// the daemon it talks to). It is empty when the versions match, when either
// side is not comparable (dev and unstamped builds; the Phase 49 rule), or
// when the daemon is unreachable (the tool's own error already says that).
// The check dials per tools/call, so a daemon that self-updated and
// restarted is re-checked on the next call, not once per session.
func (s *Server) versionWarning() string {
	if !comparableVersion(s.version) {
		return ""
	}
	c, err := s.dial()
	if err != nil {
		return ""
	}
	daemonVer, err := c.DaemonVersion()
	if err != nil || !comparableVersion(daemonVer) {
		return ""
	}
	if strings.TrimPrefix(daemonVer, "v") == strings.TrimPrefix(s.version, "v") {
		return ""
	}
	return fmt.Sprintf("warning: this portato binary (%s) and the daemon (%s) are different releases; update one so both run the same version", s.version, daemonVer)
}

// comparableVersion reports whether v can take part in the version warning.
// Embedded release versions ("1.10.0", with or without the v) can; dev and
// unstamped builds cannot (update.ParseVersion's rule, kept local so the
// server does not import the update checker for one string comparison).
// The v prefix is tolerated at the comparison above: release builds stamp
// both sides from the same bare-semver ldflag, but a custom build stamped
// with a v-prefixed version must not warn against a release daemon.
func comparableVersion(v string) bool {
	return v != "" && v != "dev"
}

func (s *Server) supportsStructured() bool {
	s.mu.Lock()
	ver := s.negotiatedVersion
	s.mu.Unlock()
	return ver >= "2025-06-18"
}

func (s *Server) registerInflight(idKey string, cancel context.CancelFunc) {
	s.mu.Lock()
	s.inflight[idKey] = cancel
	s.mu.Unlock()
}

func (s *Server) finishInflight(idKey string, cancel context.CancelFunc) {
	cancel()
	s.mu.Lock()
	delete(s.inflight, idKey)
	s.mu.Unlock()
}

func (s *Server) cancelAll() {
	s.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.inflight))
	for _, cancel := range s.inflight {
		cancels = append(cancels, cancel)
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (s *Server) writeResult(id json.RawMessage, result any) {
	s.writeResponse(rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	})
}

func (s *Server) writeError(id json.RawMessage, code int, message string) {
	s.writeResponse(rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: message},
	})
}

func (s *Server) writeResponse(resp rpcResponse) {
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	data = append(data, '\n')
	s.writeMu.Lock()
	_, _ = s.out.Write(data)
	s.writeMu.Unlock()
}
