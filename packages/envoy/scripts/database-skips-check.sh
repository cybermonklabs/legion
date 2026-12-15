#!/usr/bin/env bash
# packages/envoy/scripts/database-skips-check.sh
#
# The check the Dispatch API's race targets run after their tests pass (`check` of
# //packages/envoy/internal/dispatch/api:api_test, :api_group1_test and :api_group2_test;
# bazel/go/defs.bzl runs it): the job envoy-go-race-api-database-skips's count
# (.github/workflows/ci-job-envoy-go-race-api.yaml), which ran database-skips-targets.py over the
# legs' test logs, taken here over this run of the one target. As database-skips-targets.py does
# for each target, it converts the test's log with `go tool test2json -p <package>` and runs
# database-skips.sh --report over those events and ./<package>/, with -run= and -skip= the
# target's own -test.run and -test.skip, so a database skip that EXPECTED_SKIPS does not name, or
# a package that shows no test ran, fails the target.
#
# Usage (the wrapper's call): database-skips-check.sh <test log> <the arguments the test ran with>...
# TEST_TARGET, which Bazel sets, names the target, and so its package under packages/envoy.
# database-skips.sh runs from the test's runfiles, inside the sandbox or outside it alike: no target
# that runs this check declares .bazelrc (//:.bazelrc is visible to //.github/scripts alone), so
# `readlink -f` below names $TEST_SRCDIR/_main, the runfiles' root, and not the checkout. Its
# `go list` of the package reads only go.work and the module files (//:go_work, the data of the go
# tool each such target names, which also puts the declared SDK first on PATH) and the package's
# own directory (its all_files); a missing import does not fail it. database-skips.sh itself is
# this check's own data.
#
# The log holds each test's events only when rules_go's wrapper ran the test with
# -test.v=test2json, which --config=ci asks for (.bazelrc: test:ci --test_env=GO_TEST_WRAP_TESTV=1).
# Without it the count cannot be taken: in CI (CI set) that fails the target; elsewhere the check
# says so and passes, as the job's count ran in CI alone.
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
# and database-skips-targets.py (bazel_patterns.flag_value) read them; a flag with no word after it
# is no value.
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

root=$(dirname "$(readlink -f "$TEST_SRCDIR/_main/.bazelrc")")
module=$(sed -n 's/^module //p' "$root/packages/envoy/go.mod")
events=$(mktemp)
trap 'rm -f "$events"' EXIT
(cd "$root" && go tool test2json -p "$module/$package") <"$log" >"$events"
echo "database-skips-check: //packages/envoy/$package:${label##*:}"
"$root/packages/envoy/scripts/database-skips.sh" --report "$events" "${selection[@]}" "./$package/"
