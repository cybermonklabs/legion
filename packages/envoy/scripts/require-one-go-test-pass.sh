#!/usr/bin/env bash
set -euo pipefail

log=${1:?usage: require-one-go-test-pass.sh <inner log> <the inner arguments>...}
shift
run= skip=
while (($# > 0)); do
  case "$1" in
  -test.run | -test.skip)
    if [[ "$1" == -test.run ]]; then run=${2:-}; else skip=${2:-}; fi
    shift $(($# >= 2 ? 2 : 1))
    ;;
  -test.run=*)
    run=${1#-test.run=}
    shift
    ;;
  -test.skip=*)
    skip=${1#-test.skip=}
    shift
    ;;
  *) shift ;;
  esac
done
one='^\^([A-Za-z0-9_]+)\$'
cases='((/\.\*)*)/\^\(([A-Za-z0-9|]+)\)\$$'
above= named= level=0
if [[ -z "$skip" && "$run" =~ $one$cases ]]; then
  test=${BASH_REMATCH[1]} above=${BASH_REMATCH[2]} named=${BASH_REMATCH[4]} level=1
elif [[ "$run" =~ $one$ ]]; then
  test=${BASH_REMATCH[1]}
  if [[ -n "$skip" ]]; then
    [[ "$skip" =~ $one$cases && "${BASH_REMATCH[1]}" == "$test" ]] || {
      echo "require-one-go-test-pass: the inner ran -test.skip '$skip', not some cases of $test as ^$test\$/^(<case>|...)\$" >&2
      exit 2
    }
    above=${BASH_REMATCH[2]} level=1
  fi
else
  echo "require-one-go-test-pass: the inner ran -test.run '$run', not one test as ^<Test>\$ or some of its cases as ^<Test>\$/^(<case>|...)\$" >&2
  exit 2
fi
((level == 0)) || level=$((${#above} / 3 + 1))

test2json="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/bazel/go/test2json"
if [[ ! -x "$test2json" ]]; then
  echo "require-one-go-test-pass: no test2json at $test2json: the check's target holds //bazel/go:test2json in its data" >&2
  exit 2
fi
events=${TEST_UNDECLARED_OUTPUTS_DIR:-$(dirname "$log")}/go-test-events.jsonl
"$test2json" -t <"$log" >"$events"
faults=$(jq -nr --arg test "$test" --arg named "$named" --argjson level "$level" '
  [inputs | select(.Test == $test or ((.Test // "") | startswith($test + "/")))
    | select(.Action == "pass" or .Action == "skip" or .Action == "fail")] as $ends
  | ([$ends[] | select(.Test == $test) | .Action] | unique | join(" ")) as $end
  | [$ends[] | select(.Action == "pass") | .Test | split("/") | select(length > $level) | .[$level]] as $passed
  | (if $end == "pass" then empty
     else "\($test) ended in \u0027\(if $end == "" then "no event of its own" else $end end)\u0027, not in a pass alone" end),
    ($ends[] | select(.Action == "skip" and .Test != $test) | "\(.Test) skipped"),
    (if $level > 0 and ($passed | length) == 0 then "no case of \($test) passed" else empty end),
    ($named | split("|")[] | select(. as $case | $passed | any(. == $case) | not) | "no case \(.) of \($test) passed")
' "$events")
if [[ -n "$faults" ]]; then
  while IFS= read -r fault; do
    echo "require-one-go-test-pass: $fault in this run's events ($events)" >&2
  done <<<"$faults"
  exit 1
fi
echo "require-one-go-test-pass: $test passed in this run with no skip: $events"
