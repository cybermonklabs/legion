#!/usr/bin/env bash
# packages/envoy/scripts/backend-count.sh
#
# Counts, for each test it names, the runs that passed on each store backend: the test's own
# subtest of each store the registry holds (onEachStore, cmd/cipher/store_rig_test.go), so a
# store or use change cannot pass on one backend alone. The stores are the base names of the
# registry's files, internal/cipher/secretstore/backends/*.go other than backends.go and the
# tests (BACKEND_COUNT_REGISTRY names another directory, for this script's own test); with none
# it prints `UNKNOWN: no registry file` and exits 1. It takes either the packages to run first,
# then `--`, then the tests:
#
#   backend-count.sh PACKAGE... -- TEST...
#
# which runs, from packages/envoy, only the named tests in only those packages:
#
#   go test -json -count=1 -timeout "${GO_TEST_TIMEOUT:-5m}" -run '^(TEST|...)$' [-skip "$GO_TEST_SKIP"] PACKAGE...
#
# or `--report FILE -- TEST...`, which reads a go test -json event stream from FILE (for example
# Bazel's test.log converted by `go tool test2json -p ...`) instead of running go test.
#
# It prints one line per named test, `TEST aws=N gcp=M memory=K`, each count the `pass` events
# of `TEST/<store>` in any of the packages, then `go_test_exit=E` (for a run of its own). It
# counts only the tests it is given, so another test's store subtests cannot stand in for a named
# test's, and a named test that lives in none of the packages reads 0 on every store. The database
# broker suites' skips are database-skips.sh's count, not this one's.
#
# On CI, tee keeps the same report in $RUNNER_TEMP/go-test-events/backend-count-*.jsonl for
# the job's artifact. Locally only the temporary report is written, and it is removed on exit.
#
# It exits 1 when no package or no test is named (without --report), when --report is given with
# a package or names a missing or empty file, when a package is not a ./ path, when a name is
# not a Go test name, when the registry holds no store, when a named test has no passing run on
# some store, when a report holds a failed test, or when go test failed or tee could not write
# the test events; 0 otherwise.
# GO_TEST_SKIP is go test's -skip pattern, which a negative control sets to take one store's
# subtests away ('^(TestA|TestB)$/^memory$'). GO_TEST_TIMEOUT is go test's -timeout, 5m unless
# set: the named tests take seconds, and CI's job budget counts this step at that bound.
set -euo pipefail

