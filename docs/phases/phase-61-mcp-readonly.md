---
phase: 61
title: "MCP server: read-only tools (`portato mcp`)"
status: in-progress
depends_on: []
---

## Goal

`portato mcp` runs a stdio MCP server that is one more client of the daemon. An agent in an editor or on the command line can list the tunnels and read the recent log lines of one of them.

## Background

Agents reach outside tools through MCP. Today they can manage tunnels only by shelling out to the CLI, and in Zed there is no portato UI at all: the VS Code extension is the only editor integration. Everything this first stage needs already exists: `internal/client` (`List`, `Logs`) and the daemon IPC.

This is stage one of four (61 read-only, 62 toggle, 63 create/update + `doctor`, 64 registry listing), promoted from the Post-1.0 candidate list (item 7). The recommended order puts Phase 54 first, but nothing in this phase needs it.

The protocol layer is written by hand and the binary takes no MCP SDK. That is a measured choice, see Technical details. Its price is that conformance with real clients has to be tested on purpose, which is what the protocol tests, the conformance test and the real-client run below are for.

## Tasks

- [x] `internal/mcp`: the JSON-RPC 2.0 layer over newline-delimited stdio frames. It answers `initialize`, `ping`, `tools/list` and `tools/call`, takes `notifications/initialized` and `notifications/cancelled`, and returns -32601 for any other method. The command passes the daemon dialer in (the `dialDaemon` seam from `internal/cmd`), so tests run against an in-process daemon.
- [x] The tool registry: a tool is a name, a description, annotations, a hand-written input schema and output schema, and a handler. Arguments are decoded strictly. An unknown key, a wrong type or a missing required field is a tool error, that is a result with `isError: true` whose text names the argument and what is wrong with it, so the model can correct itself and call again. An unknown tool is a protocol error (-32602).
- [x] `portato mcp` (`internal/cmd/mcp.go`): stdio only; the root `--socket` flag applies; usage and errors go to stderr, so nothing but protocol frames reaches stdout.
- [x] Tool `list_tubers`: name, type, state, local and remote address, error, tags, and a pending unknown host key as host + fingerprint (never the ready-to-append `known_hosts` line). The structured result is `{"tubers": [...]}`.
- [x] Tool `get_tuber_logs`: `name` required, `lines` default 50 and capped at 200; entries below Info are dropped, because the daemon's log ring captures Debug lines that name the destination of every connection. The structured result is `{"lines": [...]}`.
- [x] `structuredContent` is an object at the top level and conforms to the tool's output schema; the same JSON is sent as one text block for clients without structured output.
- [x] With no daemon running the server still starts and every tool returns a tool error carrying the daemon-down hint; the server never starts the daemon.
- [x] Protocol tests: version negotiation, every method, unknown method and unknown tool, malformed frames, invalid arguments, string and numeric IDs answered in the order the calls finish, cancellation before and after the request starts, EOF on stdin, and nothing but frames on stdout.
- [x] Conformance test with the official client: `github.com/modelcontextprotocol/go-sdk` is imported from `_test.go` files only and drives `portato mcp` through `mcp.Client`, the way a real client does. It never reaches the binary.
- [x] README: the `mcp` row in the mode table and a config snippet for Zed, Claude Code, VS Code, Cursor and opencode. Root `--help`: the mode list.
- [x] SPEC: `portato mcp` in "Operating modes", the tool table, and the list of what is never exposed.

## Definition of Done

- [x] With no daemon, `portato mcp` starts and stays up; `tools/list` returns exactly `list_tubers` and `get_tuber_logs`, and a call to either returns a tool error that names `portato daemon` or `portato install`.
- [x] With a daemon running (the `internal/sshtest` fixture), `list_tubers` returns the same tubers as `portato list --json`, and `get_tuber_logs` returns at most `lines` entries, none below Info.
- [x] Protocol tests are green: a protocol version the server speaks is echoed and a newer one gets 2025-06-18; a malformed frame is answered with -32700 and the session goes on; a request cancelled before it starts is not answered; EOF on stdin ends the process with exit 0.
- [x] A recorded session has nothing on stdout except JSON-RPC frames (test).
- [x] An invalid argument is a tool error whose text names the argument; an unknown tool is -32602.
- [x] The official go-sdk client completes a session against `portato mcp` in a test: connect, `tools/list`, both tools, `ping`, clean exit.
- [x] No MCP SDK reaches the binary: `go list -deps ./cmd/portato` lists no `modelcontextprotocol` package, and the stripped release build grows by at most 300 KB per platform on darwin/arm64 and linux/amd64 (the spike measured +51 KB and +29 KB); the figures are recorded under Technical details.
- [x] `GOTOOLCHAIN=go1.26.12 govulncheck ./...` exits 0.
- [ ] Run against a real client outside the test suite (the MCP Inspector from the CLI, and an editor client by the maintainer); what was run, the negotiated protocol version and the outcome are noted under Technical details.
- [x] README and SPEC are updated.
- [x] `make fmt && make vet && make test && make lint` clean.

