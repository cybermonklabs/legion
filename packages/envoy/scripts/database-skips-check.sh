#!/usr/bin/env bash
# Both programs run from the target's runfiles, which this check's own data puts there: test2json,
# //bazel/go:test2json, built from the SDK go.work selects, and database-skips.sh. Neither reads
# the checkout or runs a go command, so a target that starts its own servers runs it in the
# sandbox.
#
# The log holds each test's events only when rules_go's wrapper ran the test with
# -test.v=test2json, which --config=ci asks for (.bazelrc: test:ci --test_env=GO_TEST_WRAP_TESTV=1).
# Without it the count cannot be taken: in CI (CI set) that fails the target; elsewhere the check
# says so and passes.
set -euo pipefail

say() { printf 'database-skips-check: %s\n' "$*" >&2; }

log=${1:?usage: database-skips-check.sh <test log> <test arguments>...}
shift
if [[ ${GO_TEST_WRAP_TESTV:-} != 1 ]]; then
  if [[ -n ${CI:-} ]]; then
    say "GO_TEST_WRAP_TESTV is not 1, so the log holds no test's events and no skip can be counted; CI runs bazel test with --config=ci, which sets it"
    exit 2
  fi
  say "GO_TEST_WRAP_TESTV is not 1 outside CI, so no skip is counted; run with --config=ci to count them"
  exit 0
fi
[[ -f $log ]] || {
  say "no test log at $log"
  exit 2
}
label=${TEST_TARGET:?Bazel sets TEST_TARGET to the label it tests}
label=${label#@@}
label=${label#@}
package=${label#//}
package=${package%%:*}
case $package in
  packages/envoy/?*) package=${package#packages/envoy/} ;;
  *)
    say "$label is not a target under packages/envoy"
    exit 2
    ;;
esac

run='' run_set='' skip='' skip_set=''
while [[ $# -gt 0 ]]; do
  case $1 in
    -test.run | --test.run) [[ $# -lt 2 ]] || { run=$2 run_set=1 && shift; } ;;
    -test.run=* | --test.run=*) run=${1#*=} run_set=1 ;;
    -test.skip | --test.skip) [[ $# -lt 2 ]] || { skip=$2 skip_set=1 && shift; } ;;
    -test.skip=* | --test.skip=*) skip=${1#*=} skip_set=1 ;;
  esac
  shift
done
selection=()
[[ -z $run_set ]] || selection+=("-run=$run")
[[ -z $skip_set ]] || selection+=("-skip=$skip")

import="github.com/sjawhar/envoy/$package"
test2json="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/bazel/go/test2json"
[[ -x $test2json ]] || {
  say "no test2json at $test2json: the check's target holds //bazel/go:test2json in its data"
  exit 2
}
events=$(mktemp)
trap 'rm -f "$events"' EXIT
"$test2json" -p "$import" <"$log" >"$events"
echo "database-skips-check: //packages/envoy/$package:${label##*:}"
"$TEST_SRCDIR/_main/packages/envoy/scripts/database-skips.sh" --report "$events" "${selection[@]}" --package "$import"
