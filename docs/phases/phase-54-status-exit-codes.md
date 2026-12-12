---
phase: 54
title: "status / wait + machine-readable exit codes"
status: done
depends_on: []
---

## Goal

Scripts, CI and systemd units can ask "is this tunnel healthy?" and get the answer in the exit code: `portato status <name>`, `portato wait <name>`, plus `doctor --json` and a machine-readable `update check`.

## Background

`list --json` (a raw `[]forward.Status`) is the only machine surface today. `update check` returns 0 both when up-to-date and when an update exists (`update.go:52-53`); `doctor` has no `--json`. Nothing answers "healthy?" without parsing text.

## Tasks

- [x] `portato status <name>`: prints state (+ error text); exit codes: 0 connected, 1 error, 2 off, 3 connecting/reconnecting, 4 unknown tuber, 5 daemon unreachable.
- [x] `portato wait <name> [--timeout 30s]`: blocks until connected or timeout; same exit codes.
- [x] `doctor --json`: structured findings.
- [x] `update check --json` and a distinct exit code for "update available" (separate class from the tunnel codes).
- [x] Exit-code table documented in help text and SPEC.

## Definition of Done

- [x] `portato status <name>; echo $?` returns 0 for a connected tuber, 1 for an errored one; `wait` honours `--timeout`.
- [x] `doctor --json` output parses; `update check` exit codes distinguish the verdicts.
- [x] The exit-code table is in the help text and SPEC.
- [x] `make fmt && make vet && make test && make lint` clean.

## Verification

```sh
go test ./internal/cmd/... -run 'TestStatus|TestWait|TestDoctorJSON' -v
```

## Technical details

- Exit codes are CLI stability surface ⇒ document in SPEC and treat as contract (additive ⇒ MINOR).
- `wait` polls over IPC with a short interval/backoff, not a busy loop.
- The MCP tools reuse two outputs of this phase: the `wait` poll (Phase 62) and
  the `doctor --json` findings (Phase 63). Keep both in functions a caller
  outside `internal/cmd` can reach, not inline in the command bodies.

## Implementation notes

- The verdict plumbing is a typed `exitError` returned by RunE and mapped by
  `cmd.ExitCode` in `main.go` (a non-verdict error still exits 1). A
  messageless verdict stays silent on stderr: the state/verdict line on stdout
  is the whole output; wrapped errors (daemon-down hint, unknown tuber) print
  once via `printSilencedError` as before.
- The wait poll lives in `internal/health` over a List-only `Lister` interface
  (satisfied by `*client.Client` and `mcp.DaemonClient`); 200ms growing to a
  1s cap, ctx-aware, timeout 0 = forever. `wait` maps a List failure
  mid-wait to code 5 (the daemon stopped answering) and Ctrl-C to the
  last-seen state's code.
- The doctor corpus moved into `internal/doctor` (`Run(Options) Report`,
  text lines streamed byte-identically; the cmd seam vars wire into Options,
  so the existing doctor tests run unchanged). `--json` prints
  `{"version","commit","built","findings":[{"check","status","detail"}],
  "failed":N}`; the Phase-49 consent ask never fires under `--json`.
  `processIsPortato` and the `autostartInstalled` platform pair moved with
  the corpus; `stop`'s seam points at `doctor.ProcessIsPortato`.
- `update check`: 10 update available, 11 not comparable (dev build /
  malformed latest), 0 up to date, 1 on error; `--json` emits
  `{"current","latest","verdict","url"}`. The cache is still fed only by
  comparable verdicts. `updateCheckCmd` gained SilenceUsage/SilenceErrors:
  the verdict codes made non-nil returns a happy path, and cobra was dumping
  usage under them (caught on the live run).
- Live-verified against the running daemon: status 0 (connected tuber) /
  2 (off tuber) / 4 (unknown name); wait 0 instantly on connected, "timed
  out after 1s" + 2 on an off tuber under `--timeout 1s`; `doctor --json`
  parses (23 findings, 0 failed); `update check` exits 11 on this dev build
  with both text and `--json`. The errored-tuber code 1 is covered by unit
  tests (no live errored tuber; forcing one would mutate the daemon).
- Windows note: `wait` uses `signal.NotifyContext(os.Interrupt, syscall.SIGTERM)`
  like `mcp`; the moved platform files cross-compile for windows/linux
  (`GOOS=windows GOARCH=amd64 go build ./...` clean).
- Review round (two independent reviewers; all gates re-run, live checks
  repeated): `status` now maps a List failure after a successful dial to
  the daemon-down verdict (5), mirroring `wait` - the one real defect
  found (a script would have read "tuber error" instead of "daemon
  gone"). `health.WaitFor` rejects a negative timeout, and its error
  paths keep a new `WaitNone` outcome instead of a zero value that read
  as connected (a trap for the future MCP callers). The verdict constant
  `ExitError` was renamed `ExitStateError` (it collided with the
  `exitError` type by case alone). `TestDoctorUpdateLine` drives the
  corpus with deterministic seams (no host `ps`/PATH/socket probes). The
  interrupt-before-first-answer exit (1) is documented in the wait help
  and SPEC, as is "no document on error" for `update check --json`. New
  code comments follow the maintainer's plain-ASCII rule (no em dashes,
  no phase numbers in comments; verbatim moved text is untouched).
  Consciously skipped: panicking on `exitErr(0)` (the degradation is
  safe and tested) and the deliberate `fileExists` duplication between
  cmd and doctor.
- Review round 2 (over the two fix commits): every round-1 finding
  closed, no new defects, verdict mergeable. Its three non-blocking
  remainders stay as recorded decisions, not debt:
  `WaitOutcome.String()` is kept (the tests print it via %v, and the MCP
  wait tools will be its first production caller); the moved corpus text
  keeps its em dashes (the round-1 scoping of new comments only stands;
  a repo-wide ASCII pass would be a separate maintainer decision); and
  the two-level negative-timeout validation (CLI + API) is deliberate,
  each layer serving a different caller.
