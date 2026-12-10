package daemon

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/portuber/portato/internal/config"
	"github.com/portuber/portato/internal/daemon/transport"
	"github.com/portuber/portato/internal/forward"
	"github.com/portuber/portato/internal/ipctoken"
	routelog "github.com/portuber/portato/internal/log"
	"github.com/portuber/portato/internal/secret"
)

const shutdownTimeout = 10 * time.Second

// ipcTokenDisabled, when true, makes New build a server that does not generate
// or enforce the IPC bearer token — the --ipc-token off escape hatch
// (PORTATO_NO_IPC_TOKEN=1). Default false: production authenticates IPC. Set
// once from the root command before New runs.
var ipcTokenDisabled bool

// SetIpcTokenDisabled toggles the escape hatch. Intended to be called once
// from the root command's daemon run when --ipc-token off / the env var is set.
func SetIpcTokenDisabled(disabled bool) { ipcTokenDisabled = disabled }

// daemonVersion is the build version GET /healthz reports. Set by the cmd
// package (which owns the ldflags-stamped value) before the daemon starts;
// the "dev" fallback keeps test servers and `go run` builds honest.
var daemonVersion = "dev"

// SetVersion installs the version string served by GET /healthz.
func SetVersion(v string) { daemonVersion = v }

// tuberer is the subset of *forward.Engine the server depends on. Kept
// unexported so the concrete Engine stays the production type while tests
// can substitute a fake (the SSH path itself is covered in the forward pkg).
type tuberer interface {
	List() []forward.Status
	Enable(name string) error
	Disable(name string) error
	Restart(name string) error
	Reload(*config.Config)
	StartEnabled()
	// StartEnabledWith starts enabled tubers, reusing pre-bound listeners
	// handed in during a standalone->daemon hand-off (Phase 16) where present
	// and binding normally for the rest.
	StartEnabledWith(adopted map[string]net.Listener)
	StopAll()
	// Subscribe returns a channel that fires on every tuber state change
	// plus an unsubscribe func. Drives the GET /events SSE stream (Phase 9).
	Subscribe() (<-chan struct{}, func())
}

// Server is the background daemon: it owns the tuber Engine and exposes it
// over an HTTP server bound to a unix-domain socket (SPEC §6).
type Server struct {
	engine     tuberer
	cfg        *config.Config
	cfgPath    string
	socketPath string
	markerPath string
	// lockFile is the held-open single-instance flock (Phase 22). nil on
	// platforms without flock, or before Start acquires it. Closed in Shutdown.
	lockFile *os.File
	// activated reports whether the listening socket was handed in by a service
	// manager (systemd LISTEN_FDS) rather than self-bound. When true, cleanup
	// leaves the socket file in place (the service manager owns it), and
	// ensureNotRunning skipped unlinking it during New.
	activated bool
	// activatedListeners are the service-manager-provided listeners (parsed
	// once in New, before ensureNotRunning, so that stale-marker cleanup does
	// not unlink the socket systemd handed us). Start consumes the first; the
	// rest are released. nil/empty when not running under socket activation.
	activatedListeners []net.Listener
	log                *slog.Logger
	logs               *routelog.Ring
	// secrets caches identity passphrases for the engine's dials (and persists
	// them to the OS keyring when cfg.Defaults.IdentityPassphraseStore is on).
	// It is the forward.PassphraseProvider injected into the engine and the
	// store the passphrase handler writes to. nil only in handler tests that
	// build a server without the engine/provider path.
	secrets *secret.Store
	// passwords caches SSH account passwords for the engine's dials (Phase 35),
	// keyed by "password:<user>@<host>:<port>", and persists them to the OS
	// keyring when cfg.Defaults.SSHPasswordStore is on. It is the
	// forward.PasswordProvider injected into the engine and the store the
	// password handler writes to. nil only in handler tests.
	passwords *secret.Store

	// ipcToken controls whether Start generates and enforces a bearer token.
	// Set on the production server from the escape-hatch flag; the test helper
	// leaves it false so existing handler tests run without auth.
	ipcToken bool
	// token is the bearer token once Start has generated it; "" means no auth
	// (routes wraps in authmw only when non-empty).
	token string
	// tokenPath is where the token file is written/removed, next to the socket.
	tokenPath string

	// adopted holds pre-bound local listeners handed in by the standalone via
	// --listen-fds at spawn (Phase 16). Start feeds them to the engine so the
	// local ports never go down across the hand-off; nil for a normal start.
	adopted map[string]net.Listener

	// watcher auto-reloads the config when config.yaml changes on disk
	// (Phase 28). nil on servers built via newServer (tests); set in New so
	// only the production daemon watches. Started in Start, stopped in Shutdown.
	watcher *watcher

	// updater is the phase-49 background update poll (consent-gated, 24h
	// TTL). nil on servers built via newServer (tests); started in Start.
	updater *updateChecker

	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	srv      *http.Server
	listener net.Listener

	shutdownOnce sync.Once
}

