#!/usr/bin/env bash
# packages/envoy/scripts/database-skips-report.test.sh
#
# The reader contract of database-skips.sh, over the recorded reports in fixtures/database-skips/,
# each the output of `go tool test2json -p github.com/sjawhar/envoy/internal/dispatch/api`: raced,
# twice-1 and twice-2 of a planted test binary that test2json ran with -test.v=test2json (its exit
# status gives the package's fail); the others of a -v log on its stdin, as database-skips-check.sh
# converts a target's test.log. Each fixture's Output fields hold the test's log, which
# `jq -rj 'select(.Action == "output") | .Output' FILE` prints. No case runs go test, go build or
# any other go command: a go first on PATH that records each call in a file is never called.
#
#   1. a report whose tests passed passes, printing database_skips=0;
#   2. a planted skip that EXPECTED_SKIPS does not name is printed as `SKIP <package> <test>` and
#      fails the reader, and the expected skip beside it is not counted;
#   3. a skip EXPECTED_SKIPS names passes; a copy of the reader without that line counts it and
#      fails, and a copy whose line gives no reason is refused;
#   4. a report that holds no test of the package that passed or failed reads UNKNOWN and fails:
#      one of another package, one whose only tests are expected skips, and an empty, a missing
#      and a broken report;
#   5. a failed test fails, naming it and printing its own lines and no passed test's, also when
#      a test the binary ran twice under one name failed in one run and passed in the other,
#      whichever run failed, and a race report test2json filed under a test that passed is printed;
#   6. -run= and -skip= narrow which EXPECTED_SKIPS lines the report must hold: with neither, every
#      line of the package is held and a report that lacks one reads UNKNOWN; a line the pattern
#      leaves out is not held; a line it takes and the report lacks reads UNKNOWN, naming that line
#      alone; a pattern that is no list of whole test names is refused; a name with a non-ASCII
#      letter is taken;
#   6b. --shard holds a line whose test this shard runs (UNKNOWN when the report lacks it) and one
#      whose test the binary does not declare, and no line of another shard's test; a shard list
#      that cannot be read is UNKNOWN;
#   7. the reader runs no go, and refuses a call without --report or --package, a second
#      --package, and each option of the modes it no longer has.
#
# Each test the fixtures plant is named TestPlanted..., so a grep of a CI log tells a planted
# failure from a real one. A case that passes prints the reader's exit and stdout only; its stderr,
# which holds a planted failure's lines, is printed only beside a case that failed.
#
# It prints a PASS: or FAIL: line per case, then `database-skips-report.test.sh: passed` or
# `database-skips-report.test.sh: failed (<n> of <m>)`, and exits 0 or 1. Needs bash, jq and
# coreutils.
#
# Usage: packages/envoy/scripts/database-skips-report.test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
reader="$here/database-skips.sh"
fixtures="$here/fixtures/database-skips"
api=github.com/sjawhar/envoy/internal/dispatch/api
# A test of the API package that passes, and the expected skip the fixtures hold beside it.
anchor=TestTheDeploymentsRelatedCheckAllowanceIsTheDocumentedBound
expected=TestCountedWorkOfOneWalkOfTheList

work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/database-skips-report.XXXXXX")"
trap 'rm -rf "$work"' EXIT

passed=0
failed=0
runs=0

# run NAME SCRIPT ARG...: runs SCRIPT with ARG..., keeping its stdout, stderr and exit by NAME;
# RUN_NAME names the run to the planted go below.
run() {
  local name="$1" script="$2" code=0
  shift 2
  RUN_NAME="$name" "$script" "$@" >"$work/$name.out" 2>"$work/$name.err" || code=$?
  echo "$code" >"$work/$name.exit"
  runs=$((runs + 1))
}
code() { cat "$work/$1.exit"; }
out() { cat "$work/$1.out"; }
# printed NAME LINE: whether NAME's stdout holds LINE as a whole line.
printed() { grep -qxF -- "$2" "$work/$1.out"; }
# said NAME TEXT: whether NAME's stderr holds TEXT.
said() { grep -qF -- "$2" "$work/$1.err"; }
seen() { printf 'exit %s, printed %s' "$(code "$1")" "$(tr '\n' '|' <"$work/$1.out")"; }
# verdict <0 for a pass> CASE EVIDENCE [WHAT A FAILURE ADDS]: one PASS: or FAIL: line; the fourth
# argument is printed only beside a FAIL.
verdict() {
  if [ "$1" = 0 ]; then
    passed=$((passed + 1))
    printf 'PASS: %s — %s\n' "$2" "$3"
  else
    failed=$((failed + 1))
    printf 'FAIL: %s — %s%s\n' "$2" "$3" "${4:+; $4}"
  fi
}
# judge <0 for a pass> NAME CASE: the verdict on the run NAME, its stderr printed only beside a FAIL.
judge() { verdict "$1" "$3" "$(seen "$2")" "stderr $(tr '\n' '|' <"$work/$2.err")"; }
# unknown NAME TEXT CASE: the run read UNKNOWN, exited 1 and said TEXT.
unknown() {
  judge "$([ "$(code "$1")" = 1 ] && [ "$(out "$1")" = 'database_skips=UNKNOWN' ] && said "$1" "$2" && echo 0 || echo 1)" "$1" "$3"
}
# refused NAME CASE: the run exited 1 on a usage error.
refused() {
  judge "$([ "$(code "$1")" = 1 ] && said "$1" 'usage:' && echo 0 || echo 1)" "$1" "$2"
}

