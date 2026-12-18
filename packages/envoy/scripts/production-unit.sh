#!/usr/bin/env bash
# The envoy module's production unit: the top-level tests that only the module's untagged build
# compiles, run untagged. A test of a !testhooks test file is one: no go_test of the module
# compiles that file, since each builds with testhooks (bazel/go/defs.bzl, _module_gotags), so it
# runs here or nowhere. Each package's list is the difference of its two builds' tests
# (go test -list without the tag and with it), so a test added to such a file joins the run with no
# list to edit. An argument <package directory>:<test> names a production-path test that both
# builds compile and that must also pass untagged; it joins its package's list.
#
# The run list and the pass check are the same list: each test on it must report its own
# top-level pass in the run's events, and the check is held to fail first on a test no package
# declares. A package with a !testhooks test file whose untagged build adds no test, and a tree
# with no such file and no named test, fail as reads of nothing.
#
# Run from packages/envoy: //packages/envoy:production_unit runs it in the module's tree.
set -euo pipefail
shopt -s inherit_errexit

declare -A named=()
for arg in "$@"; do
  if [[ "$arg" != ./*:Test* ]]; then
    echo "production-unit: $arg is no <package directory>:<test>, such as ./internal/dispatch/pmdoc:TestName" >&2
    exit 2
  fi
  named["${arg%%:*}"]+=" ${arg#*:}"
done

mapfile -t files < <(find . -path ./infra -prune -o -name '*_test.go' -print0 |
  xargs -0r grep -lE '^//go:build .*!testhooks([^A-Za-z0-9_.]|$)' || true)
declare -A dirs=()
for file in "${files[@]}"; do
  dirs["$(dirname "$file")"]=1
done
for dir in "${!named[@]}"; do
  dirs["$dir"]=1
done
if [ "${#dirs[@]}" -eq 0 ]; then
  echo "production-unit: UNKNOWN: it read no !testhooks test file and was given no named test, so it judged nothing" >&2
  exit 1
fi

# passed <events> <import path> <test>: whether the events hold the test's own top-level pass.
passed() {
  grep -qF "\"Action\":\"pass\",\"Package\":\"$2\",\"Test\":\"$3\",\"Elapsed\"" <<<"$1"
}

failed=0
mapfile -t ordered < <(printf '%s\n' "${!dirs[@]}" | sort)
for dir in "${ordered[@]}"; do
  untagged=$(go test -list '^Test' "$dir" | grep '^Test' || true)
  tagged=$(go test -tags testhooks -list '^Test' "$dir" | grep '^Test' || true)
  mapfile -t required < <({
    comm -23 <(printf '%s\n' "$untagged" | sort -u) <(printf '%s\n' "$tagged" | sort -u)
    # shellcheck disable=SC2086 # the named tests of dir, separated by spaces
    printf '%s\n' ${named[$dir]:-}
  } | grep . | sort -u || true)
  if [ "${#required[@]}" -eq 0 ]; then
    echo "production-unit: $dir: its untagged build compiles no test its tagged build lacks, and no test of it is named" >&2
    failed=1
    continue
  fi
  import=$(go list "$dir")
  status=0
  events=$(IFS='|' && go test -count=1 -json -run "^(${required[*]})\$" "$dir") || status=$?
  if passed "$events" "$import" TestNoSuchProductionUnitTest; then
    echo "production-unit: $import: the pass check found a pass of a test that does not exist" >&2
    failed=1
  fi
  missing=()
  for name in "${required[@]}"; do
    passed "$events" "$import" "$name" || missing+=("$name")
  done
  if [ "$status" -ne 0 ] || [ "${#missing[@]}" -gt 0 ]; then
    grep -F '"Action":"output"' <<<"$events" | tail -n 40 >&2 || true
    echo "production-unit: $import: go test exited $status; without their own top-level pass: ${missing[*]:-none}" >&2
    failed=1
    continue
  fi
  echo "production-unit: $import: ${#required[@]} test(s) passed untagged: ${required[*]}"
done
exit "$failed"
