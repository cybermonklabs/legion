#!/usr/bin/env bash
set -euo pipefail
usage='usage: nogocheck.test.sh <nogo findings directory> <the same under a build tag>'
dir=${1:?$usage} tagged=${2:?$usage}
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
reported() { grep -q -E "(^|/)$fixture/$1: ${2:-livecommits: }" <<<"$log" && echo true || echo false; }
read_log() {
  [ -d "$1" ] || { echo "nogocheck: $1 is no directory of nogo findings" >&2; exit 1; }
  log=$(cat "$1/nogo.log" 2>/dev/null || true)
  echo "The fixture's nogo log$2:"
  printf '%s\n' "${log:-(none: nogo found nothing)}"
  echo
}

read_log "$dir" ""

echo "case: a file the build leaves out"
check "the write in commit_darwin.go is reported" "$(reported 'commit_darwin.go:4:[0-9]+')"
echo "case: //nolint"
check "the write behind //nolint:livecommits is reported" "$(reported 'helper.go:6:[0-9]+')"
check "the write behind //nolint is reported" "$(reported 'helper.go:7:[0-9]+')"
echo "case: a file behind a build tag"
self='self-assignment of n'
check "without its tag, the finding in tagged.go is not reported" "$([ "$(reported 'tagged.go:6:[0-9]+' "$self")" = false ] && echo true || echo false)"
echo
read_log "$tagged" " under its build tag"
check "under its tag, the finding in tagged.go is reported" "$(reported 'tagged.go:6:[0-9]+' "$self")"
check "under its tag, the write behind //nolint is reported" "$(reported 'helper.go:7:[0-9]+')"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