# table_tests: the tests EXPECTED_SKIPS lists for the API package, read off the reader's own table.
table_tests() { sed -n "s|^\(EXPECTED_SKIPS='\)\{0,1\}$api \([A-Za-z0-9_]*\) .*|\2|p" "$reader"; }
if ! table_tests | grep -qxF "$expected"; then
  echo "database-skips-report.test.sh: EXPECTED_SKIPS in $reader names no $api $expected, which the fixtures hold as the expected skip" >&2
  echo "database-skips-report.test.sh: failed (UNKNOWN: the expected-skip table)"
  exit 1
fi
others="$(table_tests | grep -vxF "$expected" | paste -sd '|')"

# A go first on PATH that writes each call's arguments to go-calls and fails: a file, not a
# stream, so a reader that silenced go's output would still leave its call there. Its own
# control: a command that runs go runs it, and leaves one line.
mkdir -p "$work/bin"
# shellcheck disable=SC2016 # $RUN_NAME and $* are the stub's, expanded when it runs
printf '#!/bin/sh\necho "$RUN_NAME: go $*" >>"%s"\nexit 3\n' "$work/go-calls" >"$work/bin/go"
chmod +x "$work/bin/go"
PATH="$work/bin:$PATH"
export PATH
run planted-go go version
judge "$([ "$(code planted-go)" = 3 ] && [ "$(cat "$work/go-calls")" = 'planted-go: go version' ] && echo 0 || echo 1)" planted-go \
  "control: the go a command finds on PATH is the planted one, which records its call and fails"

echo "database-skips-report.test.sh: case 1, a passing report" >&2
run passing "$reader" --report "$fixtures/passing.jsonl" "-run=^($anchor)\$" --package "$api"
judge "$([ "$(code passing)" = 0 ] && [ "$(out passing)" = 'database_skips=0' ] && echo 0 || echo 1)" passing \
  "case 1: a report whose tests passed passes"

echo "database-skips-report.test.sh: case 2, a planted skip" >&2
run planted "$reader" --report "$fixtures/planted.jsonl" "-run=^($anchor|$expected|TestPlantedSkip)\$" --package "$api"
judge "$([ "$(code planted)" = 1 ] && [ "$(grep -c '^SKIP ' "$work/planted.out")" = 1 ] &&
  printed planted "SKIP $api TestPlantedSkip" && printed planted 'database_skips=1' && echo 0 || echo 1)" planted \
  "case 2: a skip EXPECTED_SKIPS does not name is counted, naming it, and fails the reader; the expected skip beside it is not counted"

echo "database-skips-report.test.sh: case 3, an expected skip" >&2
run expected "$reader" --report "$fixtures/expected.jsonl" "-run=^($anchor|$expected)\$" --package "$api"
judge "$([ "$(code expected)" = 0 ] && [ "$(out expected)" = 'database_skips=0' ] && echo 0 || echo 1)" expected \
  "case 3: a skip EXPECTED_SKIPS names passes"
without="$work/database-skips-without.sh"
grep -v "^$api $expected " "$reader" >"$without"
chmod +x "$without"
run without "$without" --report "$fixtures/expected.jsonl" "-run=^($anchor|$expected)\$" --package "$api"
judge "$([ "$(($(wc -l <"$reader") - $(wc -l <"$without")))" = 1 ] && [ "$(code without)" = 1 ] &&
  [ "$(grep -c '^SKIP ' "$work/without.out")" = 1 ] && printed without "SKIP $api $expected" && echo 0 || echo 1)" without \
  "case 3: a copy of the reader without that EXPECTED_SKIPS line, one line shorter, counts the skip and fails"
