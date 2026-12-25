#!/usr/bin/env bash
set -euo pipefail
: "${PROOF_JOB_NAME:?Run this on the build service}"
probe_dir=$(realpath "$(dirname "$0")")
output=$(realpath -m "${1:?Pass an evidence directory under /work}")
probe_deps=$(mktemp -d /work/tmp/codex-served-deps.XXXXXXXX)
trap 'rm -rf -- "$probe_deps"' EXIT
printf '%s\n' '{"private":true,"dependencies":{"@openai/codex":"0.171.0","@xterm/headless":"6.0.0","ws":"8.18.3"}}' > "$probe_deps/package.json"
(cd "$probe_deps" && /work/bin/rt-npm-cache bun install)

package() {
  local path=$1 digest=$2 archive="$probe_deps/${1##*/}"
  curl -fsSL "https://deb.debian.org/debian/pool/main/$path" -o "$archive"
  printf '%s  %s\n' "$digest" "$archive" | sha256sum --check --status
  dpkg-deb -x "$archive" "$probe_deps/managed-control"
}
package p/proot/proot_5.1.0-1.3_amd64.deb ba51946d76c0a681c034b93266d870db7e21b0d3230a4d2dea3bffb556271aeb
package t/talloc/libtalloc2_2.3.1-2+b1_amd64.deb 9a870146bfb43e8104a8fe4b2e395c65c8ca2fe30bc617e3a2ec51968b2255da
bun "$probe_dir/codex-served.ts" run "$probe_deps" "$output"
