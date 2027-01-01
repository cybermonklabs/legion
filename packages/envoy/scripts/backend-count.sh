#!/usr/bin/env bash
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
    artifacts+=("$(mktemp --suffix=.jsonl "$RUNNER_TEMP/go-test-events/backend-count-XXXXXX")")
  fi
  pipeline_status=(0 0)
  go test $(scripts/nats-server-stamp.sh) -tags testhooks -json -count=1 -timeout "${GO_TEST_TIMEOUT:-5m}" -run "$run" ${GO_TEST_SKIP:+-skip "$GO_TEST_SKIP"} "${packages[@]}" 2>"$work/stderr" |
    tee "${artifacts[@]}" >"$events" || pipeline_status=("${PIPESTATUS[@]}")
  go_test_exit=${pipeline_status[0]}
  if [ "${pipeline_status[1]}" -ne 0 ]; then
    echo "backend-count.sh: tee could not write the test events" >&2
    echo "go_test_exit=$go_test_exit"
    cat "$work/stderr" >&2
    exit 1
  fi
  if [ ! -s "$events" ]; then
    echo "backend-count.sh: go test wrote no events (exit $go_test_exit), so nothing was counted:" >&2
    cat "$work/stderr" >&2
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
    [ -z "$failed_lines" ] || printf '%s\n' "$failed_lines" >&2
    jq -rsj '[.[] | select(.Action == "fail" and .Test != null) | .Test] as $failed | .[] | select(.Action == "output" and .Test != null) | select(.Test as $t | any($failed[]; . == $t)) | .Output' "$events" >&2
    cat "$work/stderr" >&2
  fi
elif [ -n "$failed_lines" ]; then
  status=1
  printf '%s\n' "$failed_lines" >&2
fi
exit "$status"
