---
phase: 62
title: "MCP server: toggle tools + `--readonly`"
status: in-progress
depends_on: [54, 61]
---

## Goal

An agent can enable, disable or restart a tunnel and gets the resulting state back; `portato mcp --readonly` serves only the tools that change nothing.

## Background

Stage two of the MCP server (see Phase 61). The daemon side is complete: `client.Enable` / `Disable` / `Restart` and the enable and disable handlers already save the state. What is missing is the wait: an enable returns before the tunnel is up, and without a result that waits an agent would poll `list_tubers` in a loop. Phase 54 builds that poll for `portato wait`, and this phase calls the same function.

## Tasks

- [x] `enable_tuber`, `disable_tuber`, `restart_tuber`: exactly one of `name` or `tag`, the same contract as the CLI. A tag acts on every tuber that carries it and returns one result per tuber; a tag that matches nothing is an error.
- [x] `enable_tuber` and `restart_tuber` wait for the tunnel to settle: until it is connected, until a host-key decision is pending, or until `wait_seconds` pass (default 15, max 60). The result carries the state and the error text. `disable_tuber` returns the `off` state.
- [x] An unknown host key is reported as host + fingerprint with the instruction to accept it in the TUI. No tool accepts a key.
- [x] `--readonly`: the mutating tools are not registered, so they are absent from `tools/list` and a call to one is rejected.
- [x] Explicit annotations: `readOnlyHint` on the read-only tools, `idempotentHint` on enable and disable, `destructiveHint: false` on all. The descriptions of enable and disable say that the state is saved to `config.yaml`.
- [x] Tests over an in-process daemon and the `internal/sshtest` fixture: enable reaches connected, a failed dial returns the error text, an unknown host key returns the pending-host result, `--readonly` lists no toggle tool.
- [x] README: say which snippet to recommend, full or `--readonly`. SPEC: the tool table.

## Definition of Done

- [x] `enable_tuber` on a configured tuber returns `connected` only after the tunnel is up (in-process SSH server), and returns the error text when the dial fails.
- [x] With an unknown host key the result carries host, fingerprint and the TUI hint, and `known_hosts` is unchanged after the call.
- [x] `--tag` returns one result per matching tuber.
- [x] With `--readonly`, `tools/list` has no toggle tool and a call to one is rejected.
- [x] enable and disable flip `enabled` in `config.yaml`; restart does not write to it.
- [x] README and SPEC are updated.
- [x] `make fmt && make vet && make test && make lint` clean.

## Verification

```sh
go test ./internal/mcp/... -run 'TestMCP(Toggle|Readonly)' -v
```

## Technical details

- Persistence is the daemon's: `handleEnable` and `handleDisable` already save the config and `handleRestart` does not. The tools add none of their own.
- The wait is the same poll `portato wait` uses (Phase 54), called from `internal/mcp`. `internal/cmd` imports `internal/mcp`, so the import cannot go the other way: the poll has to live where both can reach it.
- Permissions are the client's job: annotations are hints, and each client decides whether to ask the user before a call. `--readonly` is the only guarantee portato itself makes.
- Never exposed, here and in the later stages: `accept-host`, passphrase and password entry, `forward`, the raw config, daemon and autostart lifecycle.

## Implementation notes

- Review round (independent review; all gates re-run): the style findings went into the follow-up chore commit - plain ASCII in the new SPEC lines, no phase numbers in the new comments, and two inherited dashes in moved-and-reworded doctor comments turned into hyphens. Two remainders stay as recorded decisions, not debt: a tag batch waits per tuber sequentially (worst case N * wait_seconds, and an IPC failure mid-batch returns a bare tool error that drops the already-collected results; the CLI's `enable --tag` also stops at the first error, but it prints progress as it goes - partial results or a bounded parallel wait is a future iteration), and the outcome enum has no "canceled" value (unreachable in practice: the server suppresses the answer when the request context is done). The doctor package having its tests in `internal/cmd` is already recorded in phase 54.
