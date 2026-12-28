#!/usr/bin/env bash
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

test_files() {
  go list "$@" -f '{{$d := .Dir}}{{range .TestGoFiles}}{{$d}} {{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}{{$d}} {{.}}{{"\n"}}{{end}}' ./... | LC_ALL=C sort -u
}
untagged=$(test_files)
tagged=$(test_files -tags testhooks)
mapfile -t only < <(LC_ALL=C comm -23 <(printf '%s\n' "$untagged") <(printf '%s\n' "$tagged") | { grep . || true; })

tree=$(find "$PWD" -mindepth 1 -type d \( -name testdata -o -name vendor -o -name '[._]*' \
  -o -exec test -e '{}/go.mod' ';' \) -prune -o -type f -name '*_test.go' ! -name '[._]*' -print)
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
