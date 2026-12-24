#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../../.." && pwd)
if [[ $# != 0 ]]; then
  printf 'Usage: engine-cases.sh v-engine-wait-order\n' >&2
  exit 2
fi
if [[ -z ${LEGION_TEST_PG_DSN:-} ]]; then
  printf 'UNKNOWN v-engine-wait-order: LEGION_TEST_PG_DSN does not name a test database\n' >&2
  exit 3
fi
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-wait-order.XXXXXXXX")
log=$work/go-test.jsonl
stderr=$work/go-test.stderr.log
go_status=0
(cd "$root/packages/daemon" && go test -p 1 -json -count=1 -run '^TestEngineWaitOrder(E3|SessionFact)$' ./internal/daemon) >"$log" 2>"$stderr" || go_status=$?
expected=(
  TestEngineWaitOrderE3/review.ready_changed
  TestEngineWaitOrderE3/evidence.standing_changed
  TestEngineWaitOrderSessionFact/after_declaration_before_registration
  TestEngineWaitOrderSessionFact/after_registration_before_check
  TestEngineWaitOrderSessionFact/replacement_still_starting
  TestEngineWaitOrderSessionFact/waiting_again
  TestEngineWaitOrderSessionFact/running_then_ended
  TestEngineWaitOrderSessionFact/running_then_failed
  TestEngineWaitOrderSessionFact/running_then_starting
  TestEngineWaitOrderSessionFact/running_then_exhausted
)
if rows=$(jq -rs '
  map(select(.Package == "github.com/sjawhar/legion/daemon/internal/daemon" and
    (.Action == "pass" or .Action == "fail" or .Action == "skip"))) as $results
  | $ARGS.positional[] as $name
  | [$results[] | select(.Test == $name) | .Action] as $outcomes
  | (if $outcomes == ["pass"] then "PASS"
     elif $outcomes == ["fail"] then "FAIL"
     else "UNKNOWN" end) + " " + $name
' "$log" --args "${expected[@]}"); then
  printf '%s\n' "$rows"
else
  printf 'UNKNOWN %s\n' "${expected[@]}"
  rows="UNKNOWN unreadable test results"
fi
if ((go_status != 0)) || [[ $rows == *"FAIL "* ]]; then
  printf 'FAIL v-engine-wait-order: go exit %s; results: %s; stderr: %s\n' "$go_status" "$log" "$stderr" >&2
  exit 1
fi
if [[ $rows == *"UNKNOWN "* ]]; then
  printf 'UNKNOWN v-engine-wait-order: incomplete test results in %s; stderr: %s\n' "$log" "$stderr" >&2
  exit 3
fi
printf 'PASS v-engine-wait-order: %s\n' "$log"
