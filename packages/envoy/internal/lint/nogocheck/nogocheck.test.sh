#!/usr/bin/env bash
# Harness for two semantics of go vet that the code rules keep where //bazel/go:nogo runs them as
# nogo, read off the nogo findings of the fixture package testdata/internal/dispatch/nogotest
# (:fixture_findings, bazel/go/vet.bzl's nogo_findings), a test helper package testsleep reads:
#   - a file the build constraints leave out is given to the analyzers (pass.IgnoredFiles), as go
#     vet gives it: sleep_darwin.go, which no linux build compiles, is reported. Without
#     patches/rules_go-nogo-vet-files.patch nogo gives no such file, and without
#     patches/rules_go-nogo-read-file.patch testsleep cannot read it.
#   - a //nolint comment silences no finding, as go vet honors none: each of helper.go's two
#     sleeps, behind //nolint:testsleep and //nolint, is reported. Without
#     patches/rules_go-nogo-no-nolint.patch nogo drops both.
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
reported() { grep -q -E "(^|/)$fixture/$1: testsleep: " <<<"$log" && echo true || echo false; }

[ -d "$dir" ] || { echo "nogocheck: $dir is no directory of nogo findings" >&2; exit 1; }
log=$(cat "$dir/nogo.log" 2>/dev/null || true)
echo "The fixture's nogo log:"
printf '%s\n' "${log:-(none: nogo found nothing)}"
echo

echo "case: a file the build leaves out"
check "sleep_darwin.go's sleep is reported" "$(reported 'sleep_darwin.go:8:[0-9]+')"
echo "case: //nolint"
check "the sleep behind //nolint:testsleep is reported" "$(reported 'helper.go:9:[0-9]+')"
check "the sleep behind //nolint is reported" "$(reported 'helper.go:10:[0-9]+')"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
