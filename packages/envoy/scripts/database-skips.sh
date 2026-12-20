#!/usr/bin/env bash
# packages/envoy/scripts/database-skips.sh
#
# The skip reader of the envoy module's database-backed packages. go test counts a skipped test
# as a pass and, without -v, prints nothing for it, so a package run with its database variable
# unset, or with a t.Skip left in one of its tests, reads as green. This script reads one
# package's `go test -json` report (test2json's events) and fails on any skip in it but those
# EXPECTED_SKIPS below names. It runs no go command, and writes nothing but a temporary directory
# it removes on exit.
#
#   database-skips.sh --report FILE [-run=PATTERN] [-skip=PATTERN] [--shard SHARD_TESTS DECLARED_TESTS] --package IMPORT_PATH
#
# Its callers: database-skips-check.sh, the `check` of the Go targets of the broker's packages, of
# the Dispatch API's race targets and of mergebotgithub_test, converts the target's own test.log
# with the Go SDK's test2json (//bazel/go:test2json) and runs this script over those events in the
# target's sandbox; api-no-database-skips.sh reads EXPECTED_SKIPS off this file's text.
#
# `--report FILE` is the report to read. `--package IMPORT_PATH` names its package by the import
# path the report names it with; events of any other package are not read.
# `-run=PATTERN` and `-skip=PATTERN` say which tests the run that wrote FILE took, as a Bazel
# target's -test.run and -test.skip do, each in one shape: `^(Name|Name|...)$`, each alternative a
# whole test name, as a test group lists them. Any other shape is refused rather than read, since
# this script reads the names off the pattern's own text. An EXPECTED_SKIPS line of the package
# whose test the pattern leaves out (-run does not name it, or -skip does) is not held; every
# other line of the package is, whether or not the package still has its test, so a deleted or
# renamed test's line reads UNKNOWN in the report whose pattern takes it.
# `--shard SHARD_TESTS DECLARED_TESTS` says the run was one shard of a go_test with shards
# (bazel/go/wrapper.sh --shard writes both files with the binary's own -test.list): SHARD_TESTS the
# tests the shard ran, DECLARED_TESTS every test the binary declares, one a line. An EXPECTED_SKIPS
# line whose test DECLARED_TESTS holds and SHARD_TESTS does not is another shard's, and is not held;
# a line whose test the binary does not declare is still held, so a deleted or renamed test's line
# reads UNKNOWN in every shard.
#
# It prints each skipped test of the package that EXPECTED_SKIPS does not name as
# `SKIP PACKAGE TEST`, then `database_skips=N`. A report that shows no run is no count at all: it
# prints `database_skips=UNKNOWN` and names what it could not read, rather than a zero. That is a
# report that is missing, empty or not a test2json stream, or that holds no test of the package
# that passed or failed (its tests all skipped, or its TestMain returned before it ran them); and
# an EXPECTED_SKIPS line the report must hold and does not, since that line then excuses nothing
# it can name. It exits 0 only when the package shows tests run, none of them skipped but those
# EXPECTED_SKIPS names and none failed; 1 otherwise, a usage error among them.
# On a failure it prints, on stderr, each failed test, each test a failed package never finished,
# the failed package's output (a failed test's own lines, a timed-out binary's goroutine dump, a
# data race, and any line test2json files under a test after that test's own `--- PASS` or
# `--- SKIP`) and the build output. Each of those is read per run of a test, so a test a binary
# runs twice under one name - with -count, or a TestMain that calls m.Run twice - that fails in
# one run and passes in the other still has its failure's lines printed.
set -euo pipefail
# sort and comm compare the test lists under one collation, whatever the caller's locale.
export LC_ALL=C

