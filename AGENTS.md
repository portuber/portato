# AGENTS.md

Briefing for AI agents working on **Portato**. Read this first.

## Project

Portato — SSH port-forwarding manager with a TUI. One Go binary, several
modes: smart launcher (`portato`), background daemon (`portato daemon`),
TUI client (`portato attach`), CLI commands (`list/enable/disable/restart`),
and autostart (`install/uninstall`). Native SSH via `golang.org/x/crypto/ssh`
(no system `ssh` dependency).

Source of truth:

- `docs/SPEC.md` — stack, architecture, config, IPC, TUI.
- `docs/ROADMAP.md` — phase status (the live view).
- `docs/CONVENTIONS.md` — how phases are planned and implemented.
- `docs/phases/phase-N-*.md` — per-phase plans and Definition of Done.

Module: `github.com/portuber/portato` (Go 1.26+).

## Layout

```
cmd/portato/      binary entrypoint (cobra root)
internal/
  cmd/                cobra commands (root + subcommands)
  config/             YAML config load/save/validation (phase 1)
  forward/            tunnel engine, native SSH (phase 2)
  importer/           ~/.ssh/config forward import (phase 48)
  fdpass/             SCM_RIGHTS listener transfer for the hand-off (phase 16)
  controller/         Controller interface + local/remote (phase 3+)
  secret/             identity passphrase cache + OS keyring (phase 19)
  daemon/             HTTP server over unix socket (phase 4)
  client/             HTTP client over unix socket (phase 4)
  ipctoken/           daemon IPC bearer token (phase 18)
  tui/                bubbletea UI (phase 3)
  logo/               version/help logo banner (phase 24)
  service/            autostart: launchd/systemd (phase 6)
  log/                slog setup + rotating writer (phase 13)
  sshtest/            in-process SSH server test fixture (phase 16 E2E)
  mcp/                stdio MCP server: read-only, toggle and CRUD tools (phases 61-63)
  health/             status/wait verdict poll over the daemon list (phase 54)
  doctor/             doctor findings corpus, text + --json (phase 54)
```

## Build & verify

```
make build            # -> bin/portato
make run              # go run ./cmd/portato
make test             # go test -race ./...
make vet              # go vet ./...
make lint             # golangci-lint run ./... (predeclared + gocyclo@15)
make fmt              # gofmt -w .
```

Run after every change: `make fmt && make vet && make test`. Run `make lint`
before closing a phase (it guards against builtin shadowing and high
cyclomatic complexity — the codefactor.io issue classes; requires
golangci-lint v1.x). Before closing a phase, ensure all of these are clean:

- `go build ./...` succeeds;
- `gofmt -l .` is empty;
- `go vet ./...` is clean;
- `golangci-lint run ./...` is clean (i.e. `make lint`);
- the phase's tests are green, e.g. `go test ./internal/config/... -v`.

## CI

`.github/workflows/ci.yml` runs on pushes to `main` and on pull requests:
vet, fmt, test (`-race`) and lint on Linux, cross-compile for six targets, a
Windows smoke job, and vet + test on macOS. Two states there are not code
failures:

- The macOS job is **skipped** while the repository variable
  `PAUSE_MACOS_CI` is set (Settings -> Secrets and variables -> Actions).
  It pauses the job while GitHub-hosted macOS runners are short; remove
  the variable once they are available again.
- A job **cancelled** about 15 minutes after queueing, with the annotation
  "The job was not acquired by Runner of type hosted", never ran: GitHub
  had no runner for it. Re-run it later; `timeout-minutes` plays no part.

`security.yml` runs govulncheck on pull requests, pushes and weekly. When
it fails on a reachable stdlib vulnerability, raise the `toolchain` line in
`go.mod` to the version the scan names as the fix: `make release` runs the
same scan under the pinned toolchain and aborts on findings. Run the scan
as `GOTOOLCHAIN=<pinned> govulncheck ./...`; a bare `go` picks the newest
local toolchain when it is newer than the pinned one.

## Phases (GSD)

- Phase statuses are `[ ]` (pending) / `[~]` (in progress) / `[x]` (done), kept
  **in sync in two places**: the YAML frontmatter of `docs/phases/phase-N-*.md`
  (`status: todo|in-progress|done`) and the table in `docs/ROADMAP.md`. Update
  both in a single pass.
- A phase starts only on an explicit human command ("start phase N"), and only
  after every phase in its `depends_on` is `[x]`. Only **one** phase may be
  `[~]` at a time.
- On "complete phase N": verify every DoD item is actually met, then flip
  `[~]→[x]`. If something is missing, report it and do **not** mark `[x]`.
- "Tasks" and "Definition of Done" checklists inside a phase file are
  independent lists; check them off as the work lands.

## Commits

Follow Conventional Commits — see `docs/CONVENTIONS.md` §Commits for the full
spec. Quick reference:

- `docs(phase-N): start` / `docs(phase-N): complete` — phase lifecycle.
- `feat(<scope>): …` — implementation within a phase.
- `docs(<scope>): …` — SPEC / CONVENTIONS / ROADMAP edits.
- `chore(<scope>): …` — tooling, deps, Makefile.

Non-trivial commits include a body: **what changed and why**.

## Releases

The agent never cuts or pushes release tags — releases are the maintainer's
manual step, always through the Makefile: `make release-patch` /
`make release-minor` / `make release-major` (or `make release VERSION=vX.Y.Z`
for an explicit tag). The target runs govulncheck, prints the planned tag and
the commits landing on main, asks y/N, then pushes `main`, creates the
annotated tag and pushes it. Pick the level per `docs/VERSIONING.md`.

## Operating rules

- **Do not push** to any remote unless explicitly asked. Local commits only.
- Do not rewrite history that has been pushed. Rewriting local history is OK
  only when explicitly requested.
- Do not edit `docs/SPEC.md` silently; if reality diverges from the spec, fix
  the spec and mention it in the commit. If unsure — ask.
- Do not change global git config. Local repo config is fine when a task needs it.
- Do not add comments to code unless asked.
- Do not pin the current release version in docs (ROADMAP/README/SPEC) — it
  churns every release. Reference `VERSIONING.md`'s policy or link
  `/releases/latest`; an exact `vX.Y.Z` lives only in git tags and the per-phase
  historical "shipped in vX.Y.Z" notes (which are facts, not the current version).

## Sibling repo (read-only, no prompt)

`../portato-vscode` — the VS Code extension repo, a client of this daemon.
Reading it is allowed without a prompt where a local
`.opencode/opencode.json` exists (gitignored; copy
`.opencode/opencode.jsonc.example` and adjust the paths); editing it from
this session is not — changes there land in its own session. When the
daemon IPC contract changes (`internal/daemon/server.go`,
`internal/forward/state.go`), remember that `portato-vscode/src/types.ts`
mirrors it and needs a matching update in that repo. An incompatible change
(a removed endpoint, a renamed or retyped response field) also means bumping
`ipcProtocolVersion` in `internal/daemon/server.go`: clients read it from
`GET /info` as the version of the whole contract. Backward-compatible
additions leave it as is (see the `/info` notes in `docs/SPEC.md`).

## Current focus

See `docs/ROADMAP.md` — "Current focus" and the phase status table.
