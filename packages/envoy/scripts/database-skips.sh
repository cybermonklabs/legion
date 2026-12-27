#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C

EXPECTED_SKIPS='["github.com/sjawhar/envoy/cmd/cipherd", "TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer", "needs BROKER_TEST_RELEASED_CLIENT, a release build-released-scalar-client.sh writes, which no CI target builds"]
["github.com/sjawhar/envoy/cmd/cipherd", "TestThePreviousScalarProducerResponse", "needs BROKER_TEST_RELEASED_CLIENT and the broker that script builds with --with-broker, as the verifier row does"]
["github.com/sjawhar/envoy/internal/cipher/natscallout", "TestHelperProcessStormService", "is a subprocess helper, which the restart storm starts with NATSCALLOUT_STORM_SERVICE_DIR set"]
["github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub", "TestFailedTargetsReadsTheRecordedStagingDrill", "needs testdata/drill, a recorded staging drill the repository does not hold yet"]
["github.com/sjawhar/envoy/internal/cipher/proxyrules", "FuzzAirlock", "needs AIRLOCK_MODEL, a built Lean model of the airlock, which the formal-models job builds and runs it with"]
["github.com/sjawhar/envoy/internal/cipher/proxyrules", "TestModelAgreesOnHostShapes", "needs AIRLOCK_MODEL, as FuzzAirlock does"]
["github.com/sjawhar/envoy/internal/cipher/proxyrules", "TestTheModelRefusesAHostlessEntry", "needs AIRLOCK_MODEL, as FuzzAirlock does"]
["github.com/sjawhar/envoy/internal/dispatch/api", "TestPrioritiesReadTimeOnTheClock", "is a service level only the timing lane reads (benchtime.Timing, DISPATCH_BENCH_TIMING), which CI leaves unset"]
["github.com/sjawhar/envoy/internal/dispatch/api", "TestSearchAnswersWithinASecondWhileEmbedqueueIsThrottled", "is a service level only the timing lane reads (benchtime.TimedRow, DISPATCH_BENCH_TIMING), which CI leaves unset"]
["github.com/sjawhar/envoy/internal/dispatch/api", "TestAProjectScopedSearchBehindALockedProgressRowAnswersInsideItsLockBound", "is a service level only the timing lane reads (benchtime.TimedRow, DISPATCH_BENCH_TIMING), which CI leaves unset"]
["github.com/sjawhar/envoy/internal/dispatch/api", "TestWriteAdviceOnALongIssueHistoryAnswersUnderTwoSeconds", "is a service level only the timing lane reads (benchtime.Timing, DISPATCH_BENCH_TIMING), which CI leaves unset"]
["github.com/sjawhar/envoy/internal/dispatch/api", "TestCountedWorkOfOneWalkOfTheList", "is a subprocess helper, which the walks of the list of terms start in their counted test binary with DISPATCH_COUNTED_WALK set"]
["github.com/sjawhar/envoy/internal/dispatch/api", "TestAnAppendWaitsAtMostOneFillBatchWithThePairStored", "is a measurement of minutes, run only with DISPATCH_APPEND_COST=1, which CI leaves unset (api_norace_test reads this line; api_test skips the test, which its race binary does not compile)"]
["github.com/sjawhar/envoy/internal/dispatch/api", "TestRecordTheResultsCIParityURLs", "records the ci.url values of testdata/results_ci_parity.json, run only with DISPATCH_RECORD_GOLDENS=1 at ciParityURLBase, which CI leaves unset"]
["github.com/sjawhar/envoy/internal/dispatch/api", "TestSearchReadsOnCorpus", "is a restored-corpus buffer-read comparison run by scripts/search-reads-compare.sh with DISPATCH_BENCH_DATABASE_URL, which CI leaves unset"]
["packages/envoy-client", "[\"packages/envoy-client/test/dispatch-stack-ready.test.ts\",\"the Dispatch stack\u0027s start\",\"the CI results stack\u0027s inner Dispatch start writes its failure through the caller\u0027s reporter\"]", "needs LEGION_E2E_DISPATCH_STACK=1, which //packages/envoy-client:bun_test_dispatch_stack_ready sets"]
["packages/envoy-client", "[\"packages/envoy-client/test/dispatch-stack-ready.test.ts\",\"the Dispatch stack\u0027s start\",\"waits for its server to answer until the row\u0027s guard, then fails naming it with its log\u0027s tail\"]", "needs LEGION_E2E_DISPATCH_STACK=1, which //packages/envoy-client:bun_test_dispatch_stack_ready sets"]
["packages/envoy-client", "[\"packages/envoy-client/src/__tests__/nats-credential.test.ts\",\"a session\u0027s connection to a hub behind the auth service\",\"NATS_AUTH=broker against a hub with no auth service fails naming it\"]", "needs LEGION_E2E_ENVOY_STACK=1, which //packages/envoy-client:bun_test_nats_credential sets"]
["packages/envoy-client", "[\"packages/envoy-client/src/__tests__/nats-credential.test.ts\",\"a session\u0027s connection to a hub behind the auth service\",\"a session switch subscribes the new session only once the connection is admitted as it\"]", "needs LEGION_E2E_ENVOY_STACK=1, which //packages/envoy-client:bun_test_nats_credential sets"]
["packages/envoy-client", "[\"packages/envoy-client/src/__tests__/nats-credential.test.ts\",\"a session\u0027s connection to a hub behind the auth service\",\"a token revoked before it lapses is dropped at the second refusal, and the connection comes back\"]", "needs LEGION_E2E_ENVOY_STACK=1, which //packages/envoy-client:bun_test_nats_credential sets"]
["packages/envoy-client", "[\"packages/envoy-client/src/__tests__/nats-credential.test.ts\",\"a session\u0027s connection to a hub behind the auth service\",\"reconnects after two refusals once a token is live again\"]", "needs LEGION_E2E_ENVOY_STACK=1, which //packages/envoy-client:bun_test_nats_credential_expiry sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestABuildAtOwnerLockProtocolZeroIsRefusedAtItsPublish", "needs DISPATCH_FIRST_ROLLOUT_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestABuildAtOwnerLockProtocolZeroIsRefusedAtItsRegistration", "needs DISPATCH_FIRST_ROLLOUT_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestAProtocolZeroProcessLiveBeforeTheMigrationHoldsOffThisBuild", "needs DISPATCH_FIRST_ROLLOUT_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestAnAskAnOlderBuildWritesAfterTheFirstReadyIsStatedByTheCandidatesTick", "needs DISPATCH_ROLLBACK_FLOOR_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestAnOlderBuildGivenTheStepSettingBootsAsItDidBefore", "needs DISPATCH_ROLLBACK_FLOOR_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestIncludeParentPatchAcrossTwoBuilds", "needs DISPATCH_INCLUDE_PARENT_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestKeyedWriteRepresentationsSurviveTwoBuildsAndRollback", "needs DISPATCH_RETRY_ROLLBACK_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe/rollback-floor", "needs DISPATCH_ROLLBACK_FLOOR_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestTheFirstCandidateIsReadyThoughAnOlderBuildWroteAnAskAfterTheStep", "needs DISPATCH_ROLLBACK_FLOOR_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated/rollback-floor", "needs DISPATCH_ROLLBACK_FLOOR_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestTheRankFirstReleaseLiveBesideThisBuildFinishesItsMoveAndThisBuildsEqualMoveIsRefused", "needs DISPATCH_RANK_FIRST_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestTheRankFirstReleaseServingWithALapsedRowFinishesItsMoveAndTheEqualMoveThenFinishes", "needs DISPATCH_RANK_FIRST_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestTheRankFirstReleaseStartedDuringAnEqualMoveFinishesItsMoveAndTheRetryIsRefused", "needs DISPATCH_RANK_FIRST_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["github.com/sjawhar/envoy/cmd/dispatch", "TestTwoEqualMovesOfThisBuildWhoseRunsCrossTwoProjectsBothFinish", "needs DISPATCH_RANK_FIRST_BUILD, which //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test sets"]
["packages/pi-envoy", "[\"packages/pi-envoy/extensions/envoy.test.ts\",\"against a real natsd and Envoy listener\",\"a session whose NATS path freezes subscribes its relay subject again on the new connection within 60 s, registers a new epoch, and shows each message once\"]", "needs LEGION_E2E_ENVOY_STACK=1, which //packages/pi-envoy:bun_test_stall sets"]
["packages/dispatch", "[chromium] a document holding newer content shows that state and no replace drop zone", "needs this tree\u0027s build as Dispatch B, which //packages/dispatch:e2e_multiprocess_dashboard_16 runs"]'

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

report=""
result_file=""
expected_file=""

# shellcheck disable=SC2016 # $e is jq's variable, not the shell's
by_run='def by_run: foreach .[] as $e ({};
  if $e.Test != null and $e.Action == "run" then .["\($e.Package) \($e.Test)"] += 1 else . end;
  if $e.Test == null then $e else $e + {_run: "\($e.Package) \($e.Test) \(.["\($e.Package) \($e.Test)"] // 0)"} end);'

