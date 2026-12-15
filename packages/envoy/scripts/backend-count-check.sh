#!/usr/bin/env bash
# packages/envoy/scripts/backend-count-check.sh
#
# The check the two store-form targets run after their tests pass (`check` of
# //packages/envoy/cmd/cipher:cipher_backend_count_test and
# //packages/envoy/internal/cipher/api:api_backend_count_test; bazel/go/defs.bzl runs it): envoy-go
# skips's step "Count the store-form rows on each backend" (.github/workflows/ci-job-envoy-go.yaml),
# taken here over this run of the one target. As the step does for each target that ran, it
# converts the test's log with `go tool test2json -p <package>` and runs backend-count.sh --report
# over those events with the target's store-form tests, so each of them must pass on every store
# the registry holds (internal/cipher/secretstore/backends). The tests are the names of the
# target's own -test.run, `^(Name|Name|...)$`, which are the ones the step named for that target.
#
# Usage (the wrapper's call): backend-count-check.sh <test log> <the arguments the test ran with>...
# TEST_TARGET, which Bazel sets, names the target, and so its package under packages/envoy.
# backend-count.sh runs from this target's runfiles, which hold it and the registry's files.
#
# The log holds each test's events only when rules_go's wrapper ran the test with
# -test.v=test2json, which --config=ci asks for (bazel/rc/ci.bazelrc: test:ci --test_env=GO_TEST_WRAP_TESTV=1).
# Without it the count cannot be taken: in CI (CI set) that fails the target; elsewhere the check
# says so and passes, as the step's count ran in CI alone.
#
# Exits with backend-count.sh's status, or 2 when it could not run (no log, no TEST_TARGET, a
# target outside packages/envoy, no -test.run list of test names).
set -euo pipefail

say() { printf 'backend-count-check: %s\n' "$*" >&2; }

log=${1:?usage: backend-count-check.sh <test log> <test arguments>...}
shift
if [[ ${GO_TEST_WRAP_TESTV:-} != 1 ]]; then
  if [[ -n ${CI:-} ]]; then
    say "GO_TEST_WRAP_TESTV is not 1, so the log holds no test's events and no store-form row can be counted; CI runs bazel test with --config=ci, which sets it"
    exit 2
  fi
  say "GO_TEST_WRAP_TESTV is not 1 outside CI, so no store-form row is counted; run with --config=ci to count them"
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

# The last -test.run, given as two words or as -test.run=value, as Go's flag package reads it.
run=''
while [[ $# -gt 0 ]]; do
  case $1 in
    -test.run | --test.run) [[ $# -lt 2 ]] || { run=$2 && shift; } ;;
    -test.run=* | --test.run=*) run=${1#*=} ;;
  esac
  shift
done
if ! [[ $run =~ ^\^\(([A-Za-z0-9_|]+)\)\$$ ]]; then
  say "$label runs with -test.run '${run}', not a list of its store-form tests, ^(Name|Name|...)\$"
  exit 2
fi
IFS='|' read -r -a tests <<<"${BASH_REMATCH[1]}"

envoy="$TEST_SRCDIR/_main/packages/envoy"
events=$(mktemp)
trap 'rm -f "$events"' EXIT
# The import path the step converted each log with: the envoy module's, then the package.
(cd "$TEST_TMPDIR" && go tool test2json -p "github.com/sjawhar/envoy/$package") <"$log" >"$events"
echo "backend-count-check: //packages/envoy/$package:${label##*:}"
"$envoy/scripts/backend-count.sh" --report "$events" -- "${tests[@]}"