// New prepares a daemon for cfg/cfgPath: it resolves the socket path (a
// runtime location, or the --socket override) and the stable discovery marker
// path, and refuses to start if another live daemon holds them (stale markers
// are cleaned).
func New(cfg *config.Config, cfgPath string, log *slog.Logger, ring *routelog.Ring) (*Server, error) {
	if log == nil {
		log = slog.Default()
	}
	// Acquire the single-instance flock before anything else: two daemons
	// started at once would otherwise both pass the marker check (neither has
	// written one yet) and fight over the socket. The lock is crash-safe
	// (released when this process exits) and held for the daemon's lifetime.
	lockPath, err := LockPath()
	if err != nil {
		return nil, fmt.Errorf("resolve lock path: %w", err)
	}
	lockF, err := acquireInstanceLock(lockPath)
	if err != nil {
		return nil, err
	}
	activatedListeners, err := activationListeners()
	if err != nil {
		_ = lockF.Close()
		return nil, fmt.Errorf("socket activation: %w", err)
	}
	// releaseOnErr frees every resource acquired so far if a later step fails.
	releaseOnErr := func() {
		if lockF != nil {
			_ = lockF.Close()
		}
		for _, ln := range activatedListeners {
			_ = ln.Close()
		}
	}

	socketPath, err := resolveListenSocket()
	if err != nil {
		releaseOnErr()
		return nil, fmt.Errorf("resolve socket path: %w", err)
	}
	markerPath, err := DiscoveryPath()
	if err != nil {
		releaseOnErr()
		return nil, fmt.Errorf("resolve discovery path: %w", err)
	}
	// Detect socket activation BEFORE stale-marker cleanup: if a service
	// manager handed us a listening socket, ensureNotRunning must NOT unlink it
	// (the manager owns the file — removing it leaves the daemon serving on an
	// orphaned inode no client can reach).
	activated := len(activatedListeners) > 0
	if err := ensureNotRunning(markerPath, socketPath, activated); err != nil {
		releaseOnErr()
		return nil, err
	}
	s := newServer(nil, cfg, cfgPath, socketPath, markerPath, log, ring)
	s.lockFile = lockF
	s.activatedListeners = activatedListeners
	if activated {
		s.activated = true
		if ua, ok := activatedListeners[0].Addr().(*net.UnixAddr); ok && ua.Name != "" {
			s.socketPath = ua.Name
		}
	}
	// The persist closure reads s.cfg live so a config reload that flips
	// identity_passphrase_store takes effect without rebuilding the store.
	store := secret.NewStore(secret.DefaultBackend(), func() bool {
		return s.cfg.Defaults.IdentityPassphraseStore
	})
	s.secrets = store
	// Passwords live in a separate store (per-account keys) with their own
	// persist flag (ssh_password_store), so the two opt-ins are independent.
	passwordStore := secret.NewStore(secret.DefaultBackend(), func() bool {
		return s.cfg.Defaults.SSHPasswordStore
	})
	s.passwords = passwordStore
	s.engine = forward.NewEngine(s.ctx, cfg, log, store, passwordStore)
	s.ipcToken = !ipcTokenDisabled
	s.watcher = newWatcher(cfgPath, s.reloadFromWatch, log)
	s.updater = newUpdateChecker(log)
	return s, nil
}

