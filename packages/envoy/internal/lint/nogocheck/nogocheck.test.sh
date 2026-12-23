#!/usr/bin/env bash
# The livecommits analyzer reports an unclassified document write in a file
# omitted by build constraints and reports writes marked with either form of
# //nolint. This exercises the rules_go patches that supply and open ignored
# files and disable nolint suppression.
#
# Usage: nogocheck.test.sh <the fixture's nogo findings directory>
set -euo pipefail
dir=${1:?usage: nogocheck.test.sh <nogo findings directory>}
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

[ -d "$dir" ] || { echo "nogocheck: $dir is no directory of nogo findings" >&2; exit 1; }
log=$(cat "$dir/nogo.log" 2>/dev/null || true)
echo "The fixture's nogo log:"
printf '%s\n' "${log:-(none: nogo found nothing)}"
echo

echo "case: a file the build leaves out"
check "the write in commit_darwin.go is reported" "$(reported 'commit_darwin.go:4:[0-9]+')"
echo "case: //nolint"
check "the write behind //nolint:livecommits is reported" "$(reported 'helper.go:6:[0-9]+')"
check "the write behind //nolint is reported" "$(reported 'helper.go:7:[0-9]+')"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
