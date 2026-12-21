#!/usr/bin/env bash
# Throwaway (INFRA-7548 tester): as run-controls.sh, for "name|pattern" arguments, printing the
# count and the first lines of the failure lines that match pattern (an ERE).
set -uo pipefail
root=$(git rev-parse --show-toplevel)
C=$root/zz-tester-controls
out=/work/controls
mkdir -p "$out"
re='^(TestTheAncestorFilterAnswersEveryIssueBelowTheAnchorThatTheReaderMayRead|TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead|TestEachReaderResolvesPriorityAndAdvancesByItsCutChain)$'
for arg in "$@"; do
  name=${arg%%|*} pat=${arg#*|}
  git -C "$root" checkout -q -- packages/envoy
  git -C "$root" apply "$C/$name.patch" || { echo "CONTROL $name: the patch did not apply"; continue; }
  echo "CONTROL $name: $(git -C "$root" diff --stat -- packages/envoy | tail -1)"
  (cd "$root/packages/envoy" && GOWORK=off go test -count=1 -v -timeout 30m -run "$re" ./internal/dispatch/api) >"$out/$name.log" 2>&1
  echo "CONTROL $name: go test exit $?; $(grep -cE '^\s*--- FAIL' "$out/$name.log") FAIL lines"
  grep -E '^\s*--- FAIL' "$out/$name.log" | grep -E "$pat" | head -6
  m=$(grep -E '^\s+[a-z_0-9]+_test\.go:[0-9]+: ' "$out/$name.log" | grep -E "$pat")
  echo "CONTROL $name: $(grep -c . <<<"$m") assertion lines match /$pat/"
  head -10 <<<"$m" | cut -c1-320
done
git -C "$root" checkout -q -- packages/envoy