// resolveListenSocket picks the socket the daemon binds: the --socket /
// PORTATO_SOCKET override if set, otherwise the runtime-dir default.
func resolveListenSocket() (string, error) {
	if ov := SocketOverride(); ov != "" {
		return ov, nil
	}
	return RuntimeSocketPath()
}

func newServer(engine tuberer, cfg *config.Config, cfgPath, socketPath, markerPath string, log *slog.Logger, ring *routelog.Ring) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		engine:     engine,
		cfg:        cfg,
		cfgPath:    cfgPath,
		socketPath: socketPath,
		markerPath: markerPath,
		log:        log,
		logs:       ring,
		ctx:        ctx,
		cancel:     cancel,
	}
}

// Socket returns the unix-socket path the daemon binds (for logging/display).
func (s *Server) Socket() string { return s.socketPath }

// SetAdopted installs pre-bound local listeners handed in by the standalone via
// --listen-fds, consumed by Start (Phase 16). Must be called before Start. The
// daemon takes ownership: StartEnabledWith closes any it does not consume.
func (s *Server) SetAdopted(adopted map[string]net.Listener) { s.adopted = adopted }

// Start binds the socket (or serves on a service-manager-activated listener),
// writes the discovery marker (advertising the socket path + PID), starts the
// enabled tubers and serves HTTP until ctx is cancelled (or serving fails). It
// always shuts down cleanly on return. SPEC §6.
func (s *Server) Start(ctx context.Context) error {
	ln, err := s.openListener()
	if err != nil {
		return err
	}
	if err := WriteMarker(s.markerPath, s.socketPath, os.Getpid()); err != nil {
		_ = ln.Close()
		s.cleanup()
		return fmt.Errorf("write discovery marker: %w", err)
	}
	if s.ipcToken {
		s.tokenPath = ipctoken.TokenPath(s.socketPath)
		tok, err := ipctoken.GenerateToken()
		if err != nil {
			_ = ln.Close()
			s.cleanup()
			return fmt.Errorf("generate ipc token: %w", err)
		}
		if err := ipctoken.WriteToken(s.tokenPath, tok); err != nil {
			_ = ln.Close()
			s.cleanup()
			return fmt.Errorf("write ipc token: %w", err)
		}
		s.token = tok
		s.log.Info("ipc token written", "path", s.tokenPath)
	}
	s.mu.Lock()
	s.listener = ln
	s.srv = &http.Server{Handler: s.routes()}
	srv := s.srv
	s.mu.Unlock()
	s.engine.StartEnabledWith(s.adopted)
	s.adopted = nil
	if s.watcher != nil {
		s.watcher.start()
	}
	if s.updater != nil {
		go s.updater.run(s.ctx, s.cfgPath, config.Load)
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	select {
	case <-ctx.Done():
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("serve failed", "err", err)
		}
	}
	return s.Shutdown()
}

// openListener returns the listener the daemon serves on: a socket-activation
// fd from the service manager when present (systemd LISTEN_FDS), otherwise a
// self-bound unix socket. Activation is detected once in New (so stale-marker
// cleanup cannot unlink the inherited socket); this just consumes the stored
// listener. Under activation the daemon adopts the activated socket path (for
// the discovery marker) and skips chmod/ownership, since the service manager
// owns the socket file.
func (s *Server) openListener() (net.Listener, error) {
	if len(s.activatedListeners) > 0 {
		ln := s.activatedListeners[0]
		// We serve one socket; release any extras we were handed.
		for _, extra := range s.activatedListeners[1:] {
			_ = extra.Close()
		}
		s.activatedListeners = nil
		// s.activated + s.socketPath were set in New.
		s.log.Info("daemon listening (socket-activated)", "socket", s.socketPath, "pid", os.Getpid())
		return ln, nil
	}
	ln, err := transport.Default.Listen(s.socketPath)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", s.socketPath, err)
	}
	s.log.Info("daemon listening", "socket", s.socketPath, "pid", os.Getpid())
	return ln, nil
}

