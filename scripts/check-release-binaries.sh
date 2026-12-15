#!/usr/bin/env bash
# Checks the Linux binaries a GoReleaser build left in a dist folder, as the release publishes them:
# both architectures are there, each is statically linked, built with cgo off, and reports the Go
# version go.mod pins on its `toolchain` line.
#
#   scripts/check-release-binaries.sh [dist-dir]     (run from the repo root; dist-dir defaults to dist)
set -euo pipefail

dist=${1:-dist}
fail() { echo "FAIL: $*" >&2; exit 1; }

pinned=$(sed -n 's/^toolchain \(go[0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)$/\1/p' go.mod)
[ -n "$pinned" ] || fail "go.mod has no 'toolchain goX.Y.Z' line, so a build takes whatever Go version the machine has"

for arch in amd64 arm64; do
  bins=$(find "$dist" -type f -name '*.plugin' -path "*_linux_${arch}*")
  [ -n "$bins" ] && [ "$(printf '%s\n' "$bins" | wc -l)" -eq 1 ] \
    || fail "expected exactly one linux/${arch} binary under ${dist}, found: ${bins:-none}"
  bin=$bins

  info=$(go version -m "$bin")
  built=$(printf '%s\n' "$info" | head -n 1 | sed 's/^.*: //')
  [ "$built" = "$pinned" ] || fail "${bin} was built with ${built}, but go.mod pins ${pinned}"
  printf '%s\n' "$info" | grep -qx "$(printf '\tbuild\tCGO_ENABLED=0')" \
    || fail "${bin} was built with cgo on"

  kind=$(file "$bin")
  case "$kind" in
    *interpreter*) fail "${bin} is dynamically linked: ${kind}" ;;
    *"statically linked"* | *"static-pie linked"*) ;;
    *) fail "${bin} is not statically linked: ${kind}" ;;
  esac

  echo "ok: linux/${arch} ${bin}: ${built}, cgo off, statically linked"
done
