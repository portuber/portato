---
phase: 61
title: "MCP server: read-only tools (`portato mcp`)"
status: todo
depends_on: []
---

## Goal

`portato mcp` runs a stdio MCP server that is one more client of the daemon. An agent in an editor or on the command line can list the tunnels and read the recent log lines of one of them.

## Background

Agents reach outside tools through MCP. Today they can manage tunnels only by shelling out to the CLI, and in Zed there is no portato UI at all: the VS Code extension is the only editor integration. Everything this first stage needs already exists: `internal/client` (`List`, `Logs`) and the daemon IPC.

This is stage one of four (61 read-only, 62 toggle, 63 create/update + `doctor`, 64 registry listing), promoted from the Post-1.0 candidate list (item 7). The recommended order puts Phase 54 first, but nothing in this phase needs it.

## Tasks

- [ ] Add `github.com/modelcontextprotocol/go-sdk` and regenerate `THIRD_PARTY_LICENSES.txt` (`make third-party-licenses`).
- [ ] `internal/mcp`: server construction, the tool registry and the stdio transport. The command passes the daemon dialer in (the `dialDaemon` seam from `internal/cmd`), so tests run against an in-process daemon.
- [ ] `portato mcp` (`internal/cmd/mcp.go`): stdio only; the root `--socket` flag applies; usage and errors go to stderr, so nothing but protocol frames reaches stdout.
- [ ] Tool `list_tubers`: name, type, state, local and remote address, error, tags, and a pending unknown host key as host + fingerprint (never the ready-to-append `known_hosts` line).
- [ ] Tool `get_tuber_logs`: `name` required, `lines` default 50 and capped at 200; entries below Info are dropped, because the daemon's log ring captures Debug lines that name the destination of every connection.
- [ ] With no daemon running the server still starts and every tool returns a tool error carrying the daemon-down hint; the server never starts the daemon.
- [ ] README: the `mcp` row in the mode table and a config snippet for Zed, Claude Code, VS Code, Cursor and opencode. Root `--help`: the mode list.
- [ ] SPEC: `portato mcp` in "Operating modes", the tool table, and the list of what is never exposed.

## Definition of Done

- [ ] With no daemon, `portato mcp` starts and stays up; `tools/list` returns exactly `list_tubers` and `get_tuber_logs`, and a call to either returns a tool error that names `portato daemon` or `portato install`.
- [ ] With a daemon running (the `internal/sshtest` fixture), `list_tubers` returns the same tubers as `portato list --json`, and `get_tuber_logs` returns at most `lines` entries, none below Info.
- [ ] A recorded session has nothing on stdout except JSON-RPC frames (test).
- [ ] The stripped release build grows by at most 3 MB per platform on darwin/arm64 and linux/amd64; the figures are recorded under Technical details.
- [ ] `GOTOOLCHAIN=go1.26.12 govulncheck ./...` exits 0.
- [ ] Run against a real client outside the test suite (the MCP Inspector from the CLI, and an editor client by the maintainer); what was run, the negotiated protocol version and the outcome are noted under Technical details.
- [ ] README and SPEC are updated.
- [ ] `make fmt && make vet && make test && make lint` clean.

## Verification

```sh
go test ./internal/mcp/... ./internal/cmd/... -run 'TestMCP' -v
GOTOOLCHAIN=go1.26.12 govulncheck ./...

# A raw session: answers on stdout. Stdin must stay open, because EOF means
# "the client is gone" and cancels the session before it can answer.
{ printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"check","version":"0"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'; sleep 2; } | ./bin/portato mcp
```

## Technical details

- **SDK.** The official `modelcontextprotocol/go-sdk` (v1.9.1): it speaks the 2026-07-28 revision and falls back to the legacy `initialize` handshake, which clients on older revisions need. `mark3labs/mcp-go` v1.8.0 is the alternative: the same two tools cost 170-210 KB more per binary, and its README still names the 2025-11-25 revision while its code already calls 2026-07-28 the latest. All protocol code stays in `internal/mcp` and tool bodies are thin wrappers over `internal/client`, so the SDK can be swapped in one package.
- **Measured size** (2026-12-11). HEAD `6cd4d0c` copied with `git archive`, two tools over `internal/client`, `CGO_ENABLED=0`, `-trimpath`, `-ldflags '-s -w'`, `GOTOOLCHAIN=go1.26.12` (a bare local `go` is newer than the pinned toolchain and builds a different size):

  | Build            | darwin/arm64              | linux/amd64               |
  |------------------|---------------------------|---------------------------|
  | HEAD             | 13,567,714                | 14,635,170                |
  | + go-sdk v1.9.1  | 15,599,186 (+2,031,472)   | 16,707,746 (+2,072,576)   |
  | + mcp-go v1.8.0  | 15,771,474 (+2,203,760)   | 16,920,738 (+2,285,568)   |

  Both spike builds answered the legacy `initialize` with the requested 2025-06-18 revision and passed `go vet` and govulncheck. A server written by hand on `encoding/json` needs no SDK but costs roughly 300-400 lines of protocol to maintain for every revision (an estimate, not measured); take that road only if the 3 MB budget is refused.
- **No IPC change.** `ipcProtocolVersion` stays at 1 and `portato-vscode/src/types.ts` needs no update.
- **Log source.** The daemon's ring over `GET /logs` (what the TUI `l` view shows), not the log file: `routelog.Entry` carries `Level`, so the Info filter is one comparison. The ring keeps the last 2000 entries of the whole daemon.
- **Annotations are set explicitly.** Both tools carry `readOnlyHint: true`; a tool without annotations is treated as destructive by some clients.
- **EOF on stdin** ends the session at once; pending requests are cancelled, not answered.
