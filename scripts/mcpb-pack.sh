#!/bin/sh
# Pack one goreleaser build target into an .mcpb bundle (Phase 64): a zip
# holding manifest.json and the portato binary, so MCP clients install the
# stdio server from a gallery instead of a pasted config snippet. The
# official MCP registry lists the bundles through server.json; its rule is
# that the download URL contains "mcp", hence the file name.
#
# Invoked by .goreleaser.yml per build target:
#   scripts/mcpb-pack.sh <binary path> <goos>_<goarch> <version>
#
# Output: dist/mcp/portato-mcp_<version>_<goos>_<goarch>.mcpb, which
# release.extra_files uploads to the GitHub Release and
# checksum.extra_files records in checksums.txt.
#
# The bundle ships the full portato binary (measured Phase 64: 14.3 MB
# stripped vs 4.2 MB for an mcp-only build): one artifact per release keeps
# the bundle binary and the daemon on the same version lineage, which the
# portato mcp version warning relies on.
set -eu

bin=$1
target=$2
version=$3

if [ -z "$version" ]; then
    echo "mcpb-pack: empty version" >&2
    exit 1
fi

os=${target%%_*}
# The target is <goos>_<goarch>_<abi> (e.g. darwin_arm64_v8.0); keep the
# plain goarch for the file name.
arch=${target#*_}
arch=${arch%%_*}

case $os in
darwin) plat=darwin ;;
linux) plat=linux ;;
windows) plat=win32 ;;
*) echo "mcpb-pack: unsupported GOOS $os" >&2; exit 1 ;;
esac

exe=
if [ "$os" = windows ]; then
    exe=.exe
fi
if [ ! -f "$bin" ]; then
    echo "mcpb-pack: binary $bin not found" >&2
    exit 1
fi

# The mcpb manifest version is bare semver; goreleaser versions already come
# without the v, this just tolerates one. The file name uses the same bare
# form so registry-server.sh (which strips the v from the tag) finds the
# bundles on both release and snapshot builds.
mversion=${version#v}

name="portato-mcp_${mversion}_${os}_${arch}.mcpb"
# Resolve dist relative to the binary (dist/<target>/portato), so the hook
# works regardless of the working directory goreleaser gives it.
outdir="$(dirname "$(dirname "$bin")")/mcp"
mkdir -p "$outdir"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp "$bin" "$work/portato$exe"
chmod +x "$work/portato$exe"

cat > "$work/manifest.json.in" <<'EOF'
{
  "manifest_version": "0.3",
  "name": "portato",
  "display_name": "Portato",
  "version": "@MVERSION@",
  "description": "Let AI agents see and manage your SSH port-forwarding tunnels through the portato daemon.",
  "long_description": "Portato is an SSH port-forwarding manager. This bundle runs its stdio MCP server: an editor agent can list the tunnels, read their logs, enable, disable or restart them (one or a whole tag group), change their settings and diagnose the local setup. It talks to the portato daemon over its local socket and never exposes secrets or host-key decisions. Install portato itself from https://github.com/portuber/portato/releases; the server warns in every tool result while the bundle binary and the daemon differ in version.",
  "author": {
    "name": "Valerii Kipkaev",
    "email": "kipkaev@kipkaev.name",
    "url": "https://kipkaev.name"
  },
  "repository": {
    "type": "git",
    "url": "https://github.com/portuber/portato.git"
  },
  "homepage": "https://github.com/portuber/portato",
  "documentation": "https://github.com/portuber/portato#readme",
  "support": "https://github.com/portuber/portato/issues",
  "license": "MIT",
  "keywords": ["ssh", "port-forwarding", "tunnels", "portato"],
  "server": {
    "type": "binary",
    "entry_point": "portato@EXE@",
    "mcp_config": {
      "command": "${__dirname}/portato@EXE@",
      "args": ["mcp"]
    }
  },
  "tools": [
    {"name": "list_tubers", "description": "List all configured SSH port-forwarding tubers and their current status."},
    {"name": "get_tuber_logs", "description": "Return recent Info-and-above log lines for a single tuber."},
    {"name": "doctor", "description": "Diagnose the local portato setup and return the findings."},
    {"name": "enable_tuber", "description": "Enable a tuber, or every tuber with a tag, and wait for the settled state."},
    {"name": "disable_tuber", "description": "Disable a tuber, or every tuber with a tag."},
    {"name": "restart_tuber", "description": "Restart a tuber, or every tuber with a tag, and wait for the settled state."},
    {"name": "add_tuber", "description": "Create a tuber in config.yaml from the arguments and apply it on the daemon."},
    {"name": "update_tuber", "description": "Change the given fields of an existing tuber, carrying the rest over."}
  ],
  "tools_generated": false,
  "compatibility": {
    "platforms": ["@PLAT@"]
  }
}
EOF
sed -e "s/@MVERSION@/$mversion/" -e "s/@PLAT@/$plat/" -e "s/@EXE@/$exe/g" \
    "$work/manifest.json.in" > "$work/manifest.json"
rm "$work/manifest.json.in"

# -X keeps extra file attributes out of the zip; the manifest leads the
# archive so a client that reads it first does not seek the whole file.
# $outdir is absolute (derived from the binary path).
(cd "$work" && zip -q -X "$outdir/$name" manifest.json "portato$exe")

echo "mcpb-pack: wrote $outdir/$name"