noreason="$work/database-skips-noreason.sh"
sed "s|^\($api $expected\) .*|\1|" "$reader" >"$noreason"
chmod +x "$noreason"
run noreason "$noreason" --report "$fixtures/expected.jsonl" "-run=^($anchor|$expected)\$" --package "$api"
unknown noreason "EXPECTED_SKIPS line \"$api $expected\" gives no reason" \
  "case 3: a copy whose EXPECTED_SKIPS line gives no reason is refused when it starts"

echo "database-skips-report.test.sh: case 4, reports that show no run" >&2
holdrecord=github.com/sjawhar/envoy/internal/holdrecord
run elsewhere "$reader" --report "$fixtures/expected.jsonl" --package "$holdrecord"
unknown elsewhere "holds no test of $holdrecord that passed or failed" \
  "case 4: a report that holds no test of the package --package names is UNKNOWN"
run only-expected "$reader" --report "$fixtures/only-expected.jsonl" "-run=^($expected)\$" --package "$api"
unknown only-expected "holds no test of $api that passed or failed" \
  "case 4: a report whose only tests are expected skips is UNKNOWN"
: >"$work/empty.jsonl"
run empty "$reader" --report "$work/empty.jsonl" --package "$api"
unknown empty "the report $work/empty.jsonl is empty" "case 4: an empty report is UNKNOWN"
run missing "$reader" --report "$work/missing.jsonl" --package "$api"
unknown missing "the report $work/missing.jsonl does not exist" "case 4: a missing report is UNKNOWN"
echo 'ok  	github.com/sjawhar/envoy/internal/dispatch/api	0.012s' >"$work/broken.jsonl"
run broken "$reader" --report "$work/broken.jsonl" --package "$api"
unknown broken "is not a go test -json stream" "case 4: a report that is no test2json stream is UNKNOWN"

echo "database-skips-report.test.sh: case 5, failed tests" >&2
run failed "$reader" --report "$fixtures/failed.jsonl" "-run=^($anchor|TestPlantedPassBeside|TestPlantedFailure)\$" --package "$api"
judge "$([ "$(code failed)" = 1 ] && [ "$(out failed)" = 'database_skips=0' ] && said failed "FAIL $api TestPlantedFailure" &&
  said failed 'zz_planted_test.go:9: the planted failure' && ! said failed 'a line TestPlantedPassBeside printed itself' &&
  echo 0 || echo 1)" failed \
  "case 5: a report holding a failed test fails, naming it and printing its lines and none of a passed test's"
# A test the binary runs twice under one name, as internal/cipher/proxy's TestMain runs its whole
# suite once per protocol: test2json reports both runs under that name. The run that failed has
# its failure's lines printed though the other run passed, whichever run failed, and the run that
# passed has none of its own lines printed.
for failed_run in 1 2; do
  run "twice-$failed_run" "$reader" --report "$fixtures/twice-$failed_run.jsonl" "-run=^(TestPlantedTwice)\$" --package "$api"
  judge "$([ "$(code "twice-$failed_run")" = 1 ] && said "twice-$failed_run" "FAIL $api TestPlantedTwice" &&
    said "twice-$failed_run" "the planted failure of run $failed_run" &&
    ! said "twice-$failed_run" 'a line TestPlantedTwice printed in the run that passed' && echo 0 || echo 1)" "twice-$failed_run" \
    "case 5: a test run twice under one name that fails in run $failed_run and passes in the other has its failure's lines printed, and none of the passing run's own"
done
# A race detector's report is printed unframed: printed after TestPlantedQuick's `--- PASS`, while
# TestPlantedRace runs, test2json files it under the passed TestPlantedQuick. The reader prints it,
# and no line a passed test printed before its own `--- PASS`.
run raced "$reader" --report "$fixtures/raced.jsonl" "-run=^(TestPlantedPassBeside|TestPlantedQuick|TestPlantedRace)\$" --package "$api"
judge "$([ "$(code raced)" = 1 ] && said raced "FAIL $api TestPlantedRace" && said raced 'WARNING: DATA RACE' &&
  said raced 'Write at 0x00c000 by goroutine 7:' && ! said raced 'a line TestPlantedPassBeside printed itself' && echo 0 || echo 1)" raced \
  "case 5: a race report test2json filed under a test that passed is printed, and a passed test's own line is not"

