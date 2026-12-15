#!/usr/bin/env bash
# Fails when the Go version go.mod pins on its `toolchain` line is not the newest patch release of
# its Go line (go1.26.x), as go.dev lists it. A release runs this, so a binary is never published
# with the security fixes of a newer patch missing. It is not a pull request check: a Go release
# would turn every open pull request red.
#
#   scripts/check-go-latest-patch.sh     (run from the repo root)
#
# GO_RELEASES_URL is where the release list is read from (default: go.dev). release_config_test.go sets it to a
# file of its own, so the check is tried against a fixed list before merge (GO_RELEASES_RETRIES, default 3, is its retries).
set -euo pipefail

fail() { echo "FAIL: $*" >&2; exit 1; }

pinned=$(sed -n 's/^toolchain \(go[0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)$/\1/p' go.mod)
[ -n "$pinned" ] || fail "go.mod has no 'toolchain goX.Y.Z' line"
line=${pinned%.*}

releases=$(curl -fsSL --retry "${GO_RELEASES_RETRIES:-3}" --retry-all-errors "${GO_RELEASES_URL:-https://go.dev/dl/?mode=json}") \
  || fail "could not read the Go release list from go.dev, so the newest patch is unknown"
newest=$(printf '%s' "$releases" | jq -r --arg line "$line" \
  '[.[].version | select(startswith($line + "."))] | map(ltrimstr($line + ".") | tonumber) | max // empty | "\($line).\(.)"')
[ -n "$newest" ] || fail "go.dev lists no ${line} release, so ${pinned} is not on a supported Go line"

[ "$pinned" = "$newest" ] || fail "go.mod pins ${pinned}, but the newest ${line} patch is ${newest}: set 'toolchain ${newest}' and re-run go mod tidy"
echo "ok: go.mod pins ${pinned}, the newest ${line} patch"
