#!/usr/bin/env bash
set -euo pipefail
usage="usage: nogocheck.test.sh <nogo findings directory> <nogo findings directory of the //line fixture>"
dir=${1:?$usage}
lines=${2:?$usage}
fixture=packages/envoy/internal/lint/nogocheck/testdata/internal/dispatch/nogotest

PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
reported() { grep -q -E "(^|/)$fixture/$1: livecommits: " <<<"$log" && echo true || echo false; }

for findings in "$dir" "$lines"; do
  [ -d "$findings" ] || { echo "nogocheck: $findings is no directory of nogo findings" >&2; exit 1; }
  echo "The nogo log of $findings:"
  cat "$findings/nogo.log" 2>/dev/null || echo "(none: nogo found nothing)"
done
log=$(cat "$dir/nogo.log" 2>/dev/null || true)
line_log=$(cat "$lines/nogo.log" 2>/dev/null || true)
echo

echo "case: a file the build leaves out"
check "the write in commit_darwin.go is reported" "$(reported 'commit_darwin.go:4:[0-9]+')"
echo "case: //nolint"
check "the write behind //nolint:livecommits is reported" "$(reported 'helper.go:6:[0-9]+')"
check "the write behind //nolint is reported" "$(reported 'helper.go:7:[0-9]+')"
echo "case: a //line directive that names a file the rule's config leaves out"
listener=packages/envoy/internal/lint/nogocheck/testdata/cmd/listener
unlisted() { grep -q -E "(^|/)$listener/$1:[0-9]+: registrationcauses: $2 " <<<"$line_log" && echo true || echo false; }
check "a cause in a file with no directive is reported" "$(unlisted 'plain.go:3' refusedPlain)"
check "the cause under the directive is reported at its own file and line" "$(unlisted 'hidden.go:8' refusedHidden)"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