// Shutdown stops the HTTP server, tears down all tubers and removes the
// socket and the discovery marker. Safe to call once.
func (s *Server) Shutdown() error {
	s.shutdownOnce.Do(func() {
		s.cancel()
		// Stop the file watcher first so no reload races the teardown below.
		if s.watcher != nil {
			s.watcher.stop()
		}
		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		s.mu.Lock()
		srv := s.srv
		s.mu.Unlock()
		if srv != nil {
			_ = srv.Shutdown(shutCtx)
		}
		s.engine.StopAll()
		s.cleanup()
		if s.lockFile != nil {
			_ = s.lockFile.Close()
		}
		s.log.Info("daemon stopped")
	})
	return nil
}

func (s *Server) cleanup() {
	// Under socket activation the service manager owns the socket file; never
	// remove it (removing it would break the next socket-activated start).
	if !s.activated {
		_ = os.Remove(s.socketPath)
	}
	_ = RemoveMarker(s.markerPath)
	if s.tokenPath != "" {
		_ = os.Remove(s.tokenPath)
	}
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /tubers", s.handleList)
	mux.HandleFunc("GET /events", s.handleEvents)
	mux.HandleFunc("GET /logs", s.handleLogs)
	mux.HandleFunc("POST /tubers/{name}/enable", s.handleEnable)
	mux.HandleFunc("POST /tubers/{name}/disable", s.handleDisable)
	mux.HandleFunc("POST /tubers/{name}/restart", s.handleRestart)
	mux.HandleFunc("POST /tubers/{name}/accept-host", s.handleAcceptHost)
	mux.HandleFunc("POST /tubers/{name}/passphrase", s.handlePassphrase)
	mux.HandleFunc("POST /tubers/{name}/password", s.handlePassword)
	mux.HandleFunc("POST /identities", s.handleSetIdentity)
	mux.HandleFunc("DELETE /identities", s.handleForgetIdentity)
	mux.HandleFunc("POST /reload", s.handleReload)
	mux.HandleFunc("GET /config", s.handleGetConfig)
	mux.HandleFunc("GET /info", s.handleInfo)
	mux.HandleFunc("POST /tubers", s.handleAddTuber)
	mux.HandleFunc("PUT /tubers/{name}", s.handleUpdateTuber)
	mux.HandleFunc("DELETE /tubers/{name}", s.handleDeleteTuber)
	mux.HandleFunc("POST /tubers/{name}/move", s.handleMoveTuber)
	if s.token == "" {
		return mux
	}
	return s.authmw(mux)
}

// authmw rejects any request whose Authorization header is not the bearer token
// the daemon generated at startup. Constant-time comparison avoids leaking the
// token via timing. Only installed when s.token != "" (a daemon started with
// --ipc-token off, or a test server, serves unauthenticated).
func (s *Server) authmw(next http.Handler) http.Handler {
	want := "Bearer " + s.token
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}{OK: true, Version: daemonVersion})
}

func (s *Server) handleList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.engine.List())
}

// handleLogs returns the recent in-memory log entries for a tuber from the
// daemon's ring buffer. Optional ?name= filters by tuber; without it every
// tuber's entries are returned. Nil-safe: a daemon with no ring returns an
// empty list. Phase 11 (TUI logs screen).
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	writeJSON(w, http.StatusOK, s.logs.Lines(name))
}

// eventHeartbeat is how often the SSE stream emits a comment line to keep the
// connection alive through proxies/timeouts. Over a unix socket this is mostly
// hygiene, but it lets a stalled client detect a dead stream promptly.
const eventHeartbeat = 15 * time.Second

