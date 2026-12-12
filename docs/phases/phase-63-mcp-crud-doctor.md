---
phase: 63
title: "MCP server: add/update tools + `doctor`"
status: in-progress
depends_on: [54, 61]
---

## Goal

An agent can create a tunnel from a description, change the given fields of an existing one, and find out why the setup is broken.

## Background

Stage three of the MCP server (see Phase 61). The daemon side is complete: `client.AddTuber` / `UpdateTuber` and the comment-preserving persist behind them. Two things make this stage riskier than the first two. `GET /config` returns SOCKS5 passwords in clear text, and `PUT /tubers/{name}` replaces the whole tuber, so a partial change sent as a whole tuber is the Phase 52 field-loss bug again. And a model chooses the values, including the bind address of a `remote` tunnel.

## Tasks

- [ ] `add_tuber`: `name`, `type`, `ssh`, `local`, `remote` and the optional `identity`, `jump`, `tags`, `enabled`, `password_auth`, `socks5_user`; the same validation as `portato add`. The new tuber starts disabled unless `enabled` is set.
- [ ] `update_tuber`: `name` plus any of `ssh`, `local`, `remote`, `identity`, `jump`, `tags`, `enabled`, `password_auth`, `socks5_user`, the fields `portato set` accepts. Read-modify-persist with the Phase 53 `set` overlay: untouched fields survive by construction.
- [ ] No tool takes or returns a secret: there is no `socks5_password`, SSH password or passphrase argument, and no result carries one. A `dynamic` tunnel inherits `defaults.socks5_*`; if it needs its own, the user sets it outside the MCP session.
- [ ] Bind guard: for `type: remote` a bare port in `remote` binds all interfaces, so the tools require an explicit address (`127.0.0.1:port` or another host) and refuse a bare port with that explanation.
- [ ] `doctor`: returns the Phase 54 `doctor --json` findings. No probe argument: `--probe` opens an SSH connection to every configured host.
- [ ] No `delete_tuber`. Deleting is irreversible and stays with `portato rm <name> --yes`.
- [ ] Tests: add creates a tuber that `portato list` shows; update changes only the given fields; a tuber with a SOCKS5 password keeps it and no tool result contains it; the bind guard; doctor equals `doctor --json`.
- [ ] README and SPEC: the tool table and the "no secrets" rule.

## Definition of Done

- [ ] `add_tuber` creates a tuber that `portato list` shows, and comments elsewhere in `config.yaml` survive the write.
- [ ] `update_tuber` changes only the given fields; a tuber with a SOCKS5 password keeps it, and a test asserts that no tool result ever contains it.
- [ ] A `remote` tunnel with a bare-port `remote` is refused unless an explicit bind address is given.
- [ ] `doctor` returns the same findings as `doctor --json`.
- [ ] README and SPEC are updated.
- [ ] `make fmt && make vet && make test && make lint` clean.

## Verification

```sh
go test ./internal/mcp/... -run 'TestMCP(Add|Update|Doctor|BindGuard|NoSecrets)' -v
```

## Technical details

- All MCP tools need a running daemon and go through `internal/client`. The CLI keeps its direct-file fallback; the server does not get one.
- `update_tuber` reads, overlays and writes inside the portato process and strips secrets from anything it returns. `GET /config` is the only way to read the current tuber, so the secret passes through memory but never leaves the process.
- The overlay `portato set` applies (`applySetFlags` in `internal/cmd/crud.go`) is flag-driven, and `internal/cmd` imports `internal/mcp`, so the import cannot go the other way. Extract the field-by-field merge both callers share rather than duplicating it.
- The tools mirror `portato add` / `set` on purpose: one set of names and validation rules, so a user reading the README recognizes both.
