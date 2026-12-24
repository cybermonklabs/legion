#!/usr/bin/env bash
set -euo pipefail

pin=278819222ed235d50d43111bb5c9085935f38617
unknown() { printf 'UNKNOWN: %s\n' "$*"; exit 3; }
usage() { printf 'Usage: engine-cases.sh feed-burst --legacy-main CHECKOUT [--control omit-legacy-update]\n'; }

if [[ ${1:-} == --help ]]; then usage; exit 0; fi
if [[ $# == 0 || ( $# != 1 && ( $# != 3 || $2 != --control || $3 != omit-legacy-update ) ) ]]; then
  usage >&2
  exit 2
fi
source_root=$(cd "$1" && pwd -P) || unknown 'the pinned main checkout is not readable'
root=$(git -C "$source_root" rev-parse --show-toplevel) || unknown 'not a Git checkout'
head=$(git -C "$source_root" rev-parse HEAD) || unknown 'cannot read checkout revision'
[[ $root == "$source_root" && $head == "$pin" ]] || unknown "expected the root of a checkout at $pin; found $root at $head"
dirty=$(git -C "$source_root" status --porcelain --untracked-files=all -- go.work go.work.sum packages/daemon packages/envoy packages/contracts) ||
  unknown 'cannot check pinned source files'
[[ -z $dirty ]] || unknown 'the pinned checkout has local source changes'
[[ -n ${LEGION_TEST_PG_DSN:-} ]] || unknown 'set LEGION_TEST_PG_DSN to a private scratch PostgreSQL server with the Dispatch extensions'

here=$(cd "$(dirname "$0")/.." && pwd -P)
base=${ENGINE_CASE_EVIDENCE_DIR:-${TMPDIR:-/tmp}}
mkdir -p "$base" || unknown "cannot create evidence directory $base"
base=$(cd "$base" && pwd -P) || unknown "cannot resolve evidence directory $base"
run=$(mktemp -d "$base/feed-burst-legacy.XXXXXXXX") || unknown 'cannot allocate evidence directory'
log=$run/replay.log
printf 'Legacy main: %s (%s)\nLegacy replay log: %s\n' "$pin" "$source_root" "$log"
if ! jq -n --arg from "$source_root/packages/daemon/internal/daemon/feed_burst_legacy_test.go" \
  --arg to "$here/testdata/feed-burst-legacy.go.txt" '{Replace: {($from): $to}}' >"$run/overlay.json"; then
  unknown 'could not write the Go test overlay'
fi

status=0
env -u LEGION_TEST_BUILD_BAZEL -u LEGION_E2E_PREBUILT_ENVOY \
  GOFLAGS= GOWORK="$source_root/go.work" LEGION_E2E_REPO_ROOT="$source_root" LEGION_E2E_LEGACY_BURST_CONTROL="${3:-}" \
  go -C "$source_root/packages/daemon" test -p 2 -parallel 2 -count=1 -timeout 16m -v -overlay "$run/overlay.json" \
  -run '^TestLegacyFeedBurst$' ./internal/daemon >"$log" 2>&1 || status=$?
[[ $status == 0 ]] || unknown "legacy replay did not prove a verdict (exit $status); see $log"
mapfile -t results < <(grep '^feed-burst legacy result: ' "$log")
[[ ${#results[@]} == 1 ]] || unknown "expected one measured legacy result; see $log"
result=${results[0]#feed-burst legacy result: }
case "$result" in
  'PASS: '*) printf '%s\n' "$result"; exit 0 ;;
  'FAIL: '*) printf '%s\n' "$result"; exit 1 ;;
  'UNKNOWN: '*) printf '%s\n' "$result"; exit 3 ;;
  *) unknown "unrecognized legacy result; see $log" ;;
esac