// handleEvents streams tuber state-change signals to the client as SSE
// (Server-Sent Events). Each signal is a signal-only `data: {}` frame: the
// client reacts by re-fetching GET /tubers. The stream stays open until the
// client disconnects (context done) or serving ends. SPEC §6 (Phase 9).
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// Flush one frame immediately so a freshly attached client knows the
	// stream is live and can do an initial List() + redraw without waiting.
	writeEvent := func(frame string) bool {
		if _, err := fmt.Fprintf(w, "%s\n\n", frame); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	if !writeEvent("data: {}") {
		return
	}

	ch, unsub := s.engine.Subscribe()
	defer unsub()

	heartbeat := time.NewTicker(eventHeartbeat)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			if !writeEvent("data: {}") {
				return
			}
		case <-heartbeat.C:
			if !writeEvent(": heartbeat") {
				return
			}
		}
	}
}

func (s *Server) handleEnable(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasTuber(name) {
		writeError(w, http.StatusNotFound, "unknown tuber %q", name)
		return
	}
	if !s.isUp(name) {
		if err := s.engine.Enable(name); err != nil {
			writeError(w, http.StatusInternalServerError, "enable: %v", err)
			return
		}
	}
	s.setEnabled(name, true)
	if err := s.cfg.Save(s.cfgPath); err != nil {
		writeError(w, http.StatusInternalServerError, "persist config: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "enabled", "tuber": name})
}

func (s *Server) handleDisable(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasTuber(name) {
		writeError(w, http.StatusNotFound, "unknown tuber %q", name)
		return
	}
	if err := s.engine.Disable(name); err != nil {
		writeError(w, http.StatusInternalServerError, "disable: %v", err)
		return
	}
	s.setEnabled(name, false)
	if err := s.cfg.Save(s.cfgPath); err != nil {
		writeError(w, http.StatusInternalServerError, "persist config: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "disabled", "tuber": name})
}

func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasTuber(name) {
		writeError(w, http.StatusNotFound, "unknown tuber %q", name)
		return
	}
	if err := s.engine.Restart(name); err != nil {
		writeError(w, http.StatusInternalServerError, "restart: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "restarted", "tuber": name})
}

// handleAcceptHost appends the tuber's pending unknown-host key (captured by
// the SSH host-key callback) to known_hosts and restarts it, so the tuber
// connects on the next dial. Phase 11 TUI TOFU prompt.
func (s *Server) handleAcceptHost(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasTuber(name) {
		writeError(w, http.StatusNotFound, "unknown tuber %q", name)
		return
	}
	line := ""
	for _, st := range s.engine.List() {
		if st.Name == name {
			line = st.PendingHostLine
			break
		}
	}
	if line == "" {
		writeError(w, http.StatusConflict, "no pending host key for %q", name)
		return
	}
	hosts := s.cfg.Defaults.ResolvedKnownHosts()
	if err := forward.AppendKnownHostLine(hosts, line); err != nil {
		writeError(w, http.StatusInternalServerError, "append known_hosts: %v", err)
		return
	}
	if err := s.engine.Restart(name); err != nil {
		writeError(w, http.StatusInternalServerError, "restart: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "accepted", "tuber": name})
}

// handlePassphrase stores the submitted passphrase for the tuber's identity
// and unblocks a dial waiting on it (Phase 19). The identity path is the one
// the dial reported pending (Status.PendingPassphrase), falling back to the
// tuber's resolved identity. No Restart: the blocked dial wakes on the store.
// The passphrase is sent over the authenticated 0600 unix socket, like
// socks5_password; nothing is written to disk in plaintext (cache + keyring).
func (s *Server) handlePassphrase(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var body struct {
		Passphrase string `json:"passphrase"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "decode body: %v", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasTuber(name) {
		writeError(w, http.StatusNotFound, "unknown tuber %q", name)
		return
	}
	if s.secrets == nil {
		writeError(w, http.StatusInternalServerError, "passphrase storage unavailable")
		return
	}
	path := identityPathForTuber(s.engine.List(), s.cfg, name)
	if path == "" {
		writeError(w, http.StatusConflict, "no identity to store a passphrase for %q", name)
		return
	}
	if err := s.secrets.Set(path, body.Passphrase); err != nil {
		writeError(w, http.StatusInternalServerError, "store passphrase: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stored", "tuber": name})
}

// identityPathForTuber resolves the identity path a passphrase applies to: the
// path the dial reported pending (Status.PendingPassphrase), or the tuber's
// resolved identity from config. "" when the tuber has no identity.
func identityPathForTuber(statuses []forward.Status, cfg *config.Config, name string) string {
	for _, st := range statuses {
		if st.Name == name && st.PendingPassphrase != "" {
			return st.PendingPassphrase
		}
	}
	for _, t := range cfg.Tubers {
		if t.Name == name {
			return t.ResolvedIdentity(cfg.Defaults)
		}
	}
	return ""
}

// handlePassword stores the submitted SSH password for the tuber's account and
// unblocks a dial waiting on it (Phase 35). The account key is the one the dial
// reported pending (Status.PendingPassword), falling back to the tuber's
// configured user@host:port. No Restart: the blocked dial wakes on the store.
// The password is sent over the authenticated 0600 unix socket and never
// written to disk in plaintext (cache + keyring); it is keyed by server account.
func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "decode body: %v", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasTuber(name) {
		writeError(w, http.StatusNotFound, "unknown tuber %q", name)
		return
	}
	if s.passwords == nil {
		writeError(w, http.StatusInternalServerError, "password storage unavailable")
		return
	}
	key := accountKeyForTuber(s.engine.List(), s.cfg, name)
	if key == "" {
		writeError(w, http.StatusConflict, "no SSH account to store a password for %q", name)
		return
	}
	if err := s.passwords.Set(key, body.Password); err != nil {
		writeError(w, http.StatusInternalServerError, "store password: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stored", "tuber": name})
}

// accountKeyForTuber resolves the account key a password applies to: the key
// the dial reported pending (Status.PendingPassword), or the tuber's configured
// account (config.Tuber.PasswordAccountKey). "" when the tuber is unknown.
func accountKeyForTuber(statuses []forward.Status, cfg *config.Config, name string) string {
	for _, st := range statuses {
		if st.Name == name && st.PendingPassword != "" {
			return st.PendingPassword
		}
	}
	for _, t := range cfg.Tubers {
		if t.Name == name {
			return t.PasswordAccountKey()
		}
	}
	return ""
}

// handleSetIdentity stores a passphrase for an identity PATH (not a tuber):
// `portato add-identity <path>` writes the keyring out-of-band and then POSTs
// here so the daemon loads it into its cache and wakes any dial blocked waiting
// on it. No Restart: a blocked dial wakes on the store; a backoff dial reads the
// cache on its next attempt. The path comes in the JSON body (it may contain
// slashes, so it cannot be a URL path segment). Phase 19.
func (s *Server) handleSetIdentity(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path       string `json:"path"`
		Passphrase string `json:"passphrase"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "decode body: %v", err)
		return
	}
	if body.Path == "" {
		writeError(w, http.StatusBadRequest, "missing path")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.secrets == nil {
		writeError(w, http.StatusInternalServerError, "passphrase storage unavailable")
		return
	}
	if err := s.secrets.Set(body.Path, body.Passphrase); err != nil {
		writeError(w, http.StatusInternalServerError, "store passphrase: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stored", "path": body.Path})
}

// handleForgetIdentity drops the cached + keyring passphrase for an identity
// path: `portato forget-identity <path>` deletes the keyring out-of-band then
// DELETEs here so the daemon's cache is cleared too. The path is a query param
// (DELETE bodies are unconventional). Phase 19.
func (s *Server) handleForgetIdentity(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		writeError(w, http.StatusBadRequest, "missing path")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.secrets == nil {
		writeError(w, http.StatusInternalServerError, "passphrase storage unavailable")
		return
	}
	if err := s.secrets.Delete(path); err != nil {
		writeError(w, http.StatusInternalServerError, "forget passphrase: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "forgotten", "path": path})
}

func (s *Server) handleReload(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.applyReload(); err != nil {
		writeError(w, http.StatusInternalServerError, "reload config: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// applyReload re-reads the config from disk, applies it to the engine and
// swaps the server's in-memory copy. Shared by POST /reload and the tuber
// mutation handlers (which patch the file first, then reload). Phase 10.
func (s *Server) applyReload() error {
	cfg, err := config.Load(s.cfgPath)
	if err != nil {
		return err
	}
	s.engine.Reload(cfg)
	s.cfg = cfg
	return nil
}

// reloadFromWatch is the file watcher's entry into the shared reload path: it
// serialises against the HTTP handlers (s.mu) and reuses applyReload, so the
// manual (POST /reload, 'portato reload') and automatic (file watch) reloads
// share one code path. It returns applyReload's error so the caller decides
// how to log; on a parse error applyReload returns before swapping s.cfg, so
// the last-good config and the running tubers survive a bad edit. Phase 28.
func (s *Server) reloadFromWatch() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applyReload()
}

// handleGetConfig returns the daemon's current configuration as JSON. The
// daemon owns the real config path (it may have been started with --config),
// so attached clients read it through the API rather than touching disk.
// Phase 10.
func (s *Server) handleGetConfig(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, s.cfg)
}

// handleAddTuber creates a tuber: validate the prospective config, then
// apply a comment-preserving append to the YAML file and reload.
func (s *Server) handleAddTuber(w http.ResponseWriter, r *http.Request) {
	t, err := decodeTuber(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hasTuber(t.Name) {
		writeError(w, http.StatusConflict, "tuber %q already exists", t.Name)
		return
	}
	if _, err := s.cfg.WithTuberAdded(t); err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	if err := config.AddTuberNode(s.cfgPath, t); err != nil {
		writeError(w, http.StatusInternalServerError, "persist: %v", err)
		return
	}
	if err := s.applyReload(); err != nil {
		writeError(w, http.StatusInternalServerError, "reload: %v", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"status": "created", "tuber": t.Name})
}

// handleUpdateTuber replaces the tuber named {name} with the body (rename
// allowed): validate the prospective config, patch the file, reload.
func (s *Server) handleUpdateTuber(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	t, err := decodeTuber(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasTuber(name) {
		writeError(w, http.StatusNotFound, "unknown tuber %q", name)
		return
	}
	if _, err := s.cfg.WithTuberReplaced(name, t); err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	if err := config.ReplaceTuberNode(s.cfgPath, name, t); err != nil {
		writeError(w, http.StatusInternalServerError, "persist: %v", err)
		return
	}
	if err := s.applyReload(); err != nil {
		writeError(w, http.StatusInternalServerError, "reload: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated", "tuber": t.Name})
}

// handleDeleteTuber removes the tuber named {name}: validate, patch, reload.
// If the tuber is active, the engine reload stops and drops it.
func (s *Server) handleDeleteTuber(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasTuber(name) {
		writeError(w, http.StatusNotFound, "unknown tuber %q", name)
		return
	}
	if _, err := s.cfg.WithTuberRemoved(name); err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	if err := config.DeleteTuberNode(s.cfgPath, name); err != nil {
		writeError(w, http.StatusInternalServerError, "persist: %v", err)
		return
	}
	if err := s.applyReload(); err != nil {
		writeError(w, http.StatusInternalServerError, "reload: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "tuber": name})
}

// handleMoveTuber reorders the tuber named {name} by ?delta= positions: parse
// the delta, validate the prospective order, patch the file (comment-
// preserving), reload. A move that would leave the list bounds is a silent
// no-op (validate and patch both allow it through with no change), answered
// 200 with status "moved".
func (s *Server) handleMoveTuber(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	delta, err := strconv.Atoi(r.URL.Query().Get("delta"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "delta must be an integer")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasTuber(name) {
		writeError(w, http.StatusNotFound, "unknown tuber %q", name)
		return
	}
	if _, err := s.cfg.WithTuberMoved(name, delta); err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	if err := config.MoveTuberNode(s.cfgPath, name, delta); err != nil {
		writeError(w, http.StatusInternalServerError, "persist: %v", err)
		return
	}
	if err := s.applyReload(); err != nil {
		writeError(w, http.StatusInternalServerError, "reload: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "moved", "tuber": name})
}

func decodeTuber(r *http.Request) (config.Tuber, error) {
	var t config.Tuber
	if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
		return config.Tuber{}, fmt.Errorf("decode tuber: %w", err)
	}
	return t, nil
}

func (s *Server) hasTuber(name string) bool {
	for _, t := range s.cfg.Tubers {
		if t.Name == name {
			return true
		}
	}
	return false
}

func (s *Server) isUp(name string) bool {
	for _, st := range s.engine.List() {
		if st.Name == name {
			return st.State != forward.Off
		}
	}
	return false
}

func (s *Server) setEnabled(name string, enabled bool) {
	for i := range s.cfg.Tubers {
		if s.cfg.Tubers[i].Name == name {
			s.cfg.Tubers[i].Enabled = enabled
			return
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, format string, args ...any) {
	writeJSON(w, status, map[string]string{"error": fmt.Sprintf(format, args...)})
}

// ensureNotRunning reads the discovery marker (if any) and signals its PID to
// detect a live daemon. A dead/corrupt marker or a stray socket file are stale
// artefacts and are removed so a fresh daemon can start — UNLESS the daemon is
// running under socket activation (activated=true), in which case the service
// manager owns the socket file and it must never be unlinked here (doing so
// would leave the daemon serving on an orphaned inode no client can reach).
func ensureNotRunning(markerPath, socketPath string, activated bool) error {
	m, err := ReadMarker(markerPath)
	if err != nil {
		if !os.IsNotExist(err) {
			// Corrupt marker — clean it up and fall through.
			_ = RemoveMarker(markerPath)
		}
		if !activated {
			_ = os.Remove(socketPath)
		}
		return nil
	}
	if pidAlive(m.PID) {
		return fmt.Errorf("daemon already running (pid %d) at %s", m.PID, m.Socket)
	}
	// The marker's PID looks dead, but the socket may still answer (a reused
	// PID, or a kill -0 hiccup). Probe before deleting so a live daemon is
	// never clobbered by a second start.
	if probeSocket(m.Socket) {
		return fmt.Errorf("daemon already running at %s (marker pid %d not alive but the socket still answers)", m.Socket, m.PID)
	}
	// Stale marker (dead PID, silent socket): remove it and any leftover
	// socket it pointed at, then let a fresh daemon start. Under socket
	// activation leave the socket file to the service manager.
	_ = RemoveMarker(markerPath)
	if !activated {
		_ = os.Remove(m.Socket)
		_ = os.Remove(socketPath)
	}
	return nil
}

const ipcProtocolVersion = 1

func (s *Server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	path, err := absoluteConfigPath(s.cfgPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "resolve config path: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Protocol   int    `json:"protocol"`
		ConfigPath string `json:"config_path"`
	}{Protocol: ipcProtocolVersion, ConfigPath: path})
}

// absoluteConfigPath reports the configured path as an absolute one. On unix
// a relative path is appended to the working directory by hand, never with
// filepath.Join or filepath.Abs: the kernel resolves ".." after a symlink
// physically, so "link/../a.yaml" can name a different file than the cleaned
// "a.yaml", and /info has to report the file the daemon loaded.
func absoluteConfigPath(path string) (string, error) {
	path = config.ExpandTilde(path)
	if filepath.IsAbs(path) {
		return path, nil
	}
	if runtime.GOOS == "windows" {
		return filepath.Abs(path)
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(dir, "/") + "/" + path, nil
}
