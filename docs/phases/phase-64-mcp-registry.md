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

- [x] A `.mcpb` bundle per platform in each GitHub Release (`manifest.json` + the binary, command `portato mcp`), built by the release pipeline; the file name contains `mcp` and its SHA-256 is recorded.
- [x] `server.json` in the repository: `name` `io.github.portuber/portato`, a description of at most 100 characters, `repository`, `version`, and one `packages` entry per bundle with `registryType: mcpb` and `transport: stdio`.
- [x] `mcp-publisher validate server.json` in CI, and `mcp-publisher publish` on `v*` tags after the release workflow, authenticated with GitHub OIDC (`id-token: write`).
- [x] Version check: `portato mcp` reads the daemon's version from `GET /healthz`; when it differs from its own, every tool result carries a one-line warning. The bundle ships its own copy of the binary, which can be older or newer than the daemon.
- [x] Decide whether the bundle ships the full binary or a smaller build that contains only `portato mcp`; record the measured sizes.
- [x] README: "Install from the gallery" for VS Code next to the snippets. SPEC: the publishing step in the release process.
- [ ] Maintainer-only, listed here so nothing is forgotten: the GitHub topics `mcp` and `mcp-server`, the right to publish under the `io.github.portuber` namespace (Owner role), and switching the workflow on.

## Definition of Done

- [x] `mcp-publisher validate server.json` passes and runs in CI.
- [ ] A tagged release publishes the card: `curl "https://registry.modelcontextprotocol.io/v0.1/servers?search=portato"` lists it.
- [ ] VS Code's MCP gallery installs the server and `tools/list` works against a running daemon.
- [x] A bundle whose version differs from the daemon's reports the mismatch in tool results (test).
- [x] The publish credential is OIDC or an Environment secret, and SPEC says which.
- [x] `make fmt && make vet && make test && make lint` clean.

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

## Implementation notes

- **mcp-publisher, not goreleaser's `mcp:` section.** goreleaser v2.13+
  can publish registry cards, but its package types are npm/pypi/nuget/cargo/
  oci - not `mcpb` - and it cannot build `.mcpb` bundles. So the bundles are
  packed by a build post-hook (`scripts/mcpb-pack.sh`) and the card by
  `mcp-publisher` (validate in CI, publish on tags).
- **Bundle layout:** zip of `manifest.json` + `portato` (`.exe` on Windows),
  `entry_point portato`, `command ${__dirname}/portato mcp`,
  `compatibility.platforms` mapped darwin/linux/win32, manifest version
  bare semver. File name `portato-mcp_<version>_<os>_<arch>.mcpb`: contains
  `mcp` (the registry rule) and bare semver (release versions have no `v`,
  snapshot ones do; the render script strips the tag prefix the same way).
- **Full binary, not an mcp-only build** (measured 2026-12-12,
  darwin/arm64, `-s -w`): full 14,288,530 bytes, mcp-only 4,195,730 bytes;
  bundles zip to 5.3-6.0 MB. One artifact per release keeps the bundle
  binary and the daemon on the same version lineage - the exact thing the
  version warning compares.
- **server.json:** the checked-in skeleton carries placeholder version
  `0.0.0` and zero hashes (valid against the live schema; never published).
  `scripts/registry-server.sh <tag> <dist>` renders the real document from
  the tag, the bundle URLs and their SHA-256; validated against the live
  registry in the CI smoke test and locally with a snapshot build.
- **Publish job:** gated behind the `MCP_REGISTRY_PUBLISH` repository
  variable (skipped shows in every tag run until the maintainer flips it),
  OIDC login, no stored secret. mcp-publisher comes from a pinned
  cosign-verified download (composite action); its certificate identity was
  checked against the sigstore bundle SAN.
- **Version warning:** `client.DaemonVersion()` decodes `GET /healthz`
  (the body already carried `version`; no daemon change, so no
  `ipcProtocolVersion` bump and no vscode-repo mirror). `handleToolsCall`
  dials per call and prepends one text block while the versions differ;
  dev/empty versions are not comparable (the Phase 49 rule), a down daemon
  warns nothing.
- **Registry check command** (the DoD curl) hits the v0.1 preview API; the
  `mcp-registry` CI job talks to the same schema for validation.
- **Re-run gotcha (found on the v1.15.0 tag):** "Re-run all jobs" on a
  completed release run fails with this config, and a config fix cannot
  reach it - the re-run checks out the tag's commit, not main. Two hits:
  goreleaser reuses the existing release but a re-upload of a same-named
  asset answers 422, and with `replace_existing_artifacts` unset (an
  opt-in option, confirmed against the goreleaser source) that error is
  unrecoverable; upload-artifact v4 would then 409 on the previous
  attempt's `registry-server-json` artifact (`overwrite` is opt-in too).
  The recovery is a new patch tag, not a re-run: v1.15.1 was cut exactly
  for that, to publish the card after `MCP_REGISTRY_PUBLISH` was enabled
  post-v1.15.0. The loud failure is a feature - silent asset replacement
  is the mutable-release hazard goreleaser's own immutable-releases move
  warns about.
