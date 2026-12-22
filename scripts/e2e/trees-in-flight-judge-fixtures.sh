#!/usr/bin/env bash
# Runs scripts/e2e/trees-in-flight-judge.sh over each fixture of testdata/trees-in-flight/: a jq
# program `<name>.jq` that prints the `gcloud logging read --format=json` output the judge reads
# (day.jq is their shared day of minute lines), `<name>.expect`, `pass` or `fail`, and, where the
# fixture judges from another start, `<name>.from`. Each fixture is judged as c-production's run
# line judges INFRA's, with its three consumers named (here project ACME's), and then the consumer
# fixtures again with none named. Each verdict must match, and each verdict line must be its
# fixture's own. An empty log must read UNKNOWN. It exits non-zero at the first fixture that does
# not hold, and when a fixture is missing or has no expected verdict line here.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
fixtures="$here/testdata/trees-in-flight"
named=legion-go-ACME-dispatch,legion-go-ACME-github,legion-go-ACME-wake

declare -A reason=(
  [pass]='PASS: 1440 distinct minutes'
  [boot-minute]='PASS: 1440 distinct minutes'
  [stalled]='FAIL: prefix lag exceeds 300 seconds'
  [waiting]='FAIL: exclusive wait exceeds 5 seconds'
  [wait-max]='FAIL: exclusive wait exceeds 5 seconds'
  [missing-minutes]='FAIL: fewer than 1380 distinct minutes'
  [missing-field]='FAIL: missing or invalid minute-line field'
  [missing-consumer]='FAIL: a minute line lacks legion-go-ACME-github'
  [wake-absent]='FAIL: a minute line lacks legion-go-ACME-wake; legion-go-ACME-wake applied nothing in hour 0 of the window, from 2026-01-01T00:00:00Z'
  [no-fact-storm]='FAIL: legion-go-ACME-github applied nothing in hour 10 of the window, from 2026-01-01T10:00:00Z'
  [missing-applied]='FAIL: the minute line of 2026-01-01T08:20:00Z has no whole-number applied for legion-go-ACME-github'
  [applied-string]='FAIL: the minute line of 2026-01-01T08:20:00Z has no whole-number applied for legion-go-ACME-github'
  [applied-one-per-hour]='PASS: 1440 distinct minutes'
  [applied-fraction]='FAIL: the minute line of 2026-01-01T08:20:00Z has no whole-number applied for legion-go-ACME-github'
  [exclusive-by-type-missing]='FAIL: the minute line of 2026-01-01T08:20:00Z has no exclusiveByType object of whole-number counts'
  [exclusive-by-type-number]='FAIL: the minute line of 2026-01-01T08:20:00Z has no exclusiveByType object of whole-number counts'
  [exclusive-by-type-string-count]='FAIL: the minute line of 2026-01-01T08:20:00Z has no exclusiveByType object of whole-number counts'
  [exclusive-by-type-fraction]='FAIL: the minute line of 2026-01-01T08:20:00Z has no exclusiveByType object of whole-number counts'
  [exclusive-by-type-counts]='PASS: 1440 distinct minutes'
  [mid-hour-idle-0730]='FAIL: legion-go-ACME-github applied nothing in hour 7 of the window, from 2026-01-01T07:30:00Z'
  [mid-hour-idle-0800]='PASS: 1440 distinct minutes'
  [boot-minute-applies]='PASS: 1440 distinct minutes'
  [other-project-fills-hour]='FAIL: legion-go-ACME-github applied nothing in hour 10 of the window, from 2026-01-01T10:00:00Z'
  [two-projects]='PASS: 1440 distinct minutes'
  [wrong-type]='FAIL: missing or invalid minute-line field'
  [wrong-revision]='FAIL: wrong revision'
  [outside]='FAIL: minute outside range'
  [ends-at-from]='FAIL: minute outside range'
  [no-overlap]='FAIL: no overlapping trees'
  [empty]='UNKNOWN: no minute lines'
  [empty-array]='UNKNOWN: no minute lines'
)

