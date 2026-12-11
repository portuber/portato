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

- [x] `internal/mcp`: the JSON-RPC 2.0 layer over newline-delimited stdio frames. It answers `initialize`, `ping`, `tools/list` and `tools/call`, takes `notifications/initialized` and `notifications/cancelled`, and returns -32601 for any other method. The command passes the daemon dialer in (the `dialDaemon` seam from `internal/cmd`), so the unit tests inject a fake daemon and the conformance test runs the real one as a helper process.
- [x] The tool registry: a tool is a name, a description, annotations, a hand-written input schema and output schema, and a handler. Arguments are decoded strictly. An unknown key, a wrong type or a missing required field is a tool error, that is a result with `isError: true` whose text names the argument and what is wrong with it, so the model can correct itself and call again. An unknown tool is a protocol error (-32602).
- [x] `portato mcp` (`internal/cmd/mcp.go`): stdio only; the root `--socket` flag applies; a flag error is reported on stderr with nothing on stdout, so stdout carries protocol frames only (`--help` prints there, as in every other subcommand).
- [x] SIGTERM and SIGINT end the session: the in-flight requests are cancelled and the process exits 0, as on EOF.
- [x] Tool `list_tubers`: name, type, state, local and remote address, error, tags, and a pending unknown host key as host + fingerprint (never the ready-to-append `known_hosts` line). The structured result is `{"tubers": [...]}`.
- [x] Tool `get_tuber_logs`: `name` required, `lines` default 50 and capped at 200; entries below Info are dropped, because the daemon's log ring captures Debug lines that name the destination of every connection. The structured result is `{"lines": [...]}`. A name that no tuber has is a tool error, not an empty list.
- [x] `structuredContent` is an object at the top level and conforms to the tool's output schema; the same JSON is sent as one text block for clients without structured output.
- [x] With no daemon running the server still starts and every tool returns a tool error carrying the daemon-down hint; the server never starts the daemon.
- [x] Protocol tests: version negotiation, every method, unknown method and unknown tool, malformed frames, invalid arguments, numeric and string IDs each answered once, concurrent requests answered in the order the calls finish, cancellation while a request is in flight and right behind it (a cancellation for an unknown or a finished request is ignored), EOF on stdin, SIGTERM and SIGINT through a helper process, and nothing but frames on stdout.
- [x] Conformance test with the official client: `github.com/modelcontextprotocol/go-sdk` is imported from `_test.go` files only and drives `portato mcp` through `mcp.Client`, the way a real client does. It never reaches the binary. The same test has `tools/list` carry an `outputSchema` exactly on 2025-06-18 and validates every structured result against it.
- [x] README: the `mcp` row in the mode table and a config snippet for Zed, Claude Code, VS Code, Cursor and opencode. Root `--help`: the mode list.
- [x] SPEC: `portato mcp` in "Operating modes", the tool table, and the list of what is never exposed.

## Definition of Done

- [x] With no daemon, `portato mcp` starts and stays up; `tools/list` returns exactly `list_tubers` and `get_tuber_logs`, and a call to either returns a tool error that names `portato daemon` or `portato install`.
- [x] With a daemon running (the `internal/sshtest` fixture), `list_tubers` returns the same tubers as `portato list --json`, and `get_tuber_logs` returns at most `lines` entries, none below Info.
- [x] Protocol tests are green: a protocol version the server speaks is echoed and a newer one gets 2025-06-18; a malformed frame is answered with -32700 and the session goes on; a request cancelled while it is in flight, or right behind the request, is not answered, and a cancellation for an unknown or a finished request is ignored; EOF on stdin, SIGTERM and SIGINT each end the process with exit 0.
- [x] A recorded session has nothing on stdout except JSON-RPC frames (test).
- [x] An invalid argument is a tool error whose text names the argument; an unknown tool is -32602.
- [x] The official go-sdk client completes a session against `portato mcp` in a test: connect, `tools/list`, both tools, `ping`, clean exit.
- [x] No MCP SDK reaches the binary: `go list -deps ./cmd/portato` lists no `modelcontextprotocol` package, and the stripped release build grows by at most 300 KB per platform on darwin/arm64 and linux/amd64 (the spike measured +51 KB and +29 KB); the figures are recorded under Technical details.
- [x] `GOTOOLCHAIN=go1.26.12 govulncheck ./...` exits 0.
- [x] Run against a real client outside the test suite (the MCP Inspector from the CLI, and an editor client by the maintainer); what was run, the negotiated protocol version and the outcome are noted under Technical details.
- [x] README and SPEC are updated.
- [x] `make fmt && make vet && make test && make lint` clean.