# EXPECTED_SKIPS: PACKAGE TEST REASON, one per line: a test that skips in every run that sets the
# database variables, and why. A skip of a test it names is not counted; a line of the report's
# package names a test the report must hold, unless -run= or -skip= leave it out, and a line with
# no reason is refused when the script starts. A test that skips on some servers only is not here:
# its skip is counted where CI's server runs it (TestAdvancesListEachPriorityOnceHoweverTheDatabaseCollatesTheIDs
# needs a PostgreSQL built with ICU, which CI's image is).
EXPECTED_SKIPS='github.com/sjawhar/envoy/cmd/cipherd TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer needs BROKER_TEST_RELEASED_CLIENT, a release build-released-scalar-client.sh writes, which no CI target builds
github.com/sjawhar/envoy/cmd/cipherd TestThePreviousScalarProducerResponse needs BROKER_TEST_RELEASED_CLIENT and the broker that script builds with --with-broker, as the verifier row does
github.com/sjawhar/envoy/internal/cipher/natscallout TestHelperProcessStormHub is a subprocess helper, which the restart storm starts with TESTNATS_HUB_PROCESS_DIR set
github.com/sjawhar/envoy/internal/cipher/natscallout TestHelperProcessStormService is a subprocess helper, which the restart storm starts with NATSCALLOUT_STORM_SERVICE_DIR set
github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub TestExecutedTargetsReadsTheRecordedStagingDrill needs testdata/drill, a recorded staging drill the repository does not hold yet
github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub TestFailedTargetsReadsTheRecordedStagingDrill needs testdata/drill, as the executed-targets row does
github.com/sjawhar/envoy/internal/cipher/proxyrules FuzzAirlock needs AIRLOCK_MODEL, a built Lean model of the airlock, which the formal-models job builds and runs it with
github.com/sjawhar/envoy/internal/cipher/proxyrules TestModelAgreesOnHostShapes needs AIRLOCK_MODEL, as FuzzAirlock does
github.com/sjawhar/envoy/internal/cipher/proxyrules TestTheModelRefusesAHostlessEntry needs AIRLOCK_MODEL, as FuzzAirlock does
github.com/sjawhar/envoy/internal/dispatch/api TestDismissedScaleHoldsTheInboxsReads is a measurement, run only with LEGION_SCALE_TEST=1
github.com/sjawhar/envoy/internal/dispatch/api TestAnIssuesLegionLiveViewOnTheClock is a service level only the timing lane reads (benchtime.TimedRow, DISPATCH_BENCH_TIMING), which CI leaves unset
github.com/sjawhar/envoy/internal/dispatch/api TestNearCopyRefusalReplay needs DISPATCH_NEARCOPY_CORPUS, a corpus scripts/near-copy-replay.sh writes
github.com/sjawhar/envoy/internal/dispatch/api TestRelatedRecallOnDuplicates needs DISPATCH_RECALL_CORPUS, a corpus scripts/related-recall.sh writes
github.com/sjawhar/envoy/internal/dispatch/api TestRelatedCheckLatencyOnRecallCorpus needs DISPATCH_RECALL_CORPUS and DISPATCH_RECALL_LATENCY_ISSUE
github.com/sjawhar/envoy/internal/dispatch/api TestSearchLatencyOnCorpus needs DISPATCH_BENCH_DATABASE_URL, a restored corpus copy
github.com/sjawhar/envoy/internal/dispatch/api TestAsOfCostOnACorpusCopy is a measurement on a copy of the production event log that DISPATCH_ASOF_CORPUS_URL names (as_of_cost_test.go says how to make one), which CI leaves unset
github.com/sjawhar/envoy/internal/dispatch/api TestAsOfMeaningCostOnASyntheticCorpus is a measurement on a synthetic corpus at the counts of production in the database DISPATCH_ASOF_SYNTHETIC_URL names (as_of_meaning_cost_test.go says how to run it), which CI leaves unset
github.com/sjawhar/envoy/internal/dispatch/api TestExpertPressRoutesOnSeededCorpus is a measurement on a disposable clone of the expert-press seed that DISPATCH_EXPERT_PRESS_DATABASE_URL names (docs/site/src/content/docs/dispatch/server/large-test-database.md, Expert press corpus, says how to run it), which CI leaves unset
github.com/sjawhar/envoy/internal/dispatch/api TestWriteTheListCorpusForABrowser needs DISPATCH_LIST_CORPUS_URL, an empty database to keep the browser list corpus in (priority_list_corpus_browser_test.go says how to run it), which CI leaves unset
github.com/sjawhar/envoy/internal/dispatch/api TestThreadPagesHoldTheirBoundOnTheLargestIssues is a measurement on a database DISPATCH_BENCH_DATABASE_URL names, which CI leaves unset
github.com/sjawhar/envoy/internal/dispatch/api TestStatementTimings is a measurement on the seeded database DISPATCH_BENCH_DATABASE_URL names (benchtime.Open), which CI leaves unset
github.com/sjawhar/envoy/internal/dispatch/api TestRelatedTermsRefreshTiming is a measurement on that same seeded database (benchtime.Open), run only with DISPATCH_BENCH_TIMING=1 on a quiet machine
github.com/sjawhar/envoy/internal/dispatch/api TestPrioritiesReadTimeOnTheClock is a service level only the timing lane reads (benchtime.Timing, DISPATCH_BENCH_TIMING), which CI leaves unset
github.com/sjawhar/envoy/internal/dispatch/api TestSearchAnswersWithinASecondWhileEmbedqueueIsThrottled is a service level only the timing lane reads (benchtime.TimedRow, DISPATCH_BENCH_TIMING), which CI leaves unset
github.com/sjawhar/envoy/internal/dispatch/api TestAProjectScopedSearchBehindALockedProgressRowAnswersInsideItsLockBound is a service level only the timing lane reads (benchtime.TimedRow, DISPATCH_BENCH_TIMING), which CI leaves unset
github.com/sjawhar/envoy/internal/dispatch/api TestWriteAdviceOnALongIssueHistoryAnswersUnderTwoSeconds is a service level only the timing lane reads (benchtime.Timing, DISPATCH_BENCH_TIMING), which CI leaves unset
github.com/sjawhar/envoy/internal/dispatch/api TestSearchReadSplitScript writes the psql scripts of the search read split, run only with DISPATCH_SEARCH_SPLIT_OUT (scripts/README.md, the search split section)
github.com/sjawhar/envoy/internal/dispatch/api TestSearchReadSplitReport reads the plans the psql run of that split wrote, run only with DISPATCH_SEARCH_SPLIT_IN
github.com/sjawhar/envoy/internal/dispatch/api TestCaptureSearchTaskOriginBaseline writes the search task-origin baselines on the pinned main, run only with DISPATCH_SEARCH_ORIGINS_CAPTURE (testdata/search_task_origins/README.md)
github.com/sjawhar/envoy/internal/dispatch/api TestCountedWorkOfOneWalkOfTheList is a subprocess helper, which the walks of the list of terms start in their counted test binary with DISPATCH_COUNTED_WALK set
github.com/sjawhar/envoy/internal/dispatch/api TestAnAppendWaitsAtMostOneFillBatchWithThePairStored is a measurement of minutes, run only with DISPATCH_APPEND_COST=1, which CI leaves unset (api_norace_test reads this line; api_test skips the test, which its race binary does not compile)
github.com/sjawhar/envoy/internal/dispatch/api TestTheLegionReadMatchesACapturedDaemonState needs LEGION_STATE_CAPTURE, a capture of GET /legion/v1/state from a Legion daemon, which CI does not have'

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