echo "database-skips-report.test.sh: case 6, -run= and -skip=" >&2
# The report -skip= passes below, read with neither: every other line of the package is named.
run unselected "$reader" --report "$fixtures/expected.jsonl" --package "$api"
judge "$([ "$(code unselected)" = 1 ] && [ "$(out unselected)" = 'database_skips=UNKNOWN' ] &&
  said unselected "EXPECTED_SKIPS names $api " && said unselected "$api ${others%%|*}" && ! said unselected "$api $expected" &&
  echo 0 || echo 1)" unselected \
  "case 6: with neither -run= nor -skip=, every line of the package is held, so a report that lacks the others is UNKNOWN, naming them"
run skip-others "$reader" --report "$fixtures/expected.jsonl" "-skip=^($others)\$" --package "$api"
judge "$([ "$(code skip-others)" = 0 ] && [ "$(out skip-others)" = 'database_skips=0' ] && echo 0 || echo 1)" skip-others \
  "case 6: -skip= holds no line whose test it names, and the report passes"
run lacking-run "$reader" --report "$fixtures/passing.jsonl" "-run=^($anchor|$expected)\$" --package "$api"
unknown lacking-run "EXPECTED_SKIPS names $api $expected, which" \
  "case 6: a line whose test -run= names and the report lacks is UNKNOWN, and it alone is named"
run lacking-skip "$reader" --report "$fixtures/passing.jsonl" "-skip=^($others)\$" --package "$api"
unknown lacking-skip "EXPECTED_SKIPS names $api $expected, which" \
  "case 6: a line whose test -skip= leaves in and the report lacks is UNKNOWN, and it alone is named"
shape=0
for pattern in '-run=^(.*)$' '-run=^(TestA)|(TestB)$' '-run=TestA' '-skip=^(.*)$'; do
  shape=$((shape + 1))
  run "shape-$shape" "$reader" --report "$fixtures/expected.jsonl" "$pattern" --package "$api"
  refused "shape-$shape" "case 6: $pattern, no list of whole test names, is refused"
done
run unicode "$reader" --report "$fixtures/expected.jsonl" "-run=^($anchor|$expected|TestÄnderungGibtEsNicht)\$" --package "$api"
judge "$([ "$(code unicode)" = 0 ] && [ "$(out unicode)" = 'database_skips=0' ] && echo 0 || echo 1)" unicode \
  "case 6: a -run= name holding a non-ASCII letter is taken, as a test group takes it"

echo "database-skips-report.test.sh: case 6b, --shard" >&2
# One shard of a go_test with shards: the binary declares the anchor and every test the package's
# EXPECTED_SKIPS lines name; this shard ran the anchor alone.
{ echo "$anchor"; table_tests; } >"$work/declared"
echo "$anchor" >"$work/shard-anchor"
run shard-other "$reader" --report "$fixtures/passing.jsonl" --shard "$work/shard-anchor" "$work/declared" --package "$api"
judge "$([ "$(code shard-other)" = 0 ] && [ "$(out shard-other)" = 'database_skips=0' ] && echo 0 || echo 1)" shard-other \
  "case 6b: --shard holds no line whose test the binary declares and another shard runs, and the report passes"
printf '%s\n' "$anchor" "$expected" >"$work/shard-both"
run shard-mine "$reader" --report "$fixtures/passing.jsonl" --shard "$work/shard-both" "$work/declared" --package "$api"
unknown shard-mine "EXPECTED_SKIPS names $api $expected, which" \
  "case 6b: a line whose test this shard runs and the report lacks is UNKNOWN, and it alone is named"
grep -vxF "$expected" "$work/declared" >"$work/declared-without"
run shard-undeclared "$reader" --report "$fixtures/passing.jsonl" --shard "$work/shard-anchor" "$work/declared-without" --package "$api"
unknown shard-undeclared "EXPECTED_SKIPS names $api $expected, which" \
  "case 6b: a line whose test the binary does not declare is held in every shard, so a deleted test's line is UNKNOWN"
run shard-unreadable "$reader" --report "$fixtures/passing.jsonl" --shard "$work/no-such-file" "$work/declared" --package "$api"
unknown shard-unreadable "cannot be read" "case 6b: a shard list that cannot be read is UNKNOWN"

