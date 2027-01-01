#!/usr/bin/env bash
set -euo pipefail

name=require-each-go-test-pass
log=${1:?usage: require-each-go-test-pass.sh <inner log> <the inner arguments>...}
shift
run=
while (($# > 0)); do
  case "$1" in
  -test.run | --test.run)
    run=${2:-}
    shift $(($# >= 2 ? 2 : 1))
    ;;
  -test.run=* | --test.run=*)
    run=${1#*=}
    shift
    ;;
  -*test.skip*)
    echo "$name: the inner ran $1, which can leave out a subtest of a test that then passes" >&2
    exit 2
    ;;
  -test.paniconexit0 | -test.v | -*=*) shift ;;
  *)
    echo "$name: the inner ran the argument '$1', not a flag as -<flag>=<value>, so this check cannot tell which tests it chose" >&2
    exit 2
    ;;
  esac
done
whole='^\^(\(([A-Za-z0-9_]+(\|[A-Za-z0-9_]+)*)\)|[A-Za-z0-9_]+)\$$'
if ! [[ "$run" =~ $whole ]]; then
  echo "$name: the inner ran -test.run '$run', not whole tests as ^<Test>\$ or ^(<Test>|<Test>)\$" >&2
  exit 2
fi
IFS='|' read -ra tests <<<"${BASH_REMATCH[2]:-${BASH_REMATCH[1]}}"

test2json="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/bazel/go/test2json"
if [[ ! -x "$test2json" ]]; then
  echo "$name: no test2json at $test2json: the check's target holds //bazel/go:test2json in its data" >&2
  exit 2
fi
events=${TEST_UNDECLARED_OUTPUTS_DIR:-$(dirname "$log")}/go-test-events.jsonl
"$test2json" -t <"$log" >"$events"
status=0
for test in "${tests[@]}"; do
  ends=$(jq -nr --arg test "$test" '[inputs | select(.Test == $test) | .Action | select(. == "pass" or . == "skip" or . == "fail")] | unique | join(" ")' "$events")
  if [[ "$ends" == pass ]]; then
    echo "$name: $test passed in this run: $events"
  else
    echo "$name: $test ended in '${ends:-no event of its own}' in this run's events ($events), not in a pass alone" >&2
    status=1
  fi
done
exit "$status"
