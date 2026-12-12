---
phase: 64
title: "MCP server: registry listing"
status: in-progress
depends_on: [62, 63]
---

## Goal

The server can be installed from a client's MCP gallery instead of a config snippet typed by hand: VS Code's gallery and other aggregators read the official MCP registry.

## Background

Last stage of the MCP server (see Phase 61). Up to here a user installs the server by pasting a snippet. The registry adds a card with a one-click install; the card is public, so this stage waits until the server is complete.

## Tasks

- [ ] A `.mcpb` bundle per platform in each GitHub Release (`manifest.json` + the binary, command `portato mcp`), built by the release pipeline; the file name contains `mcp` and its SHA-256 is recorded.
- [ ] `server.json` in the repository: `name` `io.github.portuber/portato`, a description of at most 100 characters, `repository`, `version`, and one `packages` entry per bundle with `registryType: mcpb` and `transport: stdio`.
- [ ] `mcp-publisher validate server.json` in CI, and `mcp-publisher publish` on `v*` tags after the release workflow, authenticated with GitHub OIDC (`id-token: write`).
- [ ] Version check: `portato mcp` reads the daemon's version from `GET /healthz`; when it differs from its own, every tool result carries a one-line warning. The bundle ships its own copy of the binary, which can be older or newer than the daemon.
- [ ] Decide whether the bundle ships the full binary or a smaller build that contains only `portato mcp`; record the measured sizes.
- [ ] README: "Install from the gallery" for VS Code next to the snippets. SPEC: the publishing step in the release process.
- [ ] Maintainer-only, listed here so nothing is forgotten: the GitHub topics `mcp` and `mcp-server`, the right to publish under the `io.github.portuber` namespace (Owner role), and switching the workflow on.

## Definition of Done

- [ ] `mcp-publisher validate server.json` passes and runs in CI.
- [ ] A tagged release publishes the card: `curl "https://registry.modelcontextprotocol.io/v0.1/servers?search=portato"` lists it.
- [ ] VS Code's MCP gallery installs the server and `tools/list` works against a running daemon.
- [ ] A bundle whose version differs from the daemon's reports the mismatch in tool results (test).
- [ ] The publish credential is OIDC or an Environment secret, and SPEC says which.
- [ ] `make fmt && make vet && make test && make lint` clean.

## Verification

```sh
mcp-publisher validate server.json
curl "https://registry.modelcontextprotocol.io/v0.1/servers?search=portato"
go test ./internal/mcp/... -run 'TestMCPVersion' -v
```

## Technical details

- The registry stores metadata only; the bundles stay on the GitHub Release. Package types are npm, pypi, nuget, cargo, oci and mcpb; for a Go binary `mcpb` is the one that needs no extra infrastructure.
- The registry is a preview (API freeze v0.1): a breaking change or a data reset can force a republish.
- A registry token can overwrite every `io.github.portuber/*` server. The registry's own advice is OIDC, or an Environment secret guarded by branch rules or a required reviewer.
- Closing this phase needs a release tag, and the agent never cuts or pushes tags: the maintainer runs `make release-*` once the workflow is in place.
- As of December 2026 Zed does not read the registry (its transition is announced, not released); Zed users keep the `context_servers` snippet from Phase 61.
- The order is deliberate: the card is public, and a half-finished server in a gallery costs more than no card at all.
