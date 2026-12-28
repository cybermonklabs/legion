#!/usr/bin/env bash
set -euo pipefail

refuse() {
  printf 'required-cases-check: %s: %s\n' "${TEST_TARGET:-this test}" "$1" >&2
  exit 1
}

given=("$@")
shift
run='' runs=0
while (($# > 0)); do
  case $1 in
    -test.run | --test.run)
      runs=$((runs + 1)) run=${2:-}
      (($# < 2)) || shift
      ;;
    -test.run=* | --test.run=*) runs=$((runs + 1)) run=${1#*=} ;;
  esac
  shift
done
((runs == 1)) || refuse "want one -test.run, got $runs"
[[ $run =~ ^\^\(([A-Za-z0-9_|]+)\)\$$ ]] || refuse "-test.run lists no whole test names: $run"
listed=$(tr '|' '\n' <<<"${BASH_REMATCH[1]}" | LC_ALL=C sort)

test2json="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/bazel/go/test2json"
ran=$("$test2json" <"${given[0]}" |
  jq -r 'select(.Action == "pass" or .Action == "skip" or .Action == "fail") |
    .Test // empty | select(contains("/") | not)' | LC_ALL=C sort)
[[ $ran == "$listed" ]] ||
  refuse "the tests that ran are not the tests listed (< listed, > ran):"$'\n'"$(diff <(printf '%s\n' "$listed") <(printf '%s\n' "$ran") || true)"
printf 'required-cases-check: %s: each of the %s listed tests ran once\n' "${TEST_TARGET:-this test}" "$(wc -l <<<"$listed")"

exec "${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/packages/envoy/scripts/database-skips-check.sh" "${given[@]}"
