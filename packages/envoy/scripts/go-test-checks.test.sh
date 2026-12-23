#!/usr/bin/env bash
# packages/envoy/scripts/go-test-checks.test.sh
#
# The three checks of Go targets that convert a test's log to test2json events
# (database-skips-check.sh, backend-count-check.sh and require-one-go-test-pass.sh), each run as
# bazel/go/wrapper.sh runs a check: over a recorded test.log, with the target's arguments, and with
# TEST_SRCDIR a runfiles tree whose _main is this harness's tree. Under Bazel that tree holds the
# runfiles of the three checks' targets, which this harness's target holds in its data, and so
# //bazel/go:test2json: a check whose target lost it from its data fails here.
#
# The logs in fixtures/check-logs/ are the output of one planted test binary that ran with
# -test.v=test2json, as rules_go's wrapper runs a Go test under --config=ci (GO_TEST_WRAP_TESTV=1).
# Each was recorded as `go test -c` of the planted package, then
# `<binary> -test.v=test2json -test.run <the case's pattern> >LOG 2>&1`, wrapper.sh's inner.log
# (.txt, as the repository ignores *.log):
#   database-skips-expected.txt  TestTheDeploymentsRelatedCheckAllowanceIsTheDocumentedBound
#                                passed and TestCountedWorkOfOneWalkOfTheList, an expected skip, skipped;
#   database-skips-planted.txt   the same, and TestPlantedSkip skipped;
#   backend-count-every-store.txt  TestPlantedStoreForm passed on aws, gcp, memory and onepassword;
#   backend-count-no-memory.txt  the same, with its memory subtest skipped;
#   one-test-passed.txt          TestPlantedOne passed; one-test-skipped.txt, it skipped.
#
#   1. database-skips-check.sh: the expected skip passes, printing the target and
#      database_skips=0; the planted skip fails, printing `SKIP <package> TestPlantedSkip`;
#      without GO_TEST_WRAP_TESTV=1 it exits 2 in CI and 0 elsewhere; a target outside
#      packages/envoy exits 2;
#   2. backend-count-check.sh: a test that passed on every store passes; one whose memory row
#      skipped fails, reading memory=0;
#   3. require-one-go-test-pass.sh: the one test passed alone passes and writes its events to
#      go-test-events.jsonl; skipped, it fails;
#   4. each check converts with the test2json its runfiles hold and runs no go: in a runfiles tree
#      without test2json each exits 2, naming it, and a go first on PATH that records each call is
#      never run.
#
# It prints a PASS: or FAIL: line per case, then `go-test-checks.test.sh: passed` or
# `go-test-checks.test.sh: failed (<n> of <m>)`, and exits 0 or 1. Needs bash, jq and coreutils.
#
# Usage: packages/envoy/scripts/go-test-checks.test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../../.." && pwd)"
logs="$here/fixtures/check-logs"
api=github.com/sjawhar/envoy/internal/dispatch/api
anchor=TestTheDeploymentsRelatedCheckAllowanceIsTheDocumentedBound
expected=TestCountedWorkOfOneWalkOfTheList

work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/go-test-checks.XXXXXX")"
trap 'rm -rf "$work"' EXIT

if ! grep -qE "^(EXPECTED_SKIPS=')?$api $expected " "$here/database-skips.sh"; then
  echo "go-test-checks.test.sh: EXPECTED_SKIPS in $here/database-skips.sh names no $api $expected, which database-skips-expected.txt holds as the expected skip" >&2
  echo "go-test-checks.test.sh: failed (UNKNOWN: the expected-skip table)"
  exit 1
fi

# The runfiles trees the checks read: this tree, and one without test2json (or anything else).
mkdir -p "$work/runfiles" "$work/bare/_main"
ln -s "$root" "$work/runfiles/_main"
# The store registry backend-count.sh reads (BACKEND_COUNT_REGISTRY): the four stores the planted
# test has a subtest of, so a store the broker adds later changes nothing here.
mkdir -p "$work/registry"
for store in aws gcp memory onepassword; do
  : >"$work/registry/$store.go"
done

passed=0
failed=0
runs=0

# A go first on PATH that writes each call to go-calls and fails. Its own control: a command that
# runs go runs it, and leaves one line.
mkdir -p "$work/bin"
# shellcheck disable=SC2016 # $RUN_NAME and $* are the stub's, expanded when it runs
printf '#!/bin/sh\necho "$RUN_NAME: go $*" >>"%s"\nexit 3\n' "$work/go-calls" >"$work/bin/go"
chmod +x "$work/bin/go"
PATH="$work/bin:$PATH"
export PATH

