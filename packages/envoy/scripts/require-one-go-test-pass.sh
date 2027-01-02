#!/usr/bin/env bash
set -euo pipefail

log=${1:?usage: require-one-go-test-pass.sh <inner log> <the inner arguments>...}
shift
run=
while (($# > 0)); do
  case "$1" in
  -test.run)
    run=${2:-}
    shift $(($# >= 2 ? 2 : 1))
    ;;
  -test.run=*)
    run=${1#-test.run=}
    shift
    ;;
  *) shift ;;
  esac
done
one='^\^([A-Za-z0-9_]+)\$$'
grouped='^\^\(([A-Za-z0-9_]+)\)\$$'
if ! [[ "$run" =~ $one || "$run" =~ $grouped ]]; then
  echo "require-one-go-test-pass: the inner ran -test.run '$run', not one exact test as ^<Test>\$ or ^(<Test>)\$" >&2
  exit 2
fi
test=${BASH_REMATCH[1]}

test2json="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/bazel/go/test2json"
if [[ ! -x "$test2json" ]]; then
  echo "require-one-go-test-pass: no test2json at $test2json: the check's target holds //bazel/go:test2json in its data" >&2
  exit 2
fi
events=${TEST_UNDECLARED_OUTPUTS_DIR:-$(dirname "$log")}/go-test-events.jsonl
"$test2json" -t <"$log" >"$events"
require_pass() {
  local name=$1 ends
  ends=$(jq -nr --arg test "$name" '[inputs | select(.Test == $test) | .Action | select(. == "pass" or . == "skip" or . == "fail")] | join(" ")' "$events")
  if [[ "$ends" != pass ]]; then
    echo "require-one-go-test-pass: $name ended in '${ends:-no event of its own}' in this run's events ($events), not in a pass alone" >&2
    exit 1
  fi
}

require_pass "$test"
while IFS= read -r subtest; do
  if [[ -n "$subtest" ]]; then
    require_pass "$test/$subtest"
  fi
done <<<"${LEGION_REQUIRED_GO_SUBTESTS:-}"
echo "require-one-go-test-pass: $test passed in this run: $events"
