#!/usr/bin/env bash
# Runs scripts/e2e/fallback-census-judge.sh over each fixture of testdata/fallback-census/
# (INFRA-9065's c-exclusive-by-type check): a jq program `<name>.jq` that prints the census lines
# the judge reads on its standard input (census.jq holds the shared helpers and a census that
# passes), `<name>.expect`, the verdict line the judge must print last, and, where a package's go
# test did not end ok, `<name>.results`, the results file the judge reads in place of
# default.results. The judge runs in the mode `<name>.mode` names, else pre-r6, over the head's
# migration names `<name>.migrations`, else default.migrations (a head without the kept facts). A
# PASS verdict must exit 0, and every other verdict 1. It exits non-zero at the first fixture that
# does not hold, when a fixture lacks its .expect or its .jq, and when no fixture ran. Needs bash
# and jq.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
fixtures="$here/testdata/fallback-census"
judge="$here/fallback-census-judge.sh"

count=0
for program in "$fixtures"/*.jq; do
  name=$(basename "$program" .jq)
  [ "$name" != census ] || continue
  [ -f "$fixtures/$name.expect" ] || { echo "FAIL: fixture $name has no $name.expect" >&2; exit 1; }
  expected=$(cat "$fixtures/$name.expect")
  results="$fixtures/default.results"
  [ ! -f "$fixtures/$name.results" ] || results="$fixtures/$name.results"
  mode=pre-r6
  [ ! -f "$fixtures/$name.mode" ] || mode=$(cat "$fixtures/$name.mode")
  migrations="$fixtures/default.migrations"
  [ ! -f "$fixtures/$name.migrations" ] || migrations="$fixtures/$name.migrations"
  output=$(jq -n -r -L "$fixtures" -f "$program" |
    bash "$judge" --mode "$mode" --migrations "$migrations" --results "$results" 2>&1) && status=0 || status=$?
  verdict=$(printf '%s\n' "$output" | tail -n 1)
  case "$expected" in PASS:*) want=0 ;; *) want=1 ;; esac
  [ "$status" = "$want" ] || { echo "FAIL $name: exit $status, want $want: $verdict" >&2; exit 1; }
  [ "$verdict" = "$expected" ] || { echo "FAIL $name: verdict $verdict, want $expected" >&2; exit 1; }
  echo "PASS $name: $verdict"
  count=$((count + 1))
done
for expect in "$fixtures"/*.expect; do
  name=$(basename "$expect" .expect)
  [ -f "$fixtures/$name.jq" ] || { echo "FAIL: $name.expect has no $name.jq" >&2; exit 1; }
done

# The judge prints the table it judged above its verdict, one tab-separated row a type: the facts
# that began shared and exclusive, the fallbacks counted, the share, the fallbacks by reason, and the
# stream of C3's measurement the type belongs to.
table=$(jq -n -r -L "$fixtures" 'include "census"; healthy, handoffs(37; "fence"; 3)' |
  bash "$judge" --mode pre-r6 --migrations "$fixtures/default.migrations" --results "$fixtures/default.results" 2>&1) || true
row=$(printf '%s\n' "$table" | awk -F '\t' '$1 == "HandoffComplete"')
[ "$row" = $'HandoffComplete\t40\t0\t3\t7.5%\tfence=3\t-' ] || { echo "FAIL table: the HandoffComplete row reads: $row" >&2; exit 1; }
row=$(printf '%s\n' "$table" | awk -F '\t' '$1 == "PullRequestOpened"')
[ "$row" = $'PullRequestOpened\t18\t0\t0\t0.0%\tunrecorded=8 (R2)\tGitHub' ] || { echo "FAIL table: the PullRequestOpened row reads: $row" >&2; exit 1; }
row=$(printf '%s\n' "$table" | awk -F '\t' '$1 == "SignOff"')
[ "$row" = $'SignOff\t41\t0\t0\t0.0%\tplacement=1 (same scope)\t-' ] || { echo "FAIL table: the SignOff row reads: $row" >&2; exit 1; }
mode_line=$(printf '%s\n' "$table" | head -n 1)
[ "$mode_line" = "MODE pre-r6 (the head's migrations show pre-r6)" ] || { echo "FAIL table: the mode line reads: $mode_line" >&2; exit 1; }
echo "PASS table rows"

# Without --results, --mode or --migrations the judge refuses to judge.
output=$(printf '' | bash "$judge" --migrations "$fixtures/default.migrations" --results "$fixtures/default.results" 2>&1) && status=0 || status=$?
[ "$status" = 2 ] || { echo "FAIL without --mode: exit $status: $output" >&2; exit 1; }
echo "PASS without --mode: exit 2"
output=$(printf '' | bash "$judge" --mode pre-r6 --results "$fixtures/default.results" 2>&1) && status=0 || status=$?
[ "$status" = 2 ] || { echo "FAIL without --migrations: exit $status: $output" >&2; exit 1; }
echo "PASS without --migrations: exit 2"
output=$(printf '' | bash "$judge" --mode pre-r6 --migrations "$fixtures/default.migrations" 2>&1) && status=0 || status=$?
[ "$status" = 2 ] || { echo "FAIL without --results: exit $status: $output" >&2; exit 1; }
echo "PASS without --results: exit 2"
output=$(printf '' | bash "$judge" --mode r6 --migrations "$fixtures/default.migrations" --results "$fixtures/default.results" 2>&1) && status=0 || status=$?
[ "$status" = 2 ] || { echo "FAIL --mode r6: exit $status: $output" >&2; exit 1; }
echo "PASS --mode r6: exit 2"

# The census takes the mode Verification v41's run line names, --mode kept-facts: it passes the mode
# check and refuses at the next one, a --step-bytes of 0. Any other spelling, kept-fact among them,
# is refused at the mode check, by the census and by the judge.
census="$here/fallback-census.sh"
output=$(bash "$census" --ref HEAD --out "$fixtures/no-such-dir" --mode kept-facts --step-bytes 0 2>&1) && status=0 || status=$?
[ "$status" = 2 ] && [ "$output" = 'fallback-census: --step-bytes must be a whole number up to 100000' ] ||
  { echo "FAIL census --mode kept-facts: exit $status: $output" >&2; exit 1; }
echo "PASS census --mode kept-facts: past the mode check"
output=$(bash "$census" --ref HEAD --out "$fixtures/no-such-dir" --mode kept-fact 2>&1) && status=0 || status=$?
[ "$status" = 2 ] && [ "$output" = 'fallback-census: --mode must be pre-r6 or kept-facts' ] ||
  { echo "FAIL census --mode kept-fact: exit $status: $output" >&2; exit 1; }
echo "PASS census --mode kept-fact: exit 2"
output=$(printf '' | bash "$judge" --mode kept-fact --migrations "$fixtures/default.migrations" --results "$fixtures/default.results" 2>&1) && status=0 || status=$?
[ "$status" = 2 ] || { echo "FAIL --mode kept-fact: exit $status: $output" >&2; exit 1; }
echo "PASS --mode kept-fact: exit 2"

[ "$count" -gt 0 ] || { echo 'UNKNOWN: no fixtures ran' >&2; exit 1; }
echo "PASS: $count fixtures"
