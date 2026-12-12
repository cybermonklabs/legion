#!/usr/bin/env bash
# Runs scripts/e2e/trees-in-flight-judge.sh over each fixture of testdata/trees-in-flight/: a jq
# program `<name>.jq` that prints the `gcloud logging read --format=json` output the judge reads
# (day.jq is their shared day of minute lines), and `<name>.expect`, `pass` or `fail`. Each verdict
# must match, and each failure must name its own reason. An empty log must read UNKNOWN. It exits
# non-zero at the first fixture that does not hold, and when a fixture is missing.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
fixtures="$here/testdata/trees-in-flight"
judge=(bash "$here/trees-in-flight-judge.sh" --revision fixture --from 2026-01-01T00:00:00Z --to 2026-01-02T00:00:00Z)

declare -A reason=(
  [pass]='PASS: 1440 distinct minutes'
  [stalled]='FAIL: prefix lag exceeds 300 seconds'
  [waiting]='FAIL: exclusive wait exceeds 5 seconds'
  [missing-minutes]='FAIL: fewer than 1380 distinct minutes'
  [missing-field]='FAIL: missing or invalid minute-line field'
  [wrong-type]='FAIL: missing or invalid minute-line field'
  [wrong-revision]='FAIL: wrong revision'
  [outside]='FAIL: minute outside range'
  [no-overlap]='FAIL: no overlapping trees'
  [empty]='UNKNOWN: no minute lines'
  [empty-array]='UNKNOWN: no minute lines'
)

count=0
for name in "${!reason[@]}"; do
  [ -f "$fixtures/$name.jq" ] && [ -f "$fixtures/$name.expect" ] || { echo "UNKNOWN: missing fixture $name" >&2; exit 1; }
  expected=$(cat "$fixtures/$name.expect")
  input=$(jq -n -L "$fixtures" -f "$fixtures/$name.jq")
  output=$(printf '%s' "$input" | "${judge[@]}" 2>&1) && status=0 || status=$?
  case "$expected:$status" in
    pass:0 | fail:1) ;;
    *) echo "FAIL $name: expected $expected, exit $status: $output" >&2; exit 1 ;;
  esac
  [ "$output" = "${reason[$name]}" ] || { echo "FAIL $name: wrong reason: $output" >&2; exit 1; }
  echo "PASS $name: $output"
  count=$((count + 1))
done
for program in "$fixtures"/*.jq; do
  name=$(basename "$program" .jq)
  [ "$name" = day ] || [ -n "${reason[$name]+set}" ] || { echo "FAIL: fixture $name has no expected reason here" >&2; exit 1; }
done

# The range is a UTC instant, not a whole minute: a line at 00:00:00 is before a range from
# 00:00:00.5.
output=$(jq -n -L "$fixtures" 'include "day"; [line(1440)]' |
  bash "$here/trees-in-flight-judge.sh" --revision fixture --from 2026-01-02T00:00:00.5Z --to 2026-01-03T00:00:00Z 2>&1) && status=0 || status=$?
[ "$status:$output" = '1:FAIL: minute outside range' ] || { echo "FAIL fractional boundary: exit $status: $output" >&2; exit 1; }
echo "PASS fractional boundary: $output"

[ "$count" -gt 0 ] || { echo 'UNKNOWN: no fixtures ran' >&2; exit 1; }
