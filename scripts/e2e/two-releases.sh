#!/usr/bin/env bash
set -euo pipefail

parts=(a b events imported imported-steps roles routes)
part=${1:-}
if [[ $# -eq 1 && $part == --list-parts ]]; then
  printf '%s\n' "${parts[@]}"
  exit 0
fi
valid=false
for known in "${parts[@]}"; do
  if [[ $part == "$known" ]]; then valid=true; break; fi
done
if [[ $# -gt 1 || ($# -eq 1 && $valid == false) ]]; then
  printf 'usage: %s [--list-parts | part]; parts: %s\n' "$0" "${parts[*]}" >&2
  exit 2
fi
if [[ -n ${TWO_RELEASES_DECLARED_PARTS+set} && $TWO_RELEASES_DECLARED_PARTS != "${parts[*]}" ]]; then
  printf 'two-releases.sh: Bazel declares the parts "%s" (TWO_RELEASES_PARTS in scripts/e2e/lib/proofs.bzl) and this script runs "%s": make the two lists the same\n' "$TWO_RELEASES_DECLARED_PARTS" "${parts[*]}" >&2
  exit 2
fi

root=$(cd "$(dirname "$0")/../.." && pwd)
if [ -z "${TEST_SRCDIR:-}" ]; then
  cd "$root"
  targets=()
  for known in "${parts[@]}"; do
    if [[ -z $part || $part == "$known" ]]; then targets+=("//scripts:two_releases_${known//-/_}_test"); fi
  done
  exec bazel test "${targets[@]}"
fi
if [[ -z $part ]]; then
  printf 'two-releases.sh: under Bazel each target names one part of: %s\n' "${parts[*]}" >&2
  exit 2
fi
export LEGION_E2E_REPO_ROOT="$root"
export TWO_RELEASES_PART=$part
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
earlier=$(mktemp -d "${TEST_TMPDIR:?}/earlier.XXXXXXXX")
source_tar=$(runfile "${LEGION_E2E_TWO_RELEASES_ARCHIVE:?}")
install_tar=$(runfile "${LEGION_E2E_TWO_RELEASES_INSTALL:?}")
unpack_earlier() {
  tar -xf "$source_tar" -C "$earlier" &
  local source=$!
  tar -xf "$install_tar" -C "$earlier" || return 1
  wait "$source" || return 1
  local manifest name
  for manifest in "$earlier"/packages/*/package.json "$earlier"/plugins/*/package.json; do
    name=$(jq -r '.name // empty' "$manifest") || return 1
    [[ -n $name && ! -e $earlier/node_modules/$name ]] || continue
    mkdir -p "$(dirname "$earlier/node_modules/$name")" || return 1
    ln -s "$(dirname "$manifest")" "$earlier/node_modules/$name" || return 1
  done
  : >"$earlier.unpacked"
}
unpack_earlier >"$earlier.log" 2>&1 || : >"$earlier.failed" &
export LEGION_E2E_TWO_RELEASES_CLIENT=$earlier
if [[ -n ${LEGION_E2E_TWO_RELEASES_LEGIOND:-} ]]; then
  LEGION_E2E_TWO_RELEASES_DAEMON_A=$(dirname "$(runfile "$LEGION_E2E_TWO_RELEASES_LEGIOND")")
  export LEGION_E2E_TWO_RELEASES_DAEMON_A
fi
if [[ -n ${LEGION_E2E_TWO_RELEASES_EARLIER_SERVER:-} ]]; then
  LEGION_E2E_TWO_RELEASES_EARLIER_SERVER=$(runfile "$LEGION_E2E_TWO_RELEASES_EARLIER_SERVER")
  export LEGION_E2E_TWO_RELEASES_EARLIER_SERVER
fi
live_daemon_proof "two releases ($part)" "two-releases-$part" TestTwoReleasesLive "${TWO_RELEASES_EVIDENCE_DIR:-}"