# run NAME TARGET [VARIABLE=VALUE...] -- CHECK LOG ARGUMENT...: runs CHECK over LOG as wrapper.sh
# does, for the target TARGET, with this tree as its runfiles unless a VARIABLE says otherwise,
# keeping its stdout, stderr and exit by NAME.
run() {
  local name="$1" target="$2" code=0 settings=()
  shift 2
  while [ "$1" != -- ]; do
    settings+=("$1")
    shift
  done
  shift
  mkdir -p "$work/$name.outputs"
  env CI= GO_TEST_WRAP_TESTV=1 RUN_NAME="$name" TEST_SRCDIR="$work/runfiles" TEST_TARGET="$target" \
    TEST_TMPDIR="$work" TEST_UNDECLARED_OUTPUTS_DIR="$work/$name.outputs" BACKEND_COUNT_REGISTRY="$work/registry" \
    "${settings[@]}" bash "$here/$1" "${@:2}" >"$work/$name.out" 2>"$work/$name.err" || code=$?
  echo "$code" >"$work/$name.exit"
  runs=$((runs + 1))
}
code() { cat "$work/$1.exit"; }
# printed NAME LINE: whether NAME's stdout holds LINE as a whole line.
printed() { grep -qxF -- "$2" "$work/$1.out"; }
# said NAME TEXT: whether NAME's stdout or stderr holds TEXT.
said() { grep -qF -- "$2" "$work/$1.out" "$work/$1.err"; }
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
# no_test2json NAME CASE: the run exited 2, naming the test2json its runfiles lack.
no_test2json() {
  judge "$([ "$(code "$1")" = 2 ] && said "$1" "no test2json at $work/bare/_main/bazel/go/test2json" && echo 0 || echo 1)" "$1" "$2"
}

run_code=0
RUN_NAME=planted-go go version >/dev/null 2>&1 || run_code=$?
verdict "$([ "$run_code" = 3 ] && [ "$(cat "$work/go-calls")" = 'planted-go: go version' ] && echo 0 || echo 1)" \
  "control: the go a command finds on PATH is the planted one, which records its call and fails" "exit $run_code"

echo "go-test-checks.test.sh: case 1, database-skips-check.sh" >&2
api_target=//packages/envoy/internal/dispatch/api:api_test
run skips-expected "$api_target" -- database-skips-check.sh "$logs/database-skips-expected.txt" \
  -test.paniconexit0 -test.run "^($anchor|$expected)\$"
judge "$([ "$(code skips-expected)" = 0 ] && printed skips-expected "database-skips-check: $api_target" &&
  printed skips-expected 'database_skips=0' && echo 0 || echo 1)" skips-expected \
  "case 1: a log whose one skip EXPECTED_SKIPS names passes"
run skips-planted "$api_target" -- database-skips-check.sh "$logs/database-skips-planted.txt" \
  -test.paniconexit0 -test.run "^($anchor|$expected|TestPlantedSkip)\$"
judge "$([ "$(code skips-planted)" = 1 ] && printed skips-planted "SKIP $api TestPlantedSkip" &&
  printed skips-planted 'database_skips=1' && echo 0 || echo 1)" skips-planted \
  "case 1: a log with a skip EXPECTED_SKIPS does not name fails, naming it"
run skips-unwrapped-ci "$api_target" GO_TEST_WRAP_TESTV= CI=true -- database-skips-check.sh \
  "$logs/database-skips-expected.txt" -test.run "^($anchor|$expected)\$"
judge "$([ "$(code skips-unwrapped-ci)" = 2 ] && said skips-unwrapped-ci 'GO_TEST_WRAP_TESTV is not 1' && echo 0 || echo 1)" \
  skips-unwrapped-ci "case 1: without GO_TEST_WRAP_TESTV=1 the check fails in CI"
run skips-unwrapped "$api_target" GO_TEST_WRAP_TESTV= -- database-skips-check.sh \
  "$logs/database-skips-expected.txt" -test.run "^($anchor|$expected)\$"
judge "$([ "$(code skips-unwrapped)" = 0 ] && said skips-unwrapped 'GO_TEST_WRAP_TESTV is not 1 outside CI' && echo 0 || echo 1)" \
  skips-unwrapped "case 1: without GO_TEST_WRAP_TESTV=1 the check passes outside CI, saying so"