report=""

# by_run is the report's events in order, each event of a test given `_run`: its package, its name
# and which run of it this is. A test binary can run a test more than once under one name (-count,
# or a TestMain that calls m.Run twice, as internal/cipher/proxy's does, once per protocol),
# and test2json reports every run under that one name, so what a run did is read by that key and
# not by the name: read by the name, a test that failed in one run and passed in the other counted
# as passed, and the failure's own lines were left out.
# shellcheck disable=SC2016 # $e is jq's variable, not the shell's
by_run='def by_run: foreach .[] as $e ({};
  if $e.Test != null and $e.Action == "run" then .["\($e.Package) \($e.Test)"] += 1 else . end;
  if $e.Test == null then $e else $e + {_run: "\($e.Package) \($e.Test) \(.["\($e.Package) \($e.Test)"] // 0)"} end);'

# failures prints, on stderr, what a failed run left in the report: each failed test, each run of a
# test a failed package started and never ended (the one a timed-out binary was running), every
# output line of a failed package but those of the runs of its tests that passed or skipped, every
# line filed under a run of a test after that run's own `--- PASS` or `--- SKIP` line, and every
# line from the package's first `panic: ` on (so the goroutine dump of a timeout, a data race and
# the package's own FAIL line), and the build output.
failures() {
  jq -rs "$by_run"' [by_run] as $events
    | (reduce ($events[] | select(.Test != null and (.Action == "pass" or .Action == "fail" or .Action == "skip"))) as $e ({}; .[$e._run] = true)) as $ended
    | (reduce ($events[] | select(.Action == "fail" and .Test == null)) as $e ({}; .[$e.Package] = true)) as $failed
    | $events[] | select(.Test != null)
    | if .Action == "fail" then "FAIL \(.Package) \(.Test)"
      elif .Action == "run" and $failed[.Package] and ($ended[._run] | not) then "UNFINISHED \(.Package) \(.Test)"
      else empty end' "$report" >&2 || true
  # test2json files each output line under the test whose framing line came last. A test's own
  # output comes before its `--- PASS` or `--- SKIP` line, so a line filed under it after that line
  # is another's: a data race report after a subtest passed, or a panic after a parallel test
  # passed. Those lines are printed, as is every line of a failed package from its first `panic: `
  # on, whatever test they are filed under.
  jq -rsj "$by_run"' [by_run] as $events
    | (reduce ($events[] | select(.Test != null and (.Action == "pass" or .Action == "skip"))) as $e ({}; .[$e._run] = true)) as $passed
    | (reduce ($events[] | select(.Action == "fail" and .Test == null)) as $e ({}; .[$e.Package] = true)) as $failed
    | foreach ($events[] | select(.Action == "output" and $failed[.Package // ""])) as $e
        ({panicked: {}, ended: {}, show: false};
         ($e.Output | startswith("panic: ")) as $panic
         | .show = ($panic or .panicked[$e.Package] == true or ($e._run != null and .ended[$e._run] == true))
         | if $panic then .panicked[$e.Package] = true else . end
         | if $e._run != null and ($e.Output | test("^\\s*--- (PASS|SKIP): ")) then .ended[$e._run] = true else . end;
         [.show, $e])
    | .[0] as $misfiled | .[1]
    | select($misfiled or .Test == null or ($passed[._run] | not))
    | .Output' "$report" >&2 || true
  jq -rj 'select(.Action == "build-output") | .Output' "$report" >&2 || true
}

unknown() {
  echo "database_skips=UNKNOWN"
  echo "database-skips.sh: $1, so no skip was counted" >&2
  exit 1
}

usage() {
  echo "database-skips.sh: $1 (usage: database-skips.sh --report FILE [-run=PATTERN] [-skip=PATTERN] [--shard SHARD_TESTS DECLARED_TESTS] --package IMPORT_PATH)" >&2
  exit 1
}

while IFS= read -r line; do
  [ -n "$line" ] || continue
  read -r _ _ reason <<<"$line"
  [ -n "$reason" ] || unknown "EXPECTED_SKIPS line \"$line\" gives no reason it skips"
done <<<"$EXPECTED_SKIPS"

# test_names FLAG PATTERN FILE: the names of PATTERN, which must be an anchored alternation of
# whole test names, ^(Name|Name|...)$, one a line into FILE, sorted; any other shape is refused,
# naming FLAG. Each alternative a whole test name, by the rule the test groups write them under:
# Test, Fuzz or Example, then no whitespace and no regex metacharacter. `^(.*)$` or `^(A)|(B)$` is
# no list of names, and a list this script read off it would not be what go test runs; a name
# holding a non-ASCII letter is one (its bytes are none of those under LC_ALL=C), as a test group
# lists it.
test_names() {
  local flag="$1" pattern="$2" file="$3" inner name
  local test_name='^(Test|Fuzz|Example)[^][:space:].*+?(){}|^$\\[]*$'
  case "$pattern" in
    '^('*')$') ;;
    *) usage "$flag takes an anchored alternation of test names, ^(Name|Name|...)\$, not \"$pattern\"" ;;
  esac
  inner="${pattern#^(}"
  inner="${inner%)$}"
  [ -n "$inner" ] || usage "$flag names no test"
  printf '%s\n' "${inner//|/$'\n'}" | sort -u >"$file"
  while IFS= read -r name; do
    [[ "$name" =~ $test_name ]] ||
      usage "$flag takes whole test names, ^(Name|Name|...)\$, and \"$name\" is none"
  done <"$file"
}

selected=""
left_out=""
package=""
shard_tests=""
declared_tests=""
while [ $# -gt 0 ]; do
  case "$1" in
    --report)
      [ -n "${2:-}" ] || usage "--report needs the go test -json report to read"
      report="$2"
      shift 2
      ;;
    -run=*)
      test_names -run "${1#-run=}" "$work/selected"
      selected=yes
      shift
      ;;
    -skip=*)
      test_names -skip "${1#-skip=}" "$work/left-out"
      left_out=yes
      shift
      ;;
    --shard)
      [ -n "${2:-}" ] && [ -n "${3:-}" ] || usage "--shard needs the file of the shard's tests and the file of every test the binary declares"
      shard_tests="$2"
      declared_tests="$3"
      shift 3
      ;;
    --package)
      [[ "${2:-}" =~ ^[A-Za-z0-9._~-]+(/[A-Za-z0-9._~-]+)*$ ]] || usage "--package needs an import path, not \"${2:-}\""
      [ -z "$package" ] || usage "--package names the report's one package, so it is given once"
      package="$2"
      shift 2
      ;;
    *) usage "unknown argument $1" ;;
  esac
