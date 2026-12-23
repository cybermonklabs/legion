#!/usr/bin/env bash
# The envoy module's production unit: every test of a test file that only the module's untagged
# build compiles, run untagged. No go_test of the module compiles such a file, since each builds
# with testhooks (bazel/go/defs.bzl, _module_gotags), so its tests run here or nowhere.
#
# The files are the difference of the two builds' test files, as go list reads each constraint
# (`!testhooks`, `!(testhooks)` and any other spelling alike). The run list is every test go test
# runs from those files, as testfuncs/main.go reads them with go/parser: a test whose name a tagged
# twin also declares, an unnamed or aliased *testing.T parameter and a signature split over lines
# are all on it. A fuzz target or an example that such a file declares fails the read, naming its
# file, line and name: go test -run would run it beside the tests, and the unit runs tests alone.
# A package whose such files declare no test (helpers alone) is printed and skipped. An argument
# <package directory>:<test> names a production-path test that both builds compile and that must
# also pass untagged; it joins its package's list. The pass check reads the run's events by field
# (jq): each listed test must report its own top-level pass, so a named test no package declares
# fails it, and go test must exit 0. A tree with no such file and no named test, or whose run list
# holds no test, fails as a read of nothing; a go list, a testfuncs read or a go test that fails
# fails the unit.
#
# A test file of the module that neither build compiles fails the unit where its //go:build
# expression holds testhooks negated, such as natslive && !testhooks, naming the file and the
# constraint's line, as testfuncs -neither reads it with go/build/constraint: no run compiles it,
# so its tests run nowhere. One under another suite's tag alone (natslive, natslive && testhooks)
# is that suite's and passes. Those files are the test files of the module's tree, read as go reads
# the tree for ./... (no testdata, vendor, . or _ directory, no directory below the root that holds
# a go.mod of its own, no . or _ file), less each that either build's go list names: go list names
# no package whose every file a build leaves out, such as one under a suite's tag alone.
#
# Run from the module's root: //packages/envoy:production_unit runs it in packages/envoy's tree,
# and scripts/production-unit.test.sh over fixture modules.
set -euo pipefail
shopt -s inherit_errexit

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

named=()
for arg in "$@"; do
  if [[ "$arg" != ./*:Test* ]]; then
    echo "production-unit: $arg is no <package directory>:<test>, such as ./internal/dispatch/pmdoc:TestName" >&2
    exit 2
  fi
  named+=("$arg")
done

# test_files [go list flags...]: "<package directory> <test file>" for each test file of the
# module's packages in that build, one a line, sorted.
test_files() {
  go list "$@" -f '{{$d := .Dir}}{{range .TestGoFiles}}{{$d}} {{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}{{$d}} {{.}}{{"\n"}}{{end}}' ./... | LC_ALL=C sort -u
}
untagged=$(test_files)
tagged=$(test_files -tags testhooks)
mapfile -t only < <(LC_ALL=C comm -23 <(printf '%s\n' "$untagged") <(printf '%s\n' "$tagged") | { grep . || true; })

# Each test file of the module's tree, as go reads the tree for ./..., by its path under $PWD, the
# module's root, as go list names each package's .Dir, so that the two compare.
tree=$(find "$PWD" -mindepth 1 -type d \( -name testdata -o -name vendor -o -name '[._]*' \
  -o -exec test -e '{}/go.mod' ';' \) -prune -o -type f -name '*_test.go' ! -name '[._]*' -print)
# The test files neither build compiles: the tree's, less each that either build's go list names.
mapfile -t neither < <(LC_ALL=C comm -23 <(LC_ALL=C sort <<<"$tree") \
  <(printf '%s\n' "$untagged" "$tagged" | sed 's| \([^ ]*\)$|/\1|' | LC_ALL=C sort -u) | { grep . || true; })
if [ "${#neither[@]}" -gt 0 ]; then
  printf '%s\n' "${neither[@]}" | go run "$here/testfuncs/main.go" -neither || {
    echo "production-unit: testfuncs refused or could not read the test files that neither build compiles" >&2
    exit 1
  }
fi
echo "production-unit: none of the ${#neither[@]} test file(s) that neither build compiles negates testhooks"

if [ "${#only[@]}" -eq 0 ] && [ "${#named[@]}" -eq 0 ]; then
  echo "production-unit: UNKNOWN: no test file is in the untagged build alone and no test is named, so it judged nothing" >&2
  exit 1
fi

# The run list by package directory. Each package of an untagged-only file has a key, so one whose
# files declare no test is named below.
declare -A required=()
files=()
for entry in "${only[@]}"; do
  required["${entry% *}"]=""
  files+=("${entry% *}/${entry##* }")
done
if [ "${#files[@]}" -gt 0 ]; then
  declared=$(printf '%s\n' "${files[@]}" | go run "$here/testfuncs/main.go") || {
    echo "production-unit: testfuncs refused or could not read the untagged-only test files" >&2
    exit 1
  }
  while IFS= read -r line; do
    [ -n "$line" ] || continue
    required["${line% *}"]+=" ${line##* }"
  done <<<"$declared"
fi
for arg in "${named[@]}"; do
  # The directory as go list names it, the key the untagged-only files above take.
  dir=$(go list -f '{{.Dir}}' "${arg%%:*}")
  required["$dir"]+=" ${arg#*:}"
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
  # read every package as the target's directory, packages/envoy.
  events=$(IFS='|' && env -u TEST_SRCDIR -u TEST_WORKSPACE -u TEST_TARGET go test -count=1 -json -run "^(${tests[*]})\$" "$dir") || status=$?
  passed=$(jq -rR --arg p "$import" 'fromjson? | select(.Action == "pass" and .Package == $p) | .Test // empty' <<<"$events" | LC_ALL=C sort -u)
  mapfile -t missing < <(LC_ALL=C comm -23 <(printf '%s\n' "${tests[@]}") <(printf '%s\n' "$passed") | { grep . || true; })
  if [ "$status" -ne 0 ] || [ "${#missing[@]}" -gt 0 ]; then
    jq -rR 'fromjson? | select(.Action == "output" or .Action == "build-output") | .Output' <<<"$events" | tail -n 40 >&2 || true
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
