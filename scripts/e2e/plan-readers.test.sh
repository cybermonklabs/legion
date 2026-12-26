#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/plan-readers.XXXXXXXX")
trap 'rm -f -- "$scratch/dispatch"; rmdir -- "$scratch"' EXIT
cat >"$scratch/dispatch" <<'DISPATCH'
#!/usr/bin/env bash
set -euo pipefail

case "$*" in
  'plans --project LEG --since 1970-01-01T00:00:00Z')
    printf 'LEG: %s finished issues\n' "$PLAN_FIXTURE_COUNT"
    case "$PLAN_FIXTURE" in
      unprefixed)
        printf '%s\n' 'LEG-2 closed 2026-11-16T12:00:00Z plan owner (1 tasks: implementer:implementer) ratings 4/5 "The implementation needed a second pass." time 1h30m attempts 5 failures 2 on set model 0 off 0 unknown 0 fixes 1'
        ;;
      substituted)
        printf '%s\n' 'A notice stood in for the other issue.'
        ;;
      *)
        printf '%s\n' 'LEG-2 closed 2026-11-16T12:00:00Z run 2 plan owner (1 tasks: implementer:implementer) version 3 | run 2 plan owner (1 tasks: implementer:implementer) version 2 ratings 4/5 "The implementation needed a second pass." time 1h30m attempts 5 failures 2 on set model 0 off 0 unknown 0 fixes 1'
        ;;
    esac
    legacy='LEG-1 closed 2026-11-16T11:50:00Z plan default (1 tasks: implementer) ratings 3/5 "The report says \"approved\"." time 1h20m failed steps 1 on set model 2 off 0 unknown 1 fixes 1'
    printf '%s\n' "$legacy"
    if [[ $PLAN_FIXTURE == duplicate ]]; then printf '%s\n' "$legacy"; fi
    ;;
  'steps --issue LEG-1' | 'steps --issue LEG-2')
    printf '%s: 3 steps in 1 tasks\n' "$3"
    printf '%s\n' \
      'default 1 step implementer implementation attempt 1 implementer model 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown' \
      'default 0 retro implementer - attempt 1 implementer model 2026-11-16T09:40:00Z 2026-11-16T10:20:00Z passed set - answered unknown' \
      'default 0 merge merger - attempt 1 - - - 2026-11-16T10:20:00Z passed set - answered unknown'
    ;;
  *)
    printf 'Unexpected dispatch invocation: %s\n' "$*" >&2
    exit 99
    ;;
esac
DISPATCH
chmod +x "$scratch/dispatch"

failed=0
check() {
  local fixture=$1 count=$2 expected=$3 verdict=$4 script=$5
  shift 5
  local code=0 output last
  output=$(PATH="$scratch:$PATH" PLAN_FIXTURE="$fixture" PLAN_FIXTURE_COUNT="$count" bash "$here/$script" "$@") || code=$?
  last=${output##*$'\n'}
  if [[ $code == "$expected" && $last == "$verdict"* ]]; then
    printf 'PASS: %s %s %s returned %s, %s\n' "$fixture" "$script" "$*" "$code" "$last"
  else
    printf 'FAIL: %s %s %s returned %s, expected %s and %s\n%s\n' "$fixture" "$script" "$*" "$code" "$expected" "$verdict" "$output" >&2
    failed=1
  fi
}

check mixed 2 0 'PASS: LEG-1: plan default (1 tasks: implementer), ratings 3/5' plan-ratings-read.sh LEG LEG-1
check mixed 2 0 'PASS: LEG-1: 3 records; steps 1 to 1' step-records-read.sh LEG-1
check mixed 2 2 'UNKNOWN: LEG-2 uses a task plan' plan-ratings-read.sh LEG LEG-2
check mixed 2 2 'UNKNOWN: LEG-2 uses a task plan' step-records-read.sh LEG-2
check missing 2 1 'FAIL: the read lists 2 finished issues of LEG and no line of LEG-3' plan-ratings-read.sh LEG LEG-3
check unprefixed 2 2 'UNKNOWN: the line of LEG-2 is no finished issue:' step-records-read.sh LEG-2
check count-mismatch 3 2 'UNKNOWN: the plans header says 3 finished issues and 2 lines of issues follow it' step-records-read.sh LEG-1
check substituted 2 2 'UNKNOWN: the line is no finished issue: A notice' plan-ratings-read.sh LEG LEG-1
check substituted 2 2 'UNKNOWN: the line is no finished issue: A notice' step-records-read.sh LEG-1
check duplicate 3 1 'FAIL: the read lists LEG-1 2 times' plan-ratings-read.sh LEG LEG-1
check duplicate 3 2 'UNKNOWN: dispatch plans lists LEG-1 2 times' step-records-read.sh LEG-1
exit "$failed"
