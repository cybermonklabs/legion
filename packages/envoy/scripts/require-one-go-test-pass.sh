#!/usr/bin/env bash
# The check of a two-build scenario that runs one named test (dispatch_build_test with `test`,
# packages/envoy/scripts/defs.bzl), which bazel/go/wrapper.sh --check runs once the inner test
# binary passed:
#
#   require-one-go-test-pass.sh <inner log> <the inner's arguments>...
#
# Bazel passes a test whose one test skipped or whose -test.run matched no test, so this fails
# unless the test the arguments name (-test.run ^<Test>$) ended in a pass alone: its own terminal
# events (pass, skip, fail; a subtest's are the subtest's) are a pass and nothing beside it, the
# rule .github/scripts/require-go-test-pass.sh holds a CI leg to. It reads the events
# `go tool test2json -t` makes of the inner's output (verbose, -test.v=test2json, as the target
# runs it) and writes them to go-test-events.jsonl in $TEST_UNDECLARED_OUTPUTS_DIR, beside the log
# wrapper.sh keeps there. It needs go and jq on PATH.
set -euo pipefail

log=${1:?usage: require-one-go-test-pass.sh <inner log> <the inner arguments>...}
shift
run=
while (($# > 0)); do
  case "$1" in
  -test.run)
    run=${2:-}
    shift $(($# >= 2 ? 2 : 1))
    ;;
  -test.run=*)
    run=${1#-test.run=}
    shift
    ;;
  *) shift ;;
  esac
done
one='^\^([A-Za-z0-9_]+)\$$'
if ! [[ "$run" =~ $one ]]; then
  echo "require-one-go-test-pass: the inner ran -test.run '$run', not one test as ^<Test>\$" >&2
  exit 2
fi
test=${BASH_REMATCH[1]}

events=${TEST_UNDECLARED_OUTPUTS_DIR:-$(dirname "$log")}/go-test-events.jsonl
go tool test2json -t <"$log" >"$events"
ends=$(jq -nr --arg test "$test" '[inputs | select(.Test == $test) | .Action | select(. == "pass" or . == "skip" or . == "fail")] | unique | join(" ")' "$events")
if [[ "$ends" != pass ]]; then
  echo "require-one-go-test-pass: $test ended in '${ends:-no event of its own}' in this run's events ($events), not in a pass alone" >&2
  exit 1
fi
echo "require-one-go-test-pass: $test passed in this run: $events"
