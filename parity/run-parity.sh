#!/usr/bin/env bash
# Run pmdoc's Go readers against the engine's fixtures at a revision, in a git-archive copy of it.
# The tests run are TestParseMatchesMilkdownForFixtures, TestRenderParseRoundTrip and
# TestQuestionBlocksReadTheAskBlocksPmdocReads.
#
# Usage: run-parity.sh <repo> <code-rev> <out.txt> [fixtures.json]
#   <repo>           a clone of cybermonklabs/legion that holds the revision
#   <code-rev>       the revision whose Go readers run
#   <out.txt>        where the inputs, the command and its output are written
#   [fixtures.json]  a testdata/fixtures.json to read in place of <code-rev>'s own
# Needs git, go and sha256sum. Exits with the test's status.
set -uo pipefail

[ $# -ge 3 ] && [ $# -le 4 ] || { sed -n '6,11p' "$0" >&2; exit 2; }
repo=$1 out=$3 fixtures=${4:-}
code=$(git -C "$repo" rev-parse --verify "$2^{commit}") || exit 2
pmdoc=packages/envoy/internal/dispatch/pmdoc
run='^(TestParseMatchesMilkdownForFixtures|TestRenderParseRoundTrip|TestQuestionBlocksReadTheAskBlocksPmdocReads)$'
copy=$(mktemp -d "${TMPDIR:-/tmp}/run-parity.XXXXXX")
trap 'rm -rf -- "$copy"' EXIT

git -C "$repo" archive "$code" go.work go.work.sum packages/envoy packages/daemon/go.mod packages/daemon/go.sum |
  tar -x -C "$copy"
[ -z "$fixtures" ] || cp -- "$fixtures" "$copy/$pmdoc/testdata/fixtures.json"
{
  echo "code $code"
  echo "tree $(git -C "$repo" rev-parse "$code^{tree}")"
  echo "fixtures.json ${fixtures:-$code} $(sha256sum < "$copy/$pmdoc/testdata/fixtures.json" | cut -d' ' -f1)"
  scanner=$copy/$pmdoc/testdata/ask-block-scanner.json
  echo "ask-block-scanner.json $( [ -f "$scanner" ] && sha256sum < "$scanner" | cut -d' ' -f1 || echo absent)"
  echo "command cd packages/envoy && GOWORK=off go test -count=1 -run '$run' ./internal/dispatch/pmdoc/"
  echo "$(go version)"
  echo "--- output"
} > "$out"
(cd "$copy/packages/envoy" && GOWORK=off go test -count=1 -run "$run" ./internal/dispatch/pmdoc/) >> "$out" 2>&1
status=$?
echo "--- exit $status" >> "$out"
exit "$status"
