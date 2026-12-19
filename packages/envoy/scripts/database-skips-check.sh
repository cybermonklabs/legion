#!/usr/bin/env bash
# packages/envoy/scripts/database-skips-check.sh
#
# The check a Go target of packages/envoy runs after its tests pass (its `check`; bazel/go/defs.bzl
# runs it): database-skips.sh's count, taken over this run of the one target. Which targets run it,
# .github/ci-notes/envoy-go-tests.md#what-the-database-skip-counter-tests says. It converts the
# test's log with the Go SDK's test2json, `test2json -p <package>`, and runs database-skips.sh
# --report over those events with --package <package> and with -run= and -skip= the target's own
# -test.run and -test.skip, so a database skip that EXPECTED_SKIPS does not name, or a log that
# shows no test ran, fails the target. In a shard of a go_test with shards, it passes the reader
# the shard's lists (--shard), which wrapper.sh --shard wrote and exported.
#
# Usage (the wrapper's call): database-skips-check.sh <test log> <the arguments the test ran with>...
# TEST_TARGET, which Bazel sets, names the target, and so its package under packages/envoy, whose
# import path is the envoy module's, github.com/sjawhar/envoy, then the package's directory.
# Both programs run from the target's runfiles, which this check's own data puts there: test2json,
# //bazel/go:test2json, built from the SDK go.work selects, and database-skips.sh. Neither reads
# the checkout or runs a go command, so a target that starts its own servers runs it in the
# sandbox.
#
# The log holds each test's events only when rules_go's wrapper ran the test with
# -test.v=test2json, which --config=ci asks for (bazel/rc/ci.bazelrc: test:ci --test_env=GO_TEST_WRAP_TESTV=1).
# Without it the count cannot be taken: in CI (CI set) that fails the target; elsewhere the check
# says so and passes.
#
# Exits with database-skips.sh's status, or 2 when it could not run (no log, no TEST_TARGET, a
# target outside packages/envoy, no test2json in the runfiles).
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

# The last value of each selection flag, given as two words or as flag=value, as Go's flag package
# reads them; a flag with no word after it is no value.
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
# A shard of a go_test with shards (bazel/go/wrapper.sh --shard, which exports the two lists): the
# reader holds only the EXPECTED_SKIPS lines of this shard's tests and of tests the binary does not
# declare.
if [[ -n ${GO_TEST_SHARD_TESTS:-} ]]; then
  selection+=(--shard "$GO_TEST_SHARD_TESTS" "${GO_TEST_DECLARED_TESTS:?wrapper.sh --shard exports GO_TEST_DECLARED_TESTS beside GO_TEST_SHARD_TESTS}")
fi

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