count=0
for name in "${!reason[@]}"; do
  [ -f "$fixtures/$name.jq" ] && [ -f "$fixtures/$name.expect" ] || { echo "UNKNOWN: missing fixture $name" >&2; exit 1; }
  expected=$(cat "$fixtures/$name.expect")
  from=2026-01-01T00:00:00Z
  [ ! -f "$fixtures/$name.from" ] || from=$(cat "$fixtures/$name.from")
  to=$(date -u -d "$from + 24 hours" +%Y-%m-%dT%H:%M:%S.%NZ)
  input=$(jq -n -L "$fixtures" -f "$fixtures/$name.jq")
  output=$(printf '%s' "$input" | bash "$here/trees-in-flight-judge.sh" --revision fixture --from "$from" --to "$to" \
    --consumers "$named" 2>&1) && status=0 || status=$?
  case "$expected:$status" in
    pass:0 | fail:1) ;;
    *) echo "FAIL $name: expected $expected, exit $status: $output" >&2; exit 1 ;;
  esac
  [[ $output == "${reason[$name]}" ]] || { echo "FAIL $name: wrong verdict line: $output" >&2; exit 1; }
  echo "PASS $name (from $from): $output"
  count=$((count + 1))
done
for program in "$fixtures"/*.jq; do
  name=$(basename "$program" .jq)
  [ "$name" = day ] || [ -n "${reason[$name]+set}" ] || { echo "FAIL: fixture $name has no expected verdict line here" >&2; exit 1; }
done

# With no consumers named, the judge expects the -dispatch, -github and -wake consumers of the one
# project the lines name.
declare -A unnamed=(
  [pass]='PASS: 1440 distinct minutes'
  [missing-consumer]='FAIL: a minute line lacks legion-go-ACME-github'
  [wake-absent]='FAIL: a minute line lacks legion-go-ACME-wake; legion-go-ACME-wake applied nothing in hour 0 of the window, from 2026-01-01T00:00:00Z'
  [other-project-fills-hour]='FAIL: legion-go-ACME-github applied nothing in hour 10 of the window, from 2026-01-01T10:00:00Z'
  [two-projects]='FAIL: not exactly one project names all three: ACME, OTHER'
)
for name in "${!unnamed[@]}"; do
  output=$(jq -n -L "$fixtures" -f "$fixtures/$name.jq" |
    bash "$here/trees-in-flight-judge.sh" --revision fixture --from 2026-01-01T00:00:00Z --to 2026-01-02T00:00:00Z 2>&1) && status=0 || status=$?
  [[ $output == "${unnamed[$name]}" ]] || { echo "FAIL $name with no consumers named: exit $status: $output" >&2; exit 1; }
  echo "PASS $name with no consumers named: $output"
done

# A named consumer the lines never carry is refused: the passing day names three of four.
output=$(jq -n -L "$fixtures" 'include "day"; day' |
  bash "$here/trees-in-flight-judge.sh" --revision fixture --from 2026-01-01T00:00:00Z --to 2026-01-02T00:00:00Z \
    --consumers "$named,legion-go-ACME-other" 2>&1) && status=0 || status=$?
[ "$status:$output" = '1:FAIL: a minute line lacks legion-go-ACME-other; legion-go-ACME-other applied nothing in hour 0 of the window, from 2026-01-01T00:00:00Z' ] || { echo "FAIL named consumers: exit $status: $output" >&2; exit 1; }
echo "PASS named consumers: $output"

# The window must be exactly 24 hours: the first 23 hours of the day, judged over those 23 hours,
# would pass with 1,380 minutes, and are refused.
output=$(jq -n -L "$fixtures" 'include "day"; day | .[:1380]' |
  bash "$here/trees-in-flight-judge.sh" --revision fixture --from 2026-01-01T00:00:00Z --to 2026-01-01T23:00:00Z \
    --consumers "$named" 2>&1) && status=0 || status=$?
[ "$status:$output" = '2:FAIL: the window must be exactly 24 hours: --to is not --from + 24 h' ] || { echo "FAIL 23-hour window: exit $status: $output" >&2; exit 1; }
echo "PASS 23-hour window: $output"

[ "$count" -gt 0 ] || { echo 'UNKNOWN: no fixtures ran' >&2; exit 1; }