usage="usage: backend-count.sh PACKAGE... -- TEST... (or --report FILE -- TEST...)"
caller="$PWD"
report=""
packages=()
while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do
  if [ "$1" = "--report" ]; then
    if [ "$#" -lt 2 ] || [ -z "$2" ]; then
      echo "backend-count.sh: --report needs the go test -json report to read; $usage" >&2
      exit 1
    fi
    case "$2" in
      /*) report="$2" ;;
      *) report="$caller/$2" ;;
    esac
    shift 2
    continue
  fi
  if ! [[ "$1" =~ ^\./[A-Za-z0-9_./-]*$ ]]; then
    echo "backend-count.sh: $1 is not a package path under packages/envoy (./cmd/..., ./internal/...); $usage" >&2
    exit 1
  fi
  packages+=("$1")
  shift
done
if [ -n "$report" ] && [ "${#packages[@]}" -gt 0 ]; then
  echo "backend-count.sh: --report reads a run made elsewhere, so PACKAGE arguments are refused beside it; $usage" >&2
  exit 1
fi
if { [ -z "$report" ] && [ "${#packages[@]}" -eq 0 ]; } || [ "$#" -eq 0 ]; then
  echo "backend-count.sh: name the packages to run (or --report FILE), then --; $usage" >&2
  exit 1
fi
shift
if [ "$#" -eq 0 ]; then
  echo "backend-count.sh: name at least one test whose store subtests to count; $usage" >&2
  exit 1
fi
for test in "$@"; do
  if ! [[ "$test" =~ ^Test[A-Za-z0-9_]*$ ]]; then
    echo "backend-count.sh: $test is not a Go test name" >&2
    exit 1
  fi
done
run="^($(IFS='|'; echo "$*"))\$"

cd "$(dirname "$0")/.."
# shellcheck source=.github/scripts/ci-log-guard.sh
. ../../.github/scripts/ci-log-guard.sh
registry="${BACKEND_COUNT_REGISTRY:-internal/cipher/secretstore/backends}"
stores=()
for file in "$registry"/*.go; do
  [ -e "$file" ] || continue
  store="$(basename "$file" .go)"
  case "$store" in backends | *_test) continue ;; esac
  stores+=("$store")
done
if [ "${#stores[@]}" -eq 0 ]; then
  echo "UNKNOWN: no registry file in $registry, so there is no store to count"
  exit 1
fi
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
events="$work/events.json"
go_test_exit=""

if [ -n "$report" ]; then
  if [ ! -e "$report" ]; then
    echo "backend-count.sh: the report $report does not exist, so nothing was counted" >&2
    exit 1
  fi
  if [ ! -s "$report" ]; then
    echo "backend-count.sh: the report $report is empty, so nothing was counted" >&2
    exit 1
  fi
  events="$report"
else
  artifacts=()
  if [ -n "${RUNNER_TEMP:-}" ]; then
    mkdir -p "$RUNNER_TEMP/go-test-events"
    # go_cpu_record.py's RANDOM_INVOCATIONS reads this filename's shape.
    artifacts+=("$(mktemp --suffix=.jsonl "$RUNNER_TEMP/go-test-events/backend-count-XXXXXX")")
  fi
  pipeline_status=(0 0)
  ci_log_guard_stderr go test -json -count=1 -timeout "${GO_TEST_TIMEOUT:-5m}" -run "$run" ${GO_TEST_SKIP:+-skip "$GO_TEST_SKIP"} "${packages[@]}" 2>"$work/stderr" | \
    tee "${artifacts[@]}" >"$events" || pipeline_status=("${PIPESTATUS[@]}")
  go_test_exit=${pipeline_status[0]}
  if [ "${pipeline_status[1]}" -ne 0 ]; then
    echo "backend-count.sh: tee could not write the test events" >&2
    echo "go_test_exit=$go_test_exit"
    ci_log_guard cat "$work/stderr"
    exit 1
  fi
  if [ ! -s "$events" ]; then
    echo "backend-count.sh: go test wrote no events (exit $go_test_exit), so nothing was counted:" >&2
    ci_log_guard cat "$work/stderr"
    exit 1
  fi
fi
status=0
for test in "$@"; do
  counts=()
  for backend in "${stores[@]}"; do
    n="$(jq -r --arg name "$test/$backend" 'select(.Action == "pass" and .Test == $name) | .Test' "$events" | wc -l)"
    counts+=("$backend=$n")
    [ "$n" -gt 0 ] || status=1
  done
  echo "$test ${counts[*]}"
done

failed_lines="$(jq -r 'select(.Action == "fail" and .Test != null) | "FAIL \(.Package) \(.Test)"' "$events")"
if [ -n "$go_test_exit" ]; then
  echo "go_test_exit=$go_test_exit"
  if [ "$go_test_exit" -ne 0 ]; then
    status=1
    [ -z "$failed_lines" ] || ci_log_guard printf '%s\n' "$failed_lines"
    ci_log_guard jq -rsj '[.[] | select(.Action == "fail" and .Test != null) | .Test] as $failed | .[] | select(.Action == "output" and .Test != null) | select(.Test as $t | any($failed[]; . == $t)) | .Output' "$events"
    ci_log_guard cat "$work/stderr"
  fi
elif [ -n "$failed_lines" ]; then
  status=1
  ci_log_guard printf '%s\n' "$failed_lines"
fi
exit "$status"