echo "database-skips-report.test.sh: case 7, no go and no other mode" >&2
run no-package "$reader" --report "$fixtures/passing.jsonl"
refused no-package "case 7: a call without --package is refused"
run no-report "$reader" --package "$api"
refused no-report "case 7: a call without --report is refused"
run two-packages "$reader" --report "$fixtures/passing.jsonl" --package "$api" --package "$holdrecord"
refused two-packages "case 7: a second --package is refused"
mode=0
for removed in '--var BROKER_TEST_DATABASE_URL' --race '--timeout 1s' '--skip TestA' --count-table ./internal/dispatch/api/; do
  mode=$((mode + 1))
  # shellcheck disable=SC2086 # each removed mode is its words
  run "mode-$mode" "$reader" --report "$fixtures/passing.jsonl" --package "$api" $removed
  refused "mode-$mode" "case 7: $removed, an option of a mode the reader no longer has, is refused"
done

echo "database-skips-report.test.sh: case 8, named files and machine result" >&2
printf '%s\n' "$anchor" "$expected" >"$work/selected-tests"
printf '%s %s %s\n' "$api" "$expected" 'allowed by the tested revision' \
  "$api" TestPlantedStale 'no longer declared' >"$work/allowances"
printf '%s\n' TestPlantedStale >"$work/excluded-tests"
run selected-file "$reader" --report "$fixtures/planted.jsonl" --package "$api" \
  --selected "$work/selected-tests" --expected-skips "$work/allowances" --result "$work/selected-result.json"
judge "$([ "$(code selected-file)" = 1 ] && printed selected-file 'database_skips=1' &&
  jq -e '. == {state:"complete", rejected:["TestPlantedSkip"], failed:false}' "$work/selected-result.json" >/dev/null &&
  echo 0 || echo 1)" selected-file "case 8: selection limits allowances, not the observed skip count"
run excluded-file "$reader" --report "$fixtures/expected.jsonl" --package "$api" \
  --excluded "$work/excluded-tests" --expected-skips "$work/allowances" --result "$work/excluded-result.json"
judge "$([ "$(code excluded-file)" = 0 ] && printed excluded-file 'database_skips=0' &&
  jq -e '. == {state:"complete", rejected:[], failed:false}' "$work/excluded-result.json" >/dev/null &&
  echo 0 || echo 1)" excluded-file "case 8: exclusion leaves out the named stale allowance"
run stale-file "$reader" --report "$fixtures/expected.jsonl" --package "$api" \
  --expected-skips "$work/allowances" --result "$work/stale-result.json"
judge "$([ "$(code stale-file)" = 1 ] && printed stale-file 'database_skips=UNKNOWN' &&
  said stale-file "$api TestPlantedStale" && jq -e '.state == "error"' "$work/stale-result.json" >/dev/null &&
  echo 0 || echo 1)" stale-file "case 8: the tested revision's stale row fails without the exclusion"
run no-completed "$reader" --report "$fixtures/only-expected.jsonl" --package "$api" \
  --selected "$work/selected-tests" --expected-skips "$work/allowances" --result "$work/no-completed.json"
judge "$([ "$(code no-completed)" = 1 ] && printed no-completed 'database_skips=UNKNOWN' &&
  jq -e '. == {state:"no-completed-tests", rejected:[], failed:false}' "$work/no-completed.json" >/dev/null &&
  echo 0 || echo 1)" no-completed "case 8: a skip-only report is distinct from a stale configuration error"
run failed-machine "$reader" --report "$fixtures/failed.jsonl" --package "$api" \
  --expected-skips /dev/null --result "$work/failed-result.json"
judge "$([ "$(code failed-machine)" = 1 ] && printed failed-machine 'database_skips=0' &&
  jq -e '. == {state:"complete", rejected:[], failed:true}' "$work/failed-result.json" >/dev/null &&
  echo 0 || echo 1)" failed-machine "case 8: a completed report distinguishes a test failure from unexpected skips"

# After every run, go-calls holds the control's one call and no other: no run of the reader started
# the planted go, whatever it did with go's output. The control's line shows the file was written
# and read.
calls="$(cat "$work/go-calls" 2>&1 || true)"
verdict "$([ "$calls" = 'planted-go: go version' ] && [ "$runs" -gt 1 ] && echo 0 || echo 1)" \
  "case 7: no run of the reader started the planted go first on PATH" \
  "$((runs - 1)) runs of the reader; go-calls holds $(paste -sd '|' <<<"$calls")"

if [ "$failed" -ne 0 ]; then
  echo "database-skips-report.test.sh: failed ($failed of $((passed + failed)))"
  exit 1
fi
echo "database-skips-report.test.sh: passed"
