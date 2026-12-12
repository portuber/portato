#!/bin/sh
# Render the registry server.json for one release (Phase 64): take the
# checked-in skeleton, stamp the real version, and rebuild the packages
# array from the .mcpb bundles the build post-hook packed into dist/mcp/
# (download URLs on the tag's GitHub Release + fileSha256 of the actual
# files, which registry clients verify before installing).
#
#   scripts/registry-server.sh <tag> <dist-dir>
#
# <tag> is the release tag (vX.Y.Z) and <dist-dir> is goreleaser's dist.
# The result is <dist-dir>/server.json, which the release workflow hands
# to mcp-publisher (validate + publish). The skeleton's own version and
# fileSha256 values are placeholders that CI validates; they are never
# published as-is.
set -eu

tag=$1
dist=$2

if [ -z "$tag" ] || [ -z "$dist" ]; then
    echo "usage: registry-server.sh <tag> <dist-dir>" >&2
    exit 1
fi
if [ ! -d "$dist/mcp" ]; then
    echo "registry-server: $dist/mcp not found (run after the goreleaser build)" >&2
    exit 1
fi

version=${tag#v}
skeleton=$(dirname "$0")/../server.json

hash_one() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | cut -d' ' -f1
    else
        shasum -a 256 "$1" | cut -d' ' -f1
    fi
}

set -- "$dist"/mcp/portato-mcp_"$version"_*.mcpb
if [ ! -f "$1" ]; then
    echo "registry-server: no portato-mcp_v${version}_*.mcpb under $dist/mcp" >&2
    exit 1
fi

pkgs=$(mktemp)
trap 'rm -f "$pkgs"' EXIT
: > "$pkgs"
for f in "$@"; do
    base=$(basename "$f")
    sha=$(hash_one "$f")
    jq -n --arg id "https://github.com/portuber/portato/releases/download/${tag}/${base}" \
          --arg sha "$sha" \
          '{registryType: "mcpb", identifier: $id, fileSha256: $sha, transport: {type: "stdio"}}' \
        >> "$pkgs"
done

jq -s '.' "$pkgs" > "${pkgs}.array"
jq --arg ver "$version" --slurpfile pkgs "${pkgs}.array" \
    '.version = $ver | .packages = $pkgs[0]' "$skeleton" > "$dist/server.json"
rm -f "$pkgs" "${pkgs}.array"

echo "registry-server: wrote $dist/server.json ($(printf '%s\n' "$@" | grep -c .) packages, version $version)"