run skips-elsewhere //tools/bazelci:some_test -- database-skips-check.sh "$logs/database-skips-expected.txt"
judge "$([ "$(code skips-elsewhere)" = 2 ] && said skips-elsewhere 'is not a target under packages/envoy' && echo 0 || echo 1)" \
  skips-elsewhere "case 1: a target outside packages/envoy cannot be judged"

echo "go-test-checks.test.sh: case 2, backend-count-check.sh" >&2
cipher_target=//packages/envoy/cmd/cipher:cipher_backend_count_test
run stores-every "$cipher_target" -- backend-count-check.sh "$logs/backend-count-every-store.txt" \
  -test.paniconexit0 -test.run '^(TestPlantedStoreForm)$'
judge "$([ "$(code stores-every)" = 0 ] && printed stores-every "backend-count-check: $cipher_target" &&
  printed stores-every 'TestPlantedStoreForm aws=1 gcp=1 memory=1 onepassword=1' && echo 0 || echo 1)" stores-every \
  "case 2: a test that passed on every store of the registry passes"
run stores-no-memory "$cipher_target" -- backend-count-check.sh "$logs/backend-count-no-memory.txt" \
  -test.paniconexit0 -test.run '^(TestPlantedStoreForm)$'
judge "$([ "$(code stores-no-memory)" = 1 ] &&
  printed stores-no-memory 'TestPlantedStoreForm aws=1 gcp=1 memory=0 onepassword=1' && echo 0 || echo 1)" stores-no-memory \
  "case 2: a test whose memory row skipped fails, reading memory=0"

echo "go-test-checks.test.sh: case 3, require-one-go-test-pass.sh" >&2
scenario_target=//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test
run one-passed "$scenario_target" -- require-one-go-test-pass.sh "$logs/one-test-passed.txt" \
  -test.paniconexit0 -test.run '^TestPlantedOne$'
judge "$([ "$(code one-passed)" = 0 ] && said one-passed 'TestPlantedOne passed in this run' &&
  [ "$(jq -r 'select(.Test == "TestPlantedOne" and .Action == "pass") | .Action' "$work/one-passed.outputs/go-test-events.jsonl")" = pass ] &&
  echo 0 || echo 1)" one-passed \
  "case 3: the one test passed alone passes, and its events are kept in go-test-events.jsonl"
run one-skipped "$scenario_target" -- require-one-go-test-pass.sh "$logs/one-test-skipped.txt" \
  -test.paniconexit0 -test.run '^TestPlantedOne$'
judge "$([ "$(code one-skipped)" = 1 ] && said one-skipped "TestPlantedOne ended in 'skip'" && echo 0 || echo 1)" one-skipped \
  "case 3: the one test skipped fails"

echo "go-test-checks.test.sh: case 4, the runfiles' test2json and no go" >&2
run skips-bare "$api_target" TEST_SRCDIR="$work/bare" -- database-skips-check.sh "$logs/database-skips-expected.txt" \
  -test.run "^($anchor|$expected)\$"
no_test2json skips-bare "case 4: database-skips-check.sh in runfiles without test2json exits 2, naming it"
run stores-bare "$cipher_target" TEST_SRCDIR="$work/bare" -- backend-count-check.sh "$logs/backend-count-every-store.txt" \
  -test.run '^(TestPlantedStoreForm)$'
no_test2json stores-bare "case 4: backend-count-check.sh in runfiles without test2json exits 2, naming it"
run one-bare "$scenario_target" TEST_SRCDIR="$work/bare" -- require-one-go-test-pass.sh "$logs/one-test-passed.txt" \
  -test.run '^TestPlantedOne$'
no_test2json one-bare "case 4: require-one-go-test-pass.sh in runfiles without test2json exits 2, naming it"
# After every run, go-calls holds the control's one call and no other: no check started the
# planted go, whatever it did with go's output.
calls="$(cat "$work/go-calls" 2>&1 || true)"
verdict "$([ "$calls" = 'planted-go: go version' ] && [ "$runs" -gt 1 ] && echo 0 || echo 1)" \
  "case 4: no run of a check started the planted go first on PATH" \
  "$runs runs of the checks; go-calls holds $(paste -sd '|' <<<"$calls")"

if [ "$failed" -ne 0 ]; then
  echo "go-test-checks.test.sh: failed ($failed of $((passed + failed)))"
  exit 1
fi
echo "go-test-checks.test.sh: passed"
