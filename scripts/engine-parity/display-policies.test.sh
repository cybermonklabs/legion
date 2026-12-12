#!/usr/bin/env bash
# display-policies.test.sh - the run's display read policies (DISPLAY_POLICIES in engine.ts)
# against the server's own at a head (pmdoc's displayPolicy, through api/display_policy_test.go):
# each mode's options are equal, and a run that reads Version with another option fails.
#
#   bash display-policies.test.sh --head <dir>
set -euo pipefail
head=""
while [ $# -gt 0 ]; do
  case $1 in
    --head) head=$2; shift 2 ;;
    *) echo "display-policies.test.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
[ -n "$head" ] || { echo "display-policies.test.sh: --head <dir> is required" >&2; exit 2; }
tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(git -C "$tool" rev-parse --show-toplevel)
out=$(mktemp -d "${TMPDIR:-/tmp}/display-policies.XXXXXX")
shards=1 engine=auto worktrees=()
source "$tool/lib.sh"
trap 'rm -rf "$out"' EXIT
build_dump head "$head" cgo
bun -e "import { DISPLAY_POLICIES } from '$tool/engine.ts'; console.log(JSON.stringify(DISPLAY_POLICIES))" \
  > "$out/policies.json"
jq '.display_version.typedBlocks = "strict"' "$out/policies.json" > "$out/changed.json"
pin() { # <policies.json> - whether the head's server reads each display mode with those options
  ENGINE_PARITY_DISPLAY_POLICIES=$1 "$out/head.test" -test.run '^TestEngineParityDisplayPolicies$' \
    -test.count=1 -test.v > "$out/pin.log" 2>&1 && grep -q -- '--- PASS: TestEngineParityDisplayPolicies' "$out/pin.log"
}
status=0
if pin "$out/policies.json"; then
  echo "ok each display mode reads with the server's options"
else
  echo "FAIL the run's display policies differ from the server's" >&2
  cat "$out/pin.log" >&2
  status=1
fi
if pin "$out/changed.json"; then
  echo "FAIL a run reading Version with the strict typed blocks passed" >&2
  status=1
else
  echo "ok a run reading Version with the strict typed blocks fails"
fi
exit "$status"
