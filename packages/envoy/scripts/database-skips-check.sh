#!/usr/bin/env bash
# packages/envoy/scripts/database-skips-check.sh
#
# The check a Go target of packages/envoy whose tests open a database runs after its tests pass
# (its `check`; bazel/go/defs.bzl runs it): database-skips.sh's count, taken over this run of the
# one target. The Dispatch API's race targets run it (//packages/envoy/internal/dispatch/api:api_test,
# :api_group1_test, :api_group2_test and :api_dispatch_cli_test), and so does each target of the
# broker's packages (internal/cipher/..., cmd/cipherd and internal/holdrecord, database-skips.sh's
# DEFAULT_PACKAGES) whose tests open the broker's Postgres. It converts the test's log with
# `go tool test2json -p <package>` and runs database-skips.sh --report over those events with
# --package <package> and with -run= and -skip= the target's own -test.run and -test.skip, so a
# database skip that EXPECTED_SKIPS does not name, or a log that shows no test ran, fails the
# target.
#
# Usage (the wrapper's call): database-skips-check.sh <test log> <the arguments the test ran with>...
# TEST_TARGET, which Bazel sets, names the target, and so its package under packages/envoy, whose
# import path is the envoy module's, github.com/sjawhar/envoy, then the package's directory.
# Neither command reads the checkout, so a target that starts its own servers runs it in the
# sandbox: database-skips.sh runs from the target's runfiles (this check's data), and --package
# names the package, so it runs no go list; go tool test2json runs in TEST_TMPDIR, outside any
# module, with the go of the PATH the test runs with (.bazelrc: test --test_env=PATH), as
# backend-count-check.sh runs it.
#
# The log holds each test's events only when rules_go's wrapper ran the test with
# -test.v=test2json, which --config=ci asks for (.bazelrc: test:ci --test_env=GO_TEST_WRAP_TESTV=1).
# Without it the count cannot be taken: in CI (CI set) that fails the target; elsewhere the check
# says so and passes.
#
# Exits with database-skips.sh's status, or 2 when it could not run (no log, no TEST_TARGET, a
# target outside packages/envoy).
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

import="github.com/sjawhar/envoy/$package"
events=$(mktemp)
trap 'rm -f "$events"' EXIT
(cd "$TEST_TMPDIR" && go tool test2json -p "$import") <"$log" >"$events"
echo "database-skips-check: //packages/envoy/$package:${label##*:}"
"$TEST_SRCDIR/_main/packages/envoy/scripts/database-skips.sh" --report "$events" "${selection[@]}" --package "$import"