## Verification

```sh
go test ./internal/mcp/... ./internal/cmd/... -run 'TestMCP' -v
GOTOOLCHAIN=go1.26.12 govulncheck ./...
go list -deps ./cmd/portato | grep -c modelcontextprotocol   # prints 0

# A real client from the CLI (npm downloads the MCP Inspector on first use)
npx @modelcontextprotocol/inspector --cli ./bin/portato mcp -- --method tools/list --strict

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
- **Structured output follows the negotiated revision.** `outputSchema` is sent in `tools/list` and `structuredContent` in a tool result only when the negotiated revision is 2025-06-18; on 2025-03-26 the text block alone is sent. The conformance test checks both through the official client and validates every structured result against the schema with the validator the go-sdk pins (`github.com/google/jsonschema-go`, a direct requirement of the tests now; no module was added and none of it reaches the binary). A request that arrives before `initialize` is answered, not rejected: the server starts as if 2025-06-18 had been negotiated, although the specification asks clients not to send requests before the answer to `initialize`.
- **Cancellation** follows the 2025-06-18 specification. The receiver SHOULD stop processing a cancelled request and send no response for it, and MAY ignore a cancellation for a request that is unknown or already finished. The server does both and remembers nothing: a cancellation that arrives before its request is ignored, and the request is answered when it comes. The specification allows that, since a client sends a cancellation only for a request it has already issued. The DoD item first read "a request cancelled before it starts is not answered"; taken as "the cancellation arrives first", that says the opposite, so the item now says what is meant and what the tests check.
- **How a session ends.** EOF on stdin: the requests already read are answered, then the process exits 0. SIGTERM and SIGINT: the in-flight requests are cancelled instead of answered, and the process exits 0. The 2025-06-18 specification asks a stdio client to close the server's stdin first and to send SIGTERM, then SIGKILL, only to a server that does not exit. Claude Code closes stdin first only on Windows; on macOS and Linux it sends SIGINT, SIGTERM 100 ms later and SIGKILL after a further 400 ms. `Serve` used to read stdin where it ran and looked at the context only between frames, so a signal that arrived while the server waited for input did nothing and such a client ended with SIGKILL. It now reads stdin in a goroutine and waits for a frame or for the context. The Inspector's client (the TS SDK 2.5.0) closes stdin first and sends SIGTERM only to a server that is still running two seconds later, so its runs end on EOF and never reach the signal path; the helper-process test covers it.
- **Errors.** An invalid argument is a tool error, not a protocol error. The 2025-11-25 revision (SEP-1303) asks for it so that a model can correct itself, and the 2025-06-18 schema says the same in the description of `isError`: a model may never see a protocol error.
- **No IPC change.** `ipcProtocolVersion` stays at 1 and `portato-vscode/src/types.ts` needs no update.
- **Log source.** The daemon's ring over `GET /logs` (what the TUI `l` view shows), not the log file: `routelog.Entry` carries `Level`, so the Info filter is one comparison. The ring keeps the last 2000 entries of the whole daemon.
- **An unknown tuber name in `get_tuber_logs` is a tool error.** `GET /logs?name=` filters the daemon's ring and does not know which names exist, so for the daemon an unknown name looks exactly like a tuber that has logged nothing at Info or above, and the tool at first returned `{"lines":[]}` for both. Left that way, a mistyped name (`prod_db` for `prod-db`) would read as "no errors in the logs" for a tuber that does not exist. The tool now reads the tuber list first, the same `GET /tubers` that `list_tubers` reads, and answers `argument "name": no tuber is named "..." (call list_tubers for the names)`. No daemon or IPC change; the price is one more local request per call. A tuber that exists but has no line at Info or above still returns `{"lines":[]}`, and the name is matched exactly.
- **Annotations are set explicitly.** Both tools carry `readOnlyHint: true`; a tool without annotations is treated as destructive by some clients.
- **EOF on stdin** ends the session: requests already read are answered, then the process exits 0.
- **Final binary size (Phase 61 implementation).** Measured 2026-12-11 on HEAD `fbd8ce3` with `CGO_ENABLED=0`, `-trimpath`, `-ldflags '-s -w'`, `GOTOOLCHAIN=go1.26.12`:
  - `darwin/arm64`: 13,619,426 bytes (+51,712 bytes / +50.5 KB vs baseline 13,567,714)
  - `linux/amd64`: 14,684,322 bytes (+49,152 bytes / +48.0 KB vs baseline 14,635,170)
  - `go list -deps ./cmd/portato | grep -c modelcontextprotocol`: `0`
- **Real client from the CLI: MCP Inspector 2.19.0**, run 2026-12-11 as `npx @modelcontextprotocol/inspector --cli` on Node 26.14.0 against a release-flag build of HEAD `fbd8ce3`, first with a scratch daemon (its own config, state and socket; three tubers, two of them connected through the `internal/sshtest` fixture) and then with that daemon stopped. The server exited 0 in every case. The Inspector asks for 2025-11-25 and accepts the 2025-06-18 the server answers.

  | Case | Inspector exit | Outcome |
  |------|----------------|---------|
  | `initialize` | 0 | `protocolVersion` 2025-06-18 |
  | `tools/list`, also with `--strict` | 0 | both tools with schemas and annotations, no portability remark |
  | `list_tubers` | 0 | equal to `portato list --json` of the same daemon in all nine fields the tool exposes; `structuredContent` equal to the text block |
  | `get_tuber_logs`, `lines=5` for one tuber (ring: 3 Debug, 2 Info) and the default for another (ring: 2 Debug, 2 Info) | 0 | 2 entries each, all Info |
  | `get_tuber_logs` for an unknown name, also one spelled in another case | 5 | tool error: `argument "name": no tuber is named "..." (call list_tubers for the names)` |
  | `get_tuber_logs` for a tuber that exists and has nothing at Info or above | 0 | `{"lines":[]}` |
  | `lines=0`, an unknown argument, a numeric `name`, a string `lines`, no arguments | 5 | tool error naming the argument |
  | `lines=abc` as a typed argument | 1 | refused against `inputSchema` before anything is sent |
  | an unknown tool | 5 | the Inspector looks the name up in `tools/list` and sends no call, so -32602 is covered by the tests only |
  | `--protocol-era auto` | 0 | `server/discover` gets -32601, then `initialize` |
  | `--protocol-era modern` | 1 | refused, since the server does not offer 2026-07-28 |
  | `resources/list`, `prompts/list` | 0 | empty lists; the server declares neither capability |
  | daemon stopped: `initialize`, `tools/list` | 0 | both work |
  | daemon stopped: both tools | 5 | tool error carrying the daemon-down hint |

  - The 200-line cap is not shown by this run: no scratch tuber had more than 2 Info lines. The unit test covers the cap.
  - The signal path is not exercised: the Inspector's client ends the server by closing stdin (see "How a session ends").
  - The CLI has no `ping`; through a real client `ping` is covered by the conformance test only.
  - One more run, counts only, against the maintainer's real daemon with their permission (a build of the same production code): 14 tubers, 6 connected and 8 off, equal to `list --json` in the counts. Its ring held 8 Info lines and nothing below Info, so the Info filter was not observable there.
- **Editor client: opencode v2.5.1**, run 2026-12-11 from the maintainer's global config (`mcp.servers.portato`: `type: local`, the absolute path of the `bin/portato` dev build of HEAD `6e4c721`, `protocol: legacy`), against the maintainer's real daemon. opencode took the entry up when the file was saved, without a restart: its log shows four connections within 50 ms, one per open directory by its documentation for local servers, and none failed; `opencode mcp list` shows `portato connected`.
  - Called through opencode's own client by the agent in an open session, at the maintainer's request and read as counts only: two tools listed with their schemas; `list_tubers` returned 14 tubers, 6 connected and 8 off, equal to `portato list --json`; `get_tuber_logs` with `lines=5` returned 1 entry, Info.
  - opencode checks arguments against `inputSchema` before it sends them. `lines: 0` was refused with a message that names the argument ("Expected a value greater than or equal to 1"), and an unknown key did not reach the server: the call returned a normal result, where the Inspector gets the tool error. The server's own argument errors thus stand behind the client's check.
  - In a new session the maintainer asked which tubers are up through `portato mcp` and was satisfied with the answer (their report; the answer stayed with them).
  - The negotiated revision is not written to opencode's log. With `protocol: legacy` opencode speaks revisions up to 2025-11-25 by its documentation; the server answers 2025-06-18 to whatever is requested, and opencode accepted the session.
  - Not observed: how opencode stops the server (stdin or a signal), and whether the new session ran on one of the four connections from the reload or started a server of its own (those four were the only server processes running afterwards).
  - That build predates the tuber-name check of `fbd8ce3`: the servers opencode had started still ran it. Through opencode the unknown name is not exercised; the tests and the Inspector run cover it.
