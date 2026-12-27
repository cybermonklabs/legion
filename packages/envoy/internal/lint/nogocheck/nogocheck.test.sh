#!/usr/bin/env bash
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
reported() { grep -q -E "(^|/)$fixture/$1: $2" <<<"$log" && echo true || echo false; }

[ -d "$dir" ] || { echo "nogocheck: $dir is no directory of nogo findings" >&2; exit 1; }
log=$(cat "$dir/nogo.log" 2>/dev/null || true)
echo "The fixture's nogo log:"
printf '%s\n' "${log:-(none: nogo found nothing)}"
echo

echo "case: a file the build leaves out"
check "the directive in directive_darwin.go is reported" "$(reported 'directive_darwin.go:3:[0-9]+' '//go:debug directive only valid in package main or test')"
echo "case: //nolint"
check "the reply behind //nolint:expectsreply is reported" "$(reported 'helper.go:6:[0-9]+' 'expectsreply: ')"
check "the reply behind //nolint is reported" "$(reported 'helper.go:7:[0-9]+' 'expectsreply: ')"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