done
[ -n "$report" ] || usage "--report names the report to read, and is required"
[ -n "$package" ] || usage "--package names the report's package, and is required"

[ -e "$report" ] || unknown "the report $report does not exist"
[ -s "$report" ] || unknown "the report $report is empty"
# One line per test or package that ended: `ACTION PACKAGE TEST`, or `ACTION PACKAGE` for the
# package's own result.
jq -r --arg pkg "$package" 'select(.Package == $pkg and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | "\(.Action) \(.Package) \(.Test // "")"' "$report" >"$work/ended" 2>"$work/jq" ||
  unknown "the report $report is not a go test -json stream ($(head -c 200 "$work/jq"))"

# A test that passed or failed is the evidence the package's tests ran: a skip is what this script
# counts, so a package whose tests all skipped shows none ran, and so does a package whose TestMain
# returned before it ran them, which passes with no test.
awk 'NF == 3 && $1 != "skip"' "$work/ended" >"$work/evidenced"
[ -s "$work/evidenced" ] || unknown "the report $report holds no test of $package that passed or failed"

awk 'NF == 3 && $1 == "skip" { print $3 }' "$work/ended" | sort -u >"$work/skipped"
awk 'NF == 3 { print $3 }' "$work/ended" | sort -u >"$work/held"
printf '%s\n' "$EXPECTED_SKIPS" | awk -v pkg="$package" '$1 == pkg { print $2 }' | sort -u >"$work/expected"
# -run= and -skip= (the header).
if [ -n "$selected" ]; then
  awk 'FILENAME == ARGV[1] { selected[$0]; next } ($0 in selected)' "$work/selected" "$work/expected" >"$work/expected.run"
  mv "$work/expected.run" "$work/expected"
