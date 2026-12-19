#!/usr/bin/env bash
# The envoy module's production unit: every test of a test file that only the module's untagged
# build compiles, run untagged. No go_test of the module compiles such a file, since each builds
# with testhooks (bazel/go/defs.bzl, _module_gotags), so its tests run here or nowhere.
#
# The files are the difference of the two builds' test files, as go list reads each constraint
# (`!testhooks`, `!(testhooks)` and any other spelling alike). The run list is every top-level
# test those files declare, read from their source, so a test whose name a tagged twin also
# declares runs too. An argument <package directory>:<test> names a production-path test that
# both builds compile and that must also pass untagged; it joins its package's list. The pass
# check reads the run's events by field (jq): each listed test must report its own top-level pass,
# so a named test no package declares fails it. A tree with no such file and no named test fails
# as a read of nothing, and a go list or go test that fails fails the unit.
#
# Run from the module's root: //packages/envoy:production_unit runs it in packages/envoy's tree,
# and scripts/production-unit.test.sh over fixture modules.
set -euo pipefail
shopt -s inherit_errexit

declare -A required=()
for arg in "$@"; do
  if [[ "$arg" != ./*:Test* ]]; then
    echo "production-unit: $arg is no <package directory>:<test>, such as ./internal/dispatch/pmdoc:TestName" >&2
    exit 2
  fi
  # The directory as go list names it, the key the untagged-only files below take.
  dir=$(go list -f '{{.Dir}}' "${arg%%:*}")
  required["$dir"]+=" ${arg#*:}"
done

# test_files [go list flags...]: "<package directory> <test file>" for each test file of the
# module's packages in that build, one a line, sorted.
test_files() {
  go list "$@" -f '{{$d := .Dir}}{{range .TestGoFiles}}{{$d}} {{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}{{$d}} {{.}}{{"\n"}}{{end}}' ./... | LC_ALL=C sort -u
}
untagged=$(test_files)
tagged=$(test_files -tags testhooks)
mapfile -t only < <(LC_ALL=C comm -23 <(printf '%s\n' "$untagged") <(printf '%s\n' "$tagged") | { grep . || true; })
if [ "${#only[@]}" -eq 0 ] && [ "${#required[@]}" -eq 0 ]; then
  echo "production-unit: UNKNOWN: no test file is in the untagged build alone and no test is named, so it judged nothing" >&2
  exit 1
fi

for entry in "${only[@]}"; do
  dir=${entry% *}
  names=$(sed -nE 's/^func (Test[A-Za-z0-9_]*)\([A-Za-z0-9_]+ \*testing\.T\).*/\1/p' "$dir/${entry##* }")
  required["$dir"]+=" $names"
done

failed=0
judged=0
mapfile -t dirs < <(printf '%s\n' "${!required[@]}" | LC_ALL=C sort)
for dir in "${dirs[@]}"; do
  mapfile -t tests < <(tr ' ' '\n' <<<"${required[$dir]}" | { grep . || true; } | LC_ALL=C sort -u)
  if [ "${#tests[@]}" -eq 0 ]; then
    echo "production-unit: $dir: its untagged-only test files declare no test"
    continue
  fi
  import=$(go list "$dir")
  status=0
  # The inner go test is a plain one: each test binary runs in its package's directory. Under the
  # unit's own Bazel target, TEST_SRCDIR, TEST_WORKSPACE and TEST_TARGET would make testcheckout
  # read every package as the target's directory, packages/envoy, where cmdtest builds nothing.
  events=$(IFS='|' && env -u TEST_SRCDIR -u TEST_WORKSPACE -u TEST_TARGET go test -count=1 -json -run "^(${tests[*]})\$" "$dir") || status=$?
  passed=$(jq -rR --arg p "$import" 'fromjson? | select(.Action == "pass" and .Package == $p and (.Test // "/" | contains("/") | not)) | .Test' <<<"$events" | LC_ALL=C sort -u)
  mapfile -t missing < <(LC_ALL=C comm -23 <(printf '%s\n' "${tests[@]}") <(printf '%s\n' "$passed") | { grep . || true; })
  if [ "$status" -ne 0 ] || [ "${#missing[@]}" -gt 0 ]; then
    jq -rR 'fromjson? | select(.Action == "output") | .Output' <<<"$events" | tail -n 40 >&2 || true
    echo "production-unit: $import: go test exited $status; without their own top-level pass: ${missing[*]:-none}" >&2
    failed=1
    continue
  fi
  judged=$((judged + ${#tests[@]}))
  echo "production-unit: $import: ${#tests[@]} test(s) passed untagged: ${tests[*]}"
done
if [ "$failed" -eq 0 ] && [ "$judged" -eq 0 ]; then
  echo "production-unit: UNKNOWN: the untagged-only test files declare no test, so it judged nothing" >&2
  exit 1
fi
exit "$failed"