## Verification

```sh
go test ./internal/mcp/... ./internal/cmd/... -run 'TestMCP' -v
GOTOOLCHAIN=go1.26.12 govulncheck ./...
go list -deps ./cmd/portato | grep -c modelcontextprotocol   # prints 0

# A raw session: answers on stdout. The server answers what it has read
# even when stdin closes right away; the sleep only keeps the pipe open.
{ printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"check","version":"0"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'; sleep 2; } | ./bin/portato mcp
```

## Technical details

- **No SDK, by measurement.** Three spikes with the same two tool bodies (111 lines) and the same command (17 lines) were built from one HEAD and run through the same session against a stub daemon; all three returned the same tool results.

  | Build                         | darwin/arm64            | linux/amd64             |
  |-------------------------------|-------------------------|-------------------------|
  | HEAD                          | 13,567,714              | 14,635,170              |
  | + hand-written `internal/mcp` | 13,618,738 (+51,024)    | 14,663,842 (+28,672)    |
  | + `go-sdk` v1.9.1             | 15,599,426 (+2,031,712) | 16,711,842 (+2,076,672) |
  | + `mcp-go` v1.8.0             | 15,771,474 (+2,203,760) | 16,920,738 (+2,285,568) |

  Measured 2026-12-11 on HEAD `6cd4d0c` with `CGO_ENABLED=0`, `-trimpath`, `-ldflags '-s -w'`, `GOTOOLCHAIN=go1.26.12` (a bare local `go` is newer than the pinned toolchain and builds a different size).
  - **What the official SDK costs here.** These two tools use 6 of its 29 method names. The linker keeps 22% of its compiled code and one session runs 14% of its statements. About a third of the 2 MB is code (the SDK 329 KB, its dependencies 216 KB, a larger stdlib about 205 KB, `encoding/gob` and `math/big` among it); about two thirds is function, type and linker tables. The hand-written server is 323 lines of protocol for the same two tools, where the SDK needs 52 lines of wiring.
  - **Edge cases in the same session.** A malformed frame ends the SDK session with exit 1 and no further answers; the hand-written server answers -32700 and goes on. With EOF right after the frames the SDK server exits before answering (0 of 10 answers in 5 runs); the hand-written one answers all 10.
  - **The official client as referee.** The go-sdk v1.9.1 `mcp.Client` completed a session against the spike in each of its three opening modes (default, 2025-06-18 and 2025-11-25 requested): connect, `tools/list`, both tools, `ping`, exit 0, nothing on stderr. By default it opens with `server/discover` (the 2026-07-28 revision), takes the -32601 and falls back to `initialize`. The run found two things the spike got wrong: `structuredContent` must be an object (the official schema says `type: object`; the spike sent an array), and an unknown argument key was accepted although the schema says `additionalProperties: false`.
- **Protocol revision.** The server speaks 2025-06-18 and echoes 2024-11-05 and 2025-03-26; anything newer gets 2025-06-18, which is the negotiation the specification prescribes (a client that does not support it may disconnect). A newer revision is adopted only after reading its changelog, because every revision is now ported by hand.
- **Errors.** An invalid argument is a tool error, not a protocol error. The 2025-11-25 revision (SEP-1303) asks for it so that a model can correct itself, and the 2025-06-18 schema says the same in the description of `isError`: a model may never see a protocol error.
- **No IPC change.** `ipcProtocolVersion` stays at 1 and `portato-vscode/src/types.ts` needs no update.
- **Log source.** The daemon's ring over `GET /logs` (what the TUI `l` view shows), not the log file: `routelog.Entry` carries `Level`, so the Info filter is one comparison. The ring keeps the last 2000 entries of the whole daemon.
- **Annotations are set explicitly.** Both tools carry `readOnlyHint: true`; a tool without annotations is treated as destructive by some clients.
- **EOF on stdin** ends the session: requests already read are answered, then the process exits 0.
- **Final binary size (Phase 61 implementation).** Measured 2026-12-11 with `CGO_ENABLED=0`, `-trimpath`, `-ldflags '-s -w'`, `GOTOOLCHAIN=go1.26.12`:
  - `darwin/arm64`: 13,619,314 bytes (+51,600 bytes / +50.4 KB vs baseline 13,567,714)
  - `linux/amd64`: 14,684,322 bytes (+49,152 bytes / +48.0 KB vs baseline 14,635,170)
  - `go list -deps ./cmd/portato | grep -c modelcontextprotocol`: `0`