fi
if [ -n "$left_out" ]; then
  awk 'FILENAME == ARGV[1] { left[$0]; next } !($0 in left)' "$work/left-out" "$work/expected" >"$work/expected.run"
  mv "$work/expected.run" "$work/expected"
fi
# --shard (the header): a line whose test the binary declares and this shard does not run is
# another shard's, so this report need not hold it.
if [ -n "$shard_tests" ]; then
  [ -r "$shard_tests" ] && [ -r "$declared_tests" ] || unknown "the shard's lists $shard_tests and $declared_tests cannot be read"
  sort -u "$shard_tests" >"$work/shard"
  sort -u "$declared_tests" >"$work/declared"
  [ -s "$work/declared" ] || unknown "the binary declares no test ($declared_tests is empty)"
  awk 'FILENAME == ARGV[1] { mine[$0]; next } FILENAME == ARGV[2] { declared[$0]; next } ($0 in mine) || !($0 in declared)' \
    "$work/shard" "$work/declared" "$work/expected" >"$work/expected.run"
  mv "$work/expected.run" "$work/expected"
fi
comm -23 "$work/expected" "$work/held" >"$work/stale"
[ ! -s "$work/stale" ] ||
  unknown "EXPECTED_SKIPS names $(awk -v pkg="$package" '{ print pkg, $0 }' "$work/stale" | paste -sd ',' | sed 's/,/, /g'), which the report $report does not hold"

comm -23 "$work/skipped" "$work/expected" >"$work/counted"
awk -v pkg="$package" '{ print "SKIP", pkg, $0 }' "$work/counted"
database_skips="$(wc -l <"$work/counted")"
echo "database_skips=$database_skips"
status=0
[ "$database_skips" -eq 0 ] || status=1

# A failed test or package fails the count too.
awk '$1 == "fail"' "$work/ended" >"$work/failed"
if [ -s "$work/failed" ]; then
  status=1
  failures
fi
exit "$status"
