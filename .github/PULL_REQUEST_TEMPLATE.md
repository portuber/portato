## Summary

<!-- What changes, and why. One or two sentences. -->

## Context

<!-- Link the issue or discussion, if any ("Fixes #N"). Anything larger than
     a small fix should have an issue agreed first — see CONTRIBUTING.md. -->

## Checklist

- [ ] One logical change per PR; follows the style of surrounding code.
- [ ] Tests cover the new behaviour (`make test` runs with `-race`).
- [ ] `make fmt`, `make vet`, and `make lint` are clean.
- [ ] Commit messages follow Conventional Commits (e.g. `fix(forward): …`).
- [ ] Docs updated **in this PR** when behaviour changes: `docs/SPEC.md` for
      IPC/auth/config contracts, `docs/ROADMAP.md` for phased work.
- [ ] An incompatible daemon IPC change (a removed endpoint, a renamed or
      retyped response field) bumps `ipcProtocolVersion` in
      `internal/daemon/server.go`; see the `/info` notes in `docs/SPEC.md`.
