#!/usr/bin/env bash
# packages/envoy/scripts/backend-count.sh
#
# Counts, for each test it names, the runs that passed on each store backend: the test's own
# subtest of each store the registry holds (onEachStore, cmd/cipher/store_rig_test.go), so a
# store or use change cannot pass on one backend alone. The stores are the base names of the
# registry's files, internal/cipher/secretstore/backends/*.go other than backends.go and the
# tests (BACKEND_COUNT_REGISTRY names another directory, for this script's own test); with none
# it prints `UNKNOWN: no registry file` and exits 1. It takes the packages to run first, then
# `--`, then the tests, and runs, from packages/envoy, only the named tests in only those
# packages, under gotestsum through .github/scripts/go-test.sh:
#
#   go-test.sh go test -count=1 -timeout "${GO_TEST_TIMEOUT:-5m}" -run '^(TEST|...)$' [-skip "$GO_TEST_SKIP"] PACKAGE...
#
# which prints the test log to stdout as the tests run, each test's `=== RUN` line and its
# `--- PASS`, `--- FAIL` or `--- SKIP` line, and in a merge group runs a failed test once more
# from its root test (go-test.sh's header says when). Then it reads the jsonfile, taking each
# subtest's result from the last attempt that ran it (.github/scripts/go-test.jq,
# last_attempt_results), and prints one line per named test, `TEST aws=N gcp=M memory=K`, each
# count the passes of `TEST/<store>` in any of the packages, then `go_test_exit=E`, go-test.sh's
# exit status. A test that failed once and passed on its rerun is counted by its rerun. It counts
# only the tests it is given, so another test's store subtests cannot stand in for a named test's,
# and a named test that lives in none of the packages reads 0 on every store. The database broker
# suites' skips are database-skips.sh's count, not this one's.
#
# On CI, the jsonfile is $RUNNER_TEMP/go-test-events/backend-count-*.jsonl, kept for the job's
# artifact with go-test.sh's rerun report beside it. Locally it is a temporary file, removed on
# exit.
#
# It exits 1 when no package or no test is named, when a package is not a ./ path, when a name is
# not a Go test name, when the registry holds no store, when a named test has no passing run on
# some store, when a test failed in its last attempt, or when go-test.sh failed; 0 otherwise.
# GO_TEST_SKIP is go test's -skip pattern, which a negative control sets to take one store's
# subtests away ('^(TestA|TestB)$/^memory$'). GO_TEST_TIMEOUT is go test's -timeout, 5m unless
# set: the named tests take seconds, and CI's job budget counts this step at that bound.
set -euo pipefail

usage="usage: backend-count.sh PACKAGE... -- TEST..."
packages=()
while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do
  if ! [[ "$1" =~ ^\./[A-Za-z0-9_./-]*$ ]]; then
    echo "backend-count.sh: $1 is not a package path under packages/envoy (./cmd/..., ./internal/...); $usage" >&2
    exit 1
  fi
  packages+=("$1")
  shift
done
if [ "${#packages[@]}" -eq 0 ] || [ "$#" -eq 0 ]; then
  echo "backend-count.sh: name the packages to run, then --; $usage" >&2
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
# go-test.sh and the go-test.jq it and this script read the jsonfile with.
scripts="$(cd ../../.github/scripts && pwd)"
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
if [ -n "${RUNNER_TEMP:-}" ]; then
  mkdir -p "$RUNNER_TEMP/go-test-events"
  # go_cpu_record.py's RANDOM_INVOCATIONS reads this filename's shape.
  events="$(mktemp --suffix=.jsonl "$RUNNER_TEMP/go-test-events/backend-count-XXXXXX")"
else
  events="$work/events.jsonl"
fi

go_test_exit=0
GO_TEST_JSONFILE="$events" "$scripts/go-test.sh" go test -count=1 -timeout "${GO_TEST_TIMEOUT:-5m}" -run "$run" \
  ${GO_TEST_SKIP:+-skip "$GO_TEST_SKIP"} "${packages[@]}" 2>"$work/stderr" || go_test_exit=$?
if [ ! -s "$events" ]; then
  echo "backend-count.sh: go-test.sh wrote no events (exit $go_test_exit), so nothing was counted:" >&2
  cat "$work/stderr" >&2
  exit 1
fi
# Each test's and subtest's result in the last attempt that ran it.
jq -n -c -L "$scripts" 'include "go-test"; last_attempt_results(inputs) | select(.Test != null)' "$events" >"$work/last"

status=0
for test in "$@"; do
  counts=()
  for backend in "${stores[@]}"; do
    n="$(jq -r --arg name "$test/$backend" 'select(.Action == "pass" and .Test == $name) | .Test' "$work/last" | wc -l)"
    counts+=("$backend=$n")
    [ "$n" -gt 0 ] || status=1
  done
  echo "$test ${counts[*]}"
done

echo "go_test_exit=$go_test_exit"
failed="$(jq -r 'select(.Action == "fail") | "FAIL \(.Package) \(.Test)"' "$work/last")"
if [ -n "$failed" ] || [ "$go_test_exit" -ne 0 ]; then
  status=1
  [ -z "$failed" ] || echo "$failed" >&2
  jq -rsj --slurpfile last "$work/last" '[$last[] | select(.Action == "fail") | .Test] as $failed | .[] | select(.Action == "output" and .Test != null) | select(.Test as $t | any($failed[]; . == $t)) | .Output' "$events" >&2
  cat "$work/stderr" >&2
fi
exit "$status"
