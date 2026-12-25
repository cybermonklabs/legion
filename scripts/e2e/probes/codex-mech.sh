#!/usr/bin/env bash
set -euo pipefail
: "${PROOF_JOB_NAME:?Run this on the build service}"
probe_dir=$(realpath "$(dirname "$0")")
output=$(realpath -m "${1:?Pass an evidence directory under /work}")
case "$output" in /work/*) ;; *) printf 'Evidence directory must be under /work\n' >&2; exit 2 ;; esac
scratch=$(mktemp -d /work/tmp/codex-mech.XXXXXXXX)
trap 'rm -rf -- "$scratch"' EXIT
printf '%s\n' '{"private":true,"dependencies":{"@openai/codex":"0.171.0","@xterm/headless":"6.0.0","ws":"8.18.3"}}' > "$scratch/package.json"
(cd "$scratch" && /work/bin/rt-npm-cache bun install)

package() {
  local path=$1 digest=$2 archive="$scratch/${1##*/}"
  curl -fsSL "https://deb.debian.org/debian/pool/main/$path" -o "$archive"
  printf '%s  %s\n' "$digest" "$archive" | sha256sum --check --status
  dpkg-deb -x "$archive" "$scratch/proot"
}
package p/proot/proot_5.1.0-1.3_amd64.deb ba51946d76c0a681c034b93266d870db7e21b0d3230a4d2dea3bffb556271aeb
package t/talloc/libtalloc2_2.3.1-2+b1_amd64.deb 9a870146bfb43e8104a8fe4b2e395c65c8ca2fe30bc617e3a2ec51968b2255da
bun "$probe_dir/codex-mech.ts" "$scratch" "$output"