failures() {
  jq -rs "$by_run"' [by_run] as $events
    | (reduce ($events[] | select(.Test != null and (.Action == "pass" or .Action == "fail" or .Action == "skip"))) as $e ({}; .[$e._run] = true)) as $ended
    | (reduce ($events[] | select(.Action == "fail" and .Test == null)) as $e ({}; .[$e.Package] = true)) as $failed
    | $events[] | select(.Test != null)
    | if .Action == "fail" then "FAIL \(.Package) \(.Test)"
      elif .Action == "run" and $failed[.Package] and ($ended[._run] | not) then "UNFINISHED \(.Package) \(.Test)"
      else empty end' "$report" >&2 || true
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

write_result() {
  [ -n "$result_file" ] || return 0
  jq -n --arg state "$1" --rawfile rejected "${2:-/dev/null}" --argjson failed "${3:-false}" \
    '{state:$state, rejected:($rejected | split("\n") | map(select(length > 0))), failed:$failed}' >"$result_file"
}

usage() {
  echo "database-skips.sh: $1 (usage: database-skips.sh --report FILE --package IMPORT_PATH [-run=PATTERN] [-skip=PATTERN] [--shard SHARD_TESTS DECLARED_TESTS] [--selected FILE] [--excluded FILE] [--expected-skips FILE] [--result FILE])" >&2
  exit 1
}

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
    --selected|--excluded)
      [ -n "${2:-}" ] && [ -s "$2" ] || usage "$1 needs a nonempty file of test names"
      if [ "$1" = --selected ]; then
        sort -u "$2" >"$work/selected"
        selected=yes
      else
        sort -u "$2" >"$work/left-out"
        left_out=yes
      fi
      shift 2
      ;;
    --expected-skips)
      [ -n "${2:-}" ] && [ -r "$2" ] || usage "--expected-skips needs a readable file"
      expected_file="$2"
      shift 2
      ;;
    --result)
      [ -n "${2:-}" ] || usage "--result needs a file path"
      result_file="$2"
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

