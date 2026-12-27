#!/usr/bin/env bash
set -euo pipefail
usage='usage: nogocheck.test.sh <source findings> <patched module-rule copy findings> <patched cgo copy findings>'
source_findings=${1:?$usage} module_copy_findings=${2:?$usage} cgo_copy_findings=${3:?$usage}
here=packages/envoy/internal/lint/nogocheck
fixture=$here/testdata/internal/dispatch/nogotest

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
findings() {
  log=$(cat "$1/nogo.log" 2>/dev/null || true)
  echo "The nogo log of $2:"
  printf '%s\n' "${log:-(none: nogo found nothing)}"
  echo
}
reported() { grep -q -E "(^|/)$1" <<<"$log" && echo true || echo false; }

findings "$source_findings" "the fixture"
echo "case: a file the build leaves out"
check "the write in commit_darwin.go is reported" "$(reported "$fixture/commit_darwin.go:4:[0-9]+: livecommits: ")"
echo "case: //nolint"
check "the write behind //nolint:livecommits is reported" "$(reported "$fixture/helper.go:6:[0-9]+: livecommits: ")"
check "the write behind //nolint is reported" "$(reported "$fixture/helper.go:7:[0-9]+: livecommits: ")"

echo
findings "$module_copy_findings" "the copy a control patched"
echo "case: a code rule in the copy a control patched"
check "the write the patch adds is reported in the copy" "$(reported "module_rule_control_sources\.patched/$fixture/helper.go:11:[0-9]+: livecommits: ")"

echo
findings "$cgo_copy_findings" "the cgo copy a control patched"
echo "case: a cgo package a control patched"
check "the pointer the patch passes to C is reported at its raw Go line" "$(reported "cgo_control_sources\.patched/$here/testdata/cgo/copied.go:15:[0-9]+: .*\(cgocall\)$")"
check "the directive the patch adds to the C file is reported" "$(reported "cgo_control_sources\.patched/$here/testdata/cgo/copied.c:1:1: .*\(directive\)$")"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