write_result error
if [ -n "$expected_file" ]; then
  EXPECTED_SKIPS=$(cat "$expected_file")
fi
unread=$(jq -Rr 'select(. != "") | . as $line | (try fromjson catch null)
  | select((type == "array" and length == 3 and all(.[]; type == "string" and . != "")) | not) | $line' <<<"$EXPECTED_SKIPS")
[ -z "$unread" ] || unknown "EXPECTED_SKIPS holds a line that is not a JSON array of an import path, a test name and a reason: $unread"

[ -e "$report" ] || unknown "the report $report does not exist"
[ -s "$report" ] || unknown "the report $report is empty"
jq -r --arg pkg "$package" 'select(.Package == $pkg and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | "\(.Action) \(.Package) \(.Test // "")"' "$report" >"$work/ended" 2>"$work/jq" ||
  unknown "the report $report is not a go test -json stream ($(head -c 200 "$work/jq"))"

awk 'NF == 3 && $1 != "skip"' "$work/ended" >"$work/evidenced"
if [ ! -s "$work/evidenced" ]; then
  write_result no-completed-tests
  unknown "the report $report holds no test of $package that passed or failed"
fi

awk 'NF == 3 && $1 == "skip" { print $3 }' "$work/ended" | sort -u >"$work/skipped"
awk 'NF == 3 { print $3 }' "$work/ended" | sort -u >"$work/held"
jq -Rr --arg pkg "$package" 'select(. != "") | fromjson | select(.[0] == $pkg) | .[1] | gsub("\n"; "\\n")' \
  <<<"$EXPECTED_SKIPS" | sort -u >"$work/expected"
if [ -n "$selected" ]; then
  awk 'FILENAME == ARGV[1] { selected[$0]; next } ($0 in selected)' "$work/selected" "$work/expected" >"$work/expected.run"
  mv "$work/expected.run" "$work/expected"
fi
if [ -n "$left_out" ]; then
  awk 'FILENAME == ARGV[1] { left[$0]; next } !($0 in left)' "$work/left-out" "$work/expected" >"$work/expected.run"
  mv "$work/expected.run" "$work/expected"
fi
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

awk '$1 == "fail"' "$work/ended" >"$work/failed"
test_failed=false
if [ -s "$work/failed" ]; then
  status=1
  test_failed=true
  failures
fi
write_result complete "$work/counted" "$test_failed"
exit "$status"
