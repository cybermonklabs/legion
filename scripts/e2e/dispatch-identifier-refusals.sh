#!/usr/bin/env bash
# Reusable real-process check for Dispatch lone-CR identifier refusals.
# Drives TestIdentifierRefusalsLive (packages/envoy/cmd/dispatch/identifier_refusals_e2e_test.go,
# build tag e2e) over real W (warning release), B (incorporated main control) and H (head) or
# unmodified P (production) envoy-dispatch processes, each with its own native envoy-listener,
# real NATS server, isolated Postgres database, dev-oidc-issuer sign-in and verified Dispatch
# listener identity.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [DISPATCH_BIN=<path>] [DISPATCH_COMMIT=<40-hex>] [DISPATCH_CLI=<bin/dispatch.ts>] \
#     [BASE_BIN=<path>] [BASE_COMMIT=<40-hex>] [BASE_CLI=<bin/dispatch.ts>] \
#     [WARNING_BIN=<path>] [WARNING_COMMIT=<40-hex>] [WARNING_CLI=<bin/dispatch.ts>] \
#     [LISTENER_BIN=<path>] [BASE_LISTENER_BIN=<path>] [WARNING_LISTENER_BIN=<path>] \
#     [APIHOST_BIN=<path>] [BASE_APIHOST_BIN=<path>] [WARNING_APIHOST_BIN=<path>] \
#     [PRESTAGE_SEED_BIN=<path>] \
#     [HISTORICAL_BASE_SEED_BIN=<path>] [HISTORICAL_BASE_SEED_COMMIT=<40-hex>] \
#     [HISTORICAL_BASE_SEED_LISTENER_BIN=<path>] [HISTORICAL_BASE_SEED_CLI=<bin/dispatch.ts>] \
#     [HISTORICAL_WARNING_SEED_BIN=<path>] [HISTORICAL_WARNING_SEED_COMMIT=<40-hex>] \
#     [HISTORICAL_WARNING_SEED_LISTENER_BIN=<path>] [HISTORICAL_WARNING_SEED_CLI=<bin/dispatch.ts>] \
#     [ISSUER_BIN=<dev-oidc-issuer>] \
#     [WARNING_ONLY=1 | PRODUCTION_MODE=1] \
#     [IDENTIFIER_REFUSALS_GO_TEST_RUN=<anchored non-proof dev selector>] \
#     [IDENTIFIER_REFUSALS_CAPTURE_MEASURE=<positive integer, with IDENTIFIER_REFUSALS_GO_TEST_RUN>] \
#     [IDENTIFIER_REFUSALS_SHARD=<proof shard> IDENTIFIER_REFUSALS_EVIDENCE_DIR=<dir> \
#       EXPECTED_TESTED_MAIN=<40-hex, complete mode>] \
#     [IDENTIFIER_REFUSALS_GO_TEST_TIMEOUT=<positive Go duration>] \
#     [IDENTIFIER_REFUSALS_EVIDENCE_DIR=<dir>] \
#     [IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY=<absolute empty dir>] \
#     bash scripts/e2e/dispatch-identifier-refusals.sh
#
#   IDENTIFIER_REFUSALS_UNION=<dir holding every shard's evidence directory, record or artifacts.tar.gz> \
#     IDENTIFIER_REFUSALS_UNION_RECOVERY_RECORD=<the inputs.json of the recovery exercise's evidence> \
#     IDENTIFIER_REFUSALS_UNION_SELECTION_RECORD=<the selection-record.json that selected R> \
#     bash scripts/e2e/dispatch-identifier-refusals.sh
#
# Modes:
#   - Complete before-merge (default): requires W, B and H Dispatch/listener/CLI inputs.
#   - WARNING_ONLY=1: warning-prerequisite mode on W alone.
#   - PRODUCTION_MODE=1: runs unmodified current P labelled P, and the historical native warning
#     seed build (W 6cece6d2631cdcae657df24b08c873a9acc6e08d) as W, the role P is compared with;
#     requires explicit historical native seed commits (B b5d250267c3126086841c5cf2901874bfeb7a212,
#     W at WARNING_COMMIT), and the historical B build is an isolated fixture writer only.
#   - IDENTIFIER_REFUSALS_SHARD=<shard>: in any mode above, the proof run of one shard of the fixed
#     list identifier_shards (TestIdentifierRefusalsLive runs only the units the shard holds and
#     writes its record to the evidence directory). One process cannot run every case inside a build
#     Job's limit, so the proof is every shard at one head, tested main and input set, then the
#     union. A shard needs the evidence directory, and in complete mode EXPECTED_TESTED_MAIN.
#   - EXPECTED_TESTED_MAIN=<40-hex>: complete mode only; fails before any build unless the tested
#     main (BASE_COMMIT) is that commit.
#   - BASE_COMMIT: in a complete-mode proof run (no development selector), the main the pushed head
#     contains, which B is built from. The wrapper refuses a run without it, a BASE_COMMIT the head's
#     history does not hold, and a checkout that a run-time merge of the head onto it made (--pr-base).
#   - IDENTIFIER_REFUSALS_UNION=<dir>: builds nothing; TestIdentifierRefusalsShardUnion checks the
#     shard records under <dir> (and inside each *.tar.gz there): one passed record per shard, one
#     head, tested main and input set, every manifest field equal but what each Job stamps itself,
#     and every unit inventory/every-entry-ran requires run in exactly one shard. No shard runs the
#     recovery image R: the union also reads the recovery exercise's record
#     (IDENTIFIER_REFUSALS_UNION_RECOVERY_RECORD, the inputs.json that
#     dispatch-identifier-refusals-recovery.sh writes into its evidence) and fails unless it is a
#     recovery run's, not a rehearsal's, of the natural, forced or forced-retention fill pass, and
#     names the union's head and the R, by platform and index digest, that the record which
#     selected R (IDENTIFIER_REFUSALS_UNION_SELECTION_RECORD) selects. Where the shards ran with the
#     difference inventory, it also reads each shard's copy beside its record and fails on a shard
#     without a whole inventory whose summary its record names, on each W-to-B difference group and
#     W-to-H difference the shards recorded, and on each case they recorded not compared for a
#     reason that fails it outside collect mode; its verdict line counts what it read.
#
# IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY records every unexplained W-to-B difference, the areas
# and bindings of each comparison, by its mode, and every case's compared/not-compared status there,
# and copies the records into the evidence output. In this collect mode the comparisons with W's
# stored answer (refusal-build, reads, reply-controls, keyed/legacy-refusal-replay and
# keyed/w-created-replays) record their W-to-B differences and count their W-to-H differences in
# place of failing on them, and a refusal-build form with no W answer is recorded as not compared;
# the union of the shards fails on each.
#
# IDENTIFIER_REFUSALS_EVIDENCE_DIR=<dir> keeps the run's record; complete mode requires it. The
# wrapper then sets IDENTIFIER_REFUSALS_PRIVATE_ANSWERS=<dir>/private-answers, where the comparator
# keeps every comparison's answers byte for byte, in every mode; it refuses a caller's own value.
#
# RT_STORE, which legion-remote-test.sh gives a run with --artifacts or --store-key, makes the run
# store what manifest.json, go-test.log and the difference inventory's differences.jsonl,
# comparisons.jsonl and cases.jsonl gained, at most every 60 s while the test runs, under progress/
# of the run's store key, so a run killed before its evidence is packed keeps its finished cases.
# Without it nothing is stored.
#
# Missing required inputs fail before any test runs; no variable silently substitutes one mode
# or build role for another. Uses lib/loopback-dsn.sh, lib/go-tests-passed.sh and
# lib/run-verdict.sh; refuses any FAIL or SKIP line, and a run that started no case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup
tests=(TestIdentifierRefusalsLive)
compat_list_version="w-to-b-compatibility-list-md@v2"
default_warning_commit="6cece6d2631cdcae657df24b08c873a9acc6e08d"
prestage_seed_commit="02efb736c39624d5fc8333c724dfe20a36082655"
# The API-host harness source of each package layout (prepare_apihost): main.go.txt where the people
# and session stores and the transaction tracking are in internal/dispatch/store, and
# main_peoplestore.go.txt where they are in internal/dispatch/store/peoplestore and poolguard.
apihost_store_src="$root/packages/envoy/cmd/dispatch/testdata/identifier-refusals/apihost/main.go.txt"
apihost_peoplestore_src="$root/packages/envoy/cmd/dispatch/testdata/identifier-refusals/apihost/main_peoplestore.go.txt"
# The proof's fixed shards, in the order of identifierShardRules
# (packages/envoy/cmd/dispatch/identifier_refusals_shards_e2e_test.go, which holds this line to it).
identifier_shards=(r01-post-1 r01-post-2 r01-post-3 r01-post-4 r01-other-1 r01-other-2 r01-other-3 r02-head r02-get reads-get reads-head r02-post-1 r02-post-2 r02-post-3 r02-post-4 r02-put-1 r02-put-2 r02-put-3 r02-put-4 r02-put-5 r02-delete-patch-1 r02-delete-patch-2 r02-delete-patch-3 r02-delete-patch-4 r02-delete-patch-5 r03-on-1 r03-on-2 keyed mixed-build-1 mixed-build-2 mixed-build-3 mixed-build-4 r4-native-1 r4-native-2 main-control main-control-r01-post-v1 main-control-r01-delete-put main-control-r02-delete main-control-r02-get-head main-control-r02-patch main-control-r02-post-v1 main-control-r02-post-put-v2 main-control-r02-put-v1 main-control-r03-on after-w)
shard_record_name="identifier-refusals-shard-record.json"
# Seconds from the end of one store of the run's progress to the start of the next (start_progress):
# the run stores no more often, and a killed run loses at most this, a poll and the store under way.
progress_interval=60
# Seconds the progress store sleeps between two looks for the test's end: the most the wrapper waits
# for it once the test has ended, but for a store under way.
progress_poll=1

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}

# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

# Read all caller inputs before clearing inherited DISPATCH_*/ENVOY_*/NATS_* variables.
dispatch_bin=${DISPATCH_BIN:-}
dispatch_commit=${DISPATCH_COMMIT:-}
dispatch_cli=${DISPATCH_CLI:-}
base_bin=${BASE_BIN:-}
base_commit=${BASE_COMMIT:-}
base_cli=${BASE_CLI:-}
warning_bin=${WARNING_BIN:-}
warning_commit=${WARNING_COMMIT:-$default_warning_commit}
warning_cli=${WARNING_CLI:-}
listener_bin=${LISTENER_BIN:-}
base_listener_bin=${BASE_LISTENER_BIN:-}
warning_listener_bin=${WARNING_LISTENER_BIN:-}
apihost_bin=${APIHOST_BIN:-}
base_apihost_bin=${BASE_APIHOST_BIN:-}
warning_apihost_bin=${WARNING_APIHOST_BIN:-}
prestage_seed_bin=${PRESTAGE_SEED_BIN:-}
historical_base_seed_bin="" historical_base_seed_commit="" historical_base_seed_listener_bin="" historical_base_seed_cli=""
historical_warning_seed_bin="" historical_warning_seed_commit="" historical_warning_seed_listener_bin="" historical_warning_seed_cli=""
issuer_bin=${ISSUER_BIN:-}
warning_only=${WARNING_ONLY:-0}
production_mode=${PRODUCTION_MODE:-0}
dev_selector=${IDENTIFIER_REFUSALS_GO_TEST_RUN:-}
capture_measure=${IDENTIFIER_REFUSALS_CAPTURE_MEASURE:-}
go_test_timeout=${IDENTIFIER_REFUSALS_GO_TEST_TIMEOUT:-}
evidence_dir=${IDENTIFIER_REFUSALS_EVIDENCE_DIR:-}
difference_inventory=${IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY:-}
unset IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY
caller_private_answers=${IDENTIFIER_REFUSALS_PRIVATE_ANSWERS:-}
unset IDENTIFIER_REFUSALS_PRIVATE_ANSWERS
shard=${IDENTIFIER_REFUSALS_SHARD:-}
union_dir=${IDENTIFIER_REFUSALS_UNION:-}
union_recovery_record=${IDENTIFIER_REFUSALS_UNION_RECOVERY_RECORD:-}
union_selection_record=${IDENTIFIER_REFUSALS_UNION_SELECTION_RECORD:-}
expected_tested_main=${EXPECTED_TESTED_MAIN:-}
rt_second_root=${RT_SECOND_ROOT:-}
rt_store=${RT_STORE:-}

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | IDENTIFIER_REFUSALS_E2E_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE)
      unset "$name"
      ;;
  esac
done

work=''
progress_pid=''
apihost_tmp_dirs=()
failed=''
skipped=''
passed_count=0
build_seconds=0
test_seconds=0
union_coverage=''
run_name="dispatch identifier refusals e2e${shard:+ shard $shard}"
[ -z "$union_dir" ] || run_name="dispatch identifier refusals union"

# stamp_record writes the wrapper's verdict into the run's shard record. The test writes the record
# before the wrapper reads its log for FAIL and SKIP lines, so the union counts a record the
# wrapper did not stamp pass as a failed shard.
stamp_record() {
  local record="${evidence_dir:-$work/evidence}/$shard_record_name" verdict=fail
  if [ -n "$union_dir" ] || [ ! -f "$record" ]; then
    return 0
  fi
  if run_passed "$1"; then
    verdict=pass
  fi
  python3 - "$record" "$verdict" <<'PY'
import json, sys

path, verdict = sys.argv[1], sys.argv[2]
with open(path, encoding="utf-8") as f:
    record = json.load(f)
record["wrapper_verdict"] = verdict
with open(path, "w", encoding="utf-8") as f:
    json.dump(record, f, separators=(",", ":"))
    f.write("\n")
PY
  echo "   shard record $record: wrapper_verdict=$verdict"
}

# progress_store STORE PREFIX INTERVAL POLL DIR NAME=FILE... runs until DIR/stop exists, which it
# looks for every POLL seconds. INTERVAL seconds after it starts, and after each store ends, it puts
# through the rt-store command STORE the bytes each FILE gained since its last put, as
# PREFIX/NAME/<first byte>-<byte after the last>, both 12 digits, so the pieces of one FILE sort in
# its order and join end to start. A failed put is put again at the next store with the same bytes
# and name, so no two pieces overlap. INTERVAL and POLL are seconds and may have a fraction.
progress_store() {
  local store=$1 prefix=$2 interval=$3 poll=$4 dir=$5
  local fraction=000000 interval_us due arg i first end name
  shift 5
  [[ $interval != *.* ]] || fraction=${interval#*.}000000
  interval_us=$((10#${interval%%.*} * 1000000 + 10#${fraction:0:6}))
  local -a names=() files=() stored=() pending=()
  for arg in "$@"; do
    names+=("${arg%%=*}")
    files+=("${arg#*=}")
    stored+=(0)
    pending+=("")
  done
  # The time in microseconds: bash writes EPOCHREALTIME with the locale's decimal point.
  due=$((${EPOCHREALTIME//[!0-9]/} + interval_us))
  while [ ! -e "$dir/stop" ]; do
    if [ "${EPOCHREALTIME//[!0-9]/}" -lt "$due" ]; then
      sleep "$poll"
      continue
    fi
    for i in "${!files[@]}"; do
      first=${stored[i]} end=${pending[i]}
      if [ -z "$end" ]; then
        [ -f "${files[i]}" ] || continue
        end=$(stat -c %s "${files[i]}")
        [ "$end" -gt "$first" ] || continue
      fi
      printf -v name '%s/%s/%012d-%012d' "$prefix" "${names[i]}" "$first" "$end"
      if dd if="${files[i]}" of="$dir/piece" bs=64K iflag=skip_bytes,count_bytes skip="$first" count="$((end - first))" status=none &&
        env -i PATH="$PATH" TMPDIR="$TMPDIR" "$store" put "$dir/piece" "$name"; then
        stored[i]=$end pending[i]=""
      else
        pending[i]=$end
        note "progress: the put of $name failed; the next store puts the same bytes again"
      fi
    done
    due=$((${EPOCHREALTIME//[!0-9]/} + interval_us))
  done
}

# start_progress stores the run's progress in the background where RT_STORE names the run's store:
# the evidence directory is packed only after the command ends, so a pod killed before then keeps
# none of it. Each run stores under a directory of its own, since one store key can serve more than
# one run. The private stores stay out: only files the evidence keeps unprotected are stored.
start_progress() {
  [ -n "$rt_store" ] || return 0
  local prefix
  prefix="progress/$(date -u +%Y%m%dT%H%M%SZ)${shard:+-$shard}"
  local -a watched=("manifest.json=$manifest" "go-test.log=$log")
  if [ -n "$difference_inventory" ]; then
    watched+=("difference-inventory/differences.jsonl=$difference_inventory/differences.jsonl"
      "difference-inventory/comparisons.jsonl=$difference_inventory/comparisons.jsonl"
      "difference-inventory/cases.jsonl=$difference_inventory/cases.jsonl")
  fi
  mkdir -p "$work/progress"
  progress_store "$rt_store" "$prefix" "$progress_interval" "$progress_poll" "$work/progress" "${watched[@]}" &
  progress_pid=$!
  note "progress: every ${progress_interval}s while the test runs, what ${watched[*]%%=*} gained is stored through RT_STORE under $prefix/"
}

# stop_progress ends the background store once the test has ended, after a store under way, so no
# put runs past the wrapper.
stop_progress() {
  [ -n "$progress_pid" ] || return 0
  : >"$work/progress/stop"
  wait "$progress_pid" || note "progress: the store ended with status $?"
  progress_pid=""
  rm -rf "${work:?}/progress"
}

cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  stop_progress
  for tmp_dir in "${apihost_tmp_dirs[@]}"; do
    [ -n "$tmp_dir" ] && rm -rf "$tmp_dir"
  done
  if [ -n "$work" ]; then
    if [ -n "$evidence_dir" ] && [ -f "$work/manifest.json" ]; then
      mkdir -p "$evidence_dir"
      cp -f "$work/manifest.json" "$evidence_dir/manifest.json"
      [ -f "$work/go-test.log" ] && cp -f "$work/go-test.log" "$evidence_dir/go-test.log"
    fi
    if [ -n "$difference_inventory" ] && compgen -G "$difference_inventory/*.json*" >/dev/null; then
      inventory_copy="${evidence_dir:-$work/evidence}/difference-inventory"
      mkdir -p "$inventory_copy"
      cp -f "$difference_inventory"/*.json* "$inventory_copy"/
      echo "   difference inventory copied to $inventory_copy"
    fi
    stamp_record "$rc"
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin" "${work:?}/trees"
    fi
  fi
  local detail="$passed_count subtests passed"
  if [ -n "$union_dir" ]; then
    detail="every shard's record passed the union check"
    [ -z "$union_coverage" ] || detail+="; $union_coverage"
  fi
  run_verdict "$rc" \
    "$run_name: PASS in $((SECONDS - started))s (build=${build_seconds}s test=${test_seconds}s): $detail" \
    "$run_name: FAIL at $check after $((SECONDS - started))s (build=${build_seconds}s test=${test_seconds}s)${failed:+, failing: $failed}${skipped:+, skipped: $skipped}${work:+ (logs: $work)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

is_full_sha() {
  [[ $1 =~ ^[0-9a-f]{40}$ ]]
}

abs_path() {
  printf '%s/%s' "$(cd "$(dirname "$1")" && pwd)" "$(basename "$1")"
}

file_sha256() {
  sha256sum "$1" | awk '{print $1}'
}

check_go_test_timeout() {
  if ! [[ $1 =~ ^([0-9]+(h|m|s|ms))+$ ]] || ! [[ $1 =~ [1-9] ]]; then
    fail "IDENTIFIER_REFUSALS_GO_TEST_TIMEOUT '$1' must be a positive Go duration (e.g. 2h, 90m, 7200s)"
  fi
}

is_shard() {
  local name
  for name in "${identifier_shards[@]}"; do
    [ "$name" = "$1" ] && return 0
  done
  return 1
}

# The union builds nothing and needs no database: it reads the records the shards and the recovery
# exercise wrote.
if [ -n "$union_dir" ]; then
  begin union
  [ -z "$shard" ] || fail "IDENTIFIER_REFUSALS_UNION and IDENTIFIER_REFUSALS_SHARD cannot be set together: the union checks the shards that ran"
  [ -z "$dev_selector" ] || fail "IDENTIFIER_REFUSALS_UNION and IDENTIFIER_REFUSALS_GO_TEST_RUN cannot be set together"
  [ -z "$capture_measure" ] || fail "IDENTIFIER_REFUSALS_UNION and IDENTIFIER_REFUSALS_CAPTURE_MEASURE cannot be set together"
  [ -d "$union_dir" ] || fail "IDENTIFIER_REFUSALS_UNION '$union_dir' is not a directory"
  for tool in go git tar; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  go_test_timeout=${go_test_timeout:-30m}
  check_go_test_timeout "$go_test_timeout"
  union_head=$(git -C "$root" rev-parse HEAD 2>/dev/null) || fail "cannot read HEAD commit of $root"
  is_full_sha "$union_head" || fail "checkout HEAD '$union_head' is not a 40-char commit SHA"
  work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-identifier-refusals-union.XXXXXXXX")
  mkdir -p "$work/tmp" "$work/archives"
  union_dirs="$(cd "$union_dir" && pwd)"
  mapfile -t archives < <(find "$union_dir" -type f -name '*.tar.gz' | LC_ALL=C sort)
  for i in "${!archives[@]}"; do
    mkdir -p "$work/archives/$i"
    tar -xzf "${archives[$i]}" -C "$work/archives/$i" || fail "cannot extract ${archives[$i]}"
    note "extracted ${archives[$i]} into $work/archives/$i"
  done
  [ "${#archives[@]}" -eq 0 ] || union_dirs+=":$work/archives"
  # go test runs in packages/envoy, so a relative path must not depend on this directory.
  case $union_recovery_record in "" | /*) ;; *) union_recovery_record=$PWD/$union_recovery_record ;; esac
  case $union_selection_record in "" | /*) ;; *) union_selection_record=$PWD/$union_selection_record ;; esac
  note "head=$union_head records under $union_dir; shards: ${identifier_shards[*]}; recovery exercise record ${union_recovery_record:-none}; selection record of R ${union_selection_record:-none}"
  # The union also holds the shard rules to this head's registry and its own check to records with
  # one fault each; neither needs a stack.
  tests=(TestIdentifierRefusalsShardUnion TestIdentifierRefusalsShardAssignment TestIdentifierRefusalsShardUnionNamesEachFault)
  test_start=$SECONDS
  log=$work/go-test.log
  status=0
  (
    IDENTIFIER_REFUSALS_E2E_UNION_DIRS="$union_dirs" \
      IDENTIFIER_REFUSALS_E2E_UNION_HEAD="$union_head" \
      IDENTIFIER_REFUSALS_E2E_UNION_RECOVERY_RECORD="$union_recovery_record" \
      IDENTIFIER_REFUSALS_E2E_UNION_SELECTION_RECORD="$union_selection_record" \
      TMPDIR="$work/tmp" \
      go -C "$root/packages/envoy" test -tags e2e -count=1 -v -timeout "$go_test_timeout" \
      -run '^(TestIdentifierRefusalsShardUnion|TestIdentifierRefusalsShardAssignment|TestIdentifierRefusalsShardUnionNamesEachFault)$' ./cmd/dispatch
  ) 2>&1 | tee "$log" || status=$?
  test_seconds=$((SECONDS - test_start))
  failed=$(sed -n 's/^ *--- FAIL: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
  skipped=$(sed -n 's/^ *--- SKIP: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
  [ -z "$failed" ] || fail "the union check failed (go test exited $status)"
  [ -z "$skipped" ] || fail "tests were skipped, so they proved nothing"
  missing=$(go_tests_passed "$log" "${tests[@]}") ||
    fail "$missing printed no --- PASS line (go test exited $status)"
  [ "$status" -eq 0 ] || fail "go test exited $status with no test failed"
  # Only the verdict line at the union's own head, so no other union's verdict can reach the PASS line.
  union_coverage=$(sed -n "s/^.* every one of [0-9]* shards passed at head $union_head, .*; \(difference inventories of .*\)\$/\1/p" "$log")
  # A census whose shards ran with the inventory passes only with the union's coverage on its PASS line.
  named_inventory=$(grep -rhoE --include="$shard_record_name" '"difference_inventory":"[^"]*"' "$union_dir" "$work/archives" | grep -v '"difference_inventory":"null"' || true)
  [ -n "$union_coverage" ] || [ -z "$named_inventory" ] ||
    fail "a shard record names a difference_inventory, and the union's verdict line at head $union_head gave no coverage"
  pass
  run_end
  exit 0
fi

begin prerequisites
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  fail "LEGION_TEST_PG_DSN is required (loopback PostgreSQL server)"

if [ "$warning_only" = "1" ] && [ "$production_mode" = "1" ]; then
  fail "WARNING_ONLY=1 and PRODUCTION_MODE=1 cannot be set together"
fi
mode="complete"
if [ "$warning_only" = "1" ]; then
  mode="warning-only"
elif [ "$production_mode" = "1" ]; then
  mode="production"
fi
if [ "$mode" = "production" ]; then
  historical_base_seed_bin=${HISTORICAL_BASE_SEED_BIN:-}
  historical_base_seed_commit=${HISTORICAL_BASE_SEED_COMMIT:-}
  historical_base_seed_listener_bin=${HISTORICAL_BASE_SEED_LISTENER_BIN:-}
  historical_base_seed_cli=${HISTORICAL_BASE_SEED_CLI:-}
  historical_warning_seed_bin=${HISTORICAL_WARNING_SEED_BIN:-}
  historical_warning_seed_commit=${HISTORICAL_WARNING_SEED_COMMIT:-}
  historical_warning_seed_listener_bin=${HISTORICAL_WARNING_SEED_LISTENER_BIN:-}
  historical_warning_seed_cli=${HISTORICAL_WARNING_SEED_CLI:-}
fi

if [ -z "$go_test_timeout" ]; then
  case "$mode" in
    warning-only) go_test_timeout="2h" ;;
    complete)     go_test_timeout="9h" ;;
    production)   go_test_timeout="4h" ;;
    *)            fail "unknown mode $mode" ;;
  esac
fi
check_go_test_timeout "$go_test_timeout"

if [ -n "$expected_tested_main" ]; then
  [ "$mode" = "complete" ] || fail "EXPECTED_TESTED_MAIN names a tested main, and only complete mode has one (mode=$mode)"
  is_full_sha "$expected_tested_main" || fail "EXPECTED_TESTED_MAIN '$expected_tested_main' is not a 40-char commit SHA"
fi

if [ -n "$shard" ]; then
  [ -z "$dev_selector" ] ||
    fail "IDENTIFIER_REFUSALS_SHARD and IDENTIFIER_REFUSALS_GO_TEST_RUN cannot be set together: a shard is a proof run, and the selector makes a run no proof"
  [ -z "$capture_measure" ] ||
    fail "IDENTIFIER_REFUSALS_SHARD and IDENTIFIER_REFUSALS_CAPTURE_MEASURE cannot be set together: a shard is a proof run, and the measurement makes a run no proof"
  is_shard "$shard" || fail "IDENTIFIER_REFUSALS_SHARD '$shard' is not a shard; the shards are: ${identifier_shards[*]}"
  [ -n "$evidence_dir" ] ||
    fail "IDENTIFIER_REFUSALS_SHARD needs IDENTIFIER_REFUSALS_EVIDENCE_DIR: the union reads the shard's record from there"
  [ "$mode" != "complete" ] || [ -n "$expected_tested_main" ] ||
    fail "IDENTIFIER_REFUSALS_SHARD needs EXPECTED_TESTED_MAIN in complete mode: every shard of one proof tests the same main, chosen before the first starts"
  note "proof shard $shard of ${#identifier_shards[@]} (${identifier_shards[*]}): the proof is every shard at this head, tested main and these inputs, then IDENTIFIER_REFUSALS_UNION"
fi

if [ -n "$capture_measure" ]; then
  [ -n "$dev_selector" ] ||
    fail "IDENTIFIER_REFUSALS_CAPTURE_MEASURE needs IDENTIFIER_REFUSALS_GO_TEST_RUN: the measurement makes a run no proof"
  [[ $capture_measure =~ ^[1-9][0-9]*$ ]] ||
    fail "IDENTIFIER_REFUSALS_CAPTURE_MEASURE '$capture_measure' is not a positive integer"
fi

if [ -n "$dev_selector" ]; then
  measured=""
  [ -z "$capture_measure" ] || measured=" IDENTIFIER_REFUSALS_CAPTURE_MEASURE=$capture_measure"
  note "NON-PROOF development selector active: IDENTIFIER_REFUSALS_GO_TEST_RUN=$dev_selector$measured"
fi

if [ -n "$difference_inventory" ]; then
  [[ $difference_inventory = /* ]] ||
    fail "IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY '$difference_inventory' must be an absolute directory"
  if [ -e "$difference_inventory" ]; then
    [ -d "$difference_inventory" ] ||
      fail "IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY '$difference_inventory' is not a directory"
    [ -z "$(ls -A "$difference_inventory")" ] ||
      fail "IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY '$difference_inventory' must be empty so the records of two runs never mix"
  fi
  note "difference inventory records into $difference_inventory: the comparisons with W's stored answer record their W-to-B differences and count their W-to-H differences in place of failing on them, and the union of the shards fails on each"
fi

[ -z "$caller_private_answers" ] ||
  fail "IDENTIFIER_REFUSALS_PRIVATE_ANSWERS is set by the wrapper from IDENTIFIER_REFUSALS_EVIDENCE_DIR; set that instead"
[ "$mode" != "complete" ] || [ -n "$evidence_dir" ] ||
  fail "complete mode needs IDENTIFIER_REFUSALS_EVIDENCE_DIR: the run keeps every comparison's raw answers in <evidence>/private-answers (IDENTIFIER_REFUSALS_PRIVATE_ANSWERS)"
private_answers=""
if [ -n "$evidence_dir" ]; then
  # The test runs from packages/envoy, so the store's path must not depend on this directory.
  case $evidence_dir in
    /*) private_answers=$evidence_dir/private-answers ;;
    *) private_answers=$PWD/$evidence_dir/private-answers ;;
  esac
  if [ -e "$private_answers" ]; then
    [ -d "$private_answers" ] || fail "$private_answers is not a directory"
    [ -z "$(ls -A "$private_answers")" ] ||
      fail "$private_answers must be empty so the answers of two runs never mix"
  fi
  note "every comparison's raw answers are kept in $private_answers (private, mode 0600)"
fi

for tool in go bun python3 git tar sha256sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done

db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "the tests create and drop isolated databases there" ||
  fail "$db_host"

for src in "$apihost_store_src" "$apihost_peoplestore_src"; do
  [ -r "$src" ] || fail "API-host harness source missing: $src"
done

for pair in \
  "DISPATCH_BIN:$dispatch_bin" \
  "BASE_BIN:$base_bin" \
  "WARNING_BIN:$warning_bin" \
  "LISTENER_BIN:$listener_bin" \
  "BASE_LISTENER_BIN:$base_listener_bin" \
  "WARNING_LISTENER_BIN:$warning_listener_bin" \
  "APIHOST_BIN:$apihost_bin" \
  "BASE_APIHOST_BIN:$base_apihost_bin" \
  "WARNING_APIHOST_BIN:$warning_apihost_bin" \
  "PRESTAGE_SEED_BIN:$prestage_seed_bin" \
  "HISTORICAL_BASE_SEED_BIN:$historical_base_seed_bin" \
  "HISTORICAL_BASE_SEED_LISTENER_BIN:$historical_base_seed_listener_bin" \
  "HISTORICAL_WARNING_SEED_BIN:$historical_warning_seed_bin" \
  "HISTORICAL_WARNING_SEED_LISTENER_BIN:$historical_warning_seed_listener_bin" \
  "ISSUER_BIN:$issuer_bin"; do
  val=${pair#*:}
  if [ -n "$val" ]; then
    [ -x "$val" ] || fail "${pair%%:*}=$val is not an executable file"
  fi
done

for pair in \
  "DISPATCH_CLI:$dispatch_cli" \
  "BASE_CLI:$base_cli" \
  "WARNING_CLI:$warning_cli" \
  "HISTORICAL_BASE_SEED_CLI:$historical_base_seed_cli" \
  "HISTORICAL_WARNING_SEED_CLI:$historical_warning_seed_cli"; do
  val=${pair#*:}
  if [ -n "$val" ]; then
    [ -r "$val" ] || fail "${pair%%:*}=$val is not a readable file"
  fi
done

checkout_head=$(git -C "$root" rev-parse HEAD 2>/dev/null) || fail "cannot read HEAD commit of $root"
is_full_sha "$checkout_head" || fail "checkout HEAD '$checkout_head' is not a 40-char commit SHA"

# Resolve commits strictly for the active mode without silent fallback.
if [ "$mode" = "complete" ] || [ "$mode" = "production" ]; then
  if [ -z "$dispatch_commit" ]; then
    [ -z "$dispatch_bin" ] || fail "DISPATCH_COMMIT is required when DISPATCH_BIN is supplied"
    dispatch_commit=$checkout_head
  fi
  is_full_sha "$dispatch_commit" || fail "DISPATCH_COMMIT '$dispatch_commit' is not a 40-char commit SHA"
fi

if [ "$mode" = "complete" ] || [ "$mode" = "warning-only" ] || [ "$mode" = "production" ]; then
  is_full_sha "$warning_commit" || fail "WARNING_COMMIT '$warning_commit' is not a 40-char commit SHA"
fi

base_equals_head_dev_mode=false
incorporated_main=""
if [ "$mode" = "complete" ]; then
  if [ -z "$base_commit" ]; then
    [ -z "$base_bin" ] || fail "BASE_COMMIT is required when BASE_BIN is supplied"
    [ -n "$dev_selector" ] ||
      fail "BASE_COMMIT (the main the pushed head contains, which B is built from) is required in a complete-mode proof run"
    if git -C "$root" rev-parse --verify "HEAD^2" >/dev/null 2>&1; then
      base_commit=$(git -C "$root" rev-parse "HEAD^1")
      incorporated_main=$base_commit
    elif mb=$(git -C "$root" merge-base origin/main HEAD 2>/dev/null) && [ "$mb" != "$checkout_head" ]; then
      base_commit=$mb
      incorporated_main=$mb
    else
      base_commit=$checkout_head
      base_equals_head_dev_mode=true
      note "development selector mode with shallow single-parent checkout: setting BASE_COMMIT=HEAD ($base_commit)"
    fi
  else
    incorporated_main=$base_commit
  fi
  is_full_sha "$base_commit" || fail "BASE_COMMIT '$base_commit' is not a 40-char commit SHA"
  if [ -n "$expected_tested_main" ] && [ "$base_commit" != "$expected_tested_main" ]; then
    fail "the tested main is $base_commit, not EXPECTED_TESTED_MAIN $expected_tested_main: BASE_COMMIT names another main than the proof chose"
  fi
  if [ -z "$dev_selector" ]; then
    [ "$(git -C "$root" rev-parse -q --verify "HEAD^1" 2>/dev/null)" != "$base_commit" ] ||
      fail "the checkout's HEAD is a merge onto BASE_COMMIT $base_commit, as a run-time --pr-base merge makes; a proof runs at the pushed head itself"
    # The runner's checkout is shallow; the head's own merges of main lie within a few commits.
    if [ "$(git -C "$root" rev-parse --is-shallow-repository 2>/dev/null)" = true ]; then
      git -C "$root" fetch -q --no-tags --deepen=200 origin HEAD 2>/dev/null ||
        note "could not deepen the shallow checkout to find BASE_COMMIT in the head's history"
    fi
    git -C "$root" merge-base --is-ancestor "$base_commit" HEAD ||
      fail "BASE_COMMIT $base_commit is not in the pushed head's history: B is built from the main the head contains"
  fi
fi

if [ "$mode" = "production" ]; then
  is_full_sha "$historical_base_seed_commit" ||
    fail "HISTORICAL_BASE_SEED_COMMIT is required as a full 40-char commit SHA in production mode (historical B: b5d250267c3126086841c5cf2901874bfeb7a212)"
  is_full_sha "$historical_warning_seed_commit" ||
    fail "HISTORICAL_WARNING_SEED_COMMIT is required as a full 40-char commit SHA in production mode (historical W: 6cece6d2631cdcae657df24b08c873a9acc6e08d)"
  [ "$historical_warning_seed_commit" = "$warning_commit" ] ||
    fail "HISTORICAL_WARNING_SEED_COMMIT ($historical_warning_seed_commit) must be WARNING_COMMIT ($warning_commit): production mode's W is the historical warning seed build, and its API-host harness is built at WARNING_COMMIT"
  [ -z "$warning_bin$warning_listener_bin$warning_cli" ] ||
    fail "WARNING_BIN, WARNING_LISTENER_BIN and WARNING_CLI are not production-mode inputs: production mode's W is the historical warning seed build (HISTORICAL_WARNING_SEED_BIN, HISTORICAL_WARNING_SEED_LISTENER_BIN, HISTORICAL_WARNING_SEED_CLI)"
fi

# The head the run stands for, which every shard of one proof shares: a --pr-base checkout is a
# merge whose first parent is the tested main and whose second is the pushed head, and each Job
# makes a merge commit of its own. Its tree is the same in every Job.
head_commit=$checkout_head
if [ -n "$incorporated_main" ] && [ "$(git -C "$root" rev-parse -q --verify "HEAD^1" 2>/dev/null)" = "$incorporated_main" ] &&
  merged_head=$(git -C "$root" rev-parse -q --verify "HEAD^2" 2>/dev/null); then
  head_commit=$merged_head
fi
checkout_tree=$(git -C "$root" rev-parse "HEAD^{tree}") || fail "cannot read the tree of $root's HEAD"

note "mode=$mode database_host=$db_host checkout_head=$checkout_head head=$head_commit shard=${shard:-none} expected_tested_main=${expected_tested_main:-none} compat_list=$compat_list_version go_test_timeout=$go_test_timeout difference_inventory=${difference_inventory:-off} private_answers=${private_answers:-off}"
pass

begin build
build_start=$SECONDS
work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-identifier-refusals.XXXXXXXX")
mkdir -p "$work/bin" "$work/trees" "$work/tmp"
note "work directory $work"

# resolve_tree ROLE COMMIT DEST sets resolved_tree, resolved_archive_sha and resolved_tree_id, the
# git tree of COMMIT: the source identity that every Job resolving COMMIT shares.
resolved_tree=""
resolved_archive_sha=""
resolved_tree_id=""
resolve_tree() {
  local role=$1 commit=$2 dest=$3
  resolved_tree=""
  resolved_archive_sha=""
  resolved_tree_id=""
  if [ "$commit" = "$checkout_head" ]; then
    resolved_tree=$root
    resolved_archive_sha="checkout:$commit"
    resolved_tree_id=$checkout_tree
    return 0
  fi
  if [ -n "$rt_second_root" ] && [ -d "$rt_second_root/.git" ]; then
    local second_head
    second_head=$(git -C "$rt_second_root" rev-parse HEAD 2>/dev/null || true)
    if [ "$second_head" = "$commit" ]; then
      resolved_tree=$rt_second_root
      resolved_archive_sha="rt-second-root:$commit"
      resolved_tree_id=$(git -C "$rt_second_root" rev-parse "HEAD^{tree}") || fail "cannot read the tree of $role ($commit)"
      return 0
    fi
  fi
  if git -C "$root" cat-file -e "$commit^{commit}" 2>/dev/null &&
    [ "$(git -C "$root" config --get extensions.partialClone 2>/dev/null || true)" = "" ]; then
    mkdir -p "$dest"
    local archive="$work/trees/$role-$commit.tar"
    git -C "$root" archive --format=tar "$commit" -o "$archive" || fail "git archive failed for $role ($commit)"
    resolved_archive_sha=$(file_sha256 "$archive")
    tar -xf "$archive" -C "$dest" || fail "tar extract failed for $role ($commit)"
    rm -f "$archive"
    resolved_tree=$dest
    resolved_tree_id=$(git -C "$root" rev-parse "$commit^{tree}") || fail "cannot read the tree of $role ($commit)"
    return 0
  fi
  local remote_url=""
  remote_url=$(git -C "$root" remote get-url github 2>/dev/null || true)
  if [ -z "$remote_url" ]; then
    remote_url=$(git -C "$root" remote get-url origin 2>/dev/null || true)
  fi
  if [ -n "$remote_url" ]; then
    local fetch_repo="$work/trees/fetch-$role"
    mkdir -p "$fetch_repo" "$dest"
    git -C "$fetch_repo" init -q --bare || fail "git init failed for $role ($commit)"
    git -C "$fetch_repo" remote add origin "$remote_url" || fail "git remote add failed for $role ($commit)"
    git -C "$fetch_repo" fetch -q --no-tags --depth 1 origin "$commit" ||
      fail "git fetch --depth 1 by SHA failed for $role ($commit)"
    local archive="$work/trees/$role-$commit.tar"
    git -C "$fetch_repo" archive --format=tar FETCH_HEAD -o "$archive" || fail "git archive failed for $role ($commit)"
    resolved_archive_sha="fetched:$(file_sha256 "$archive")"
    resolved_tree_id=$(git -C "$fetch_repo" rev-parse "FETCH_HEAD^{tree}") || fail "cannot read the tree of $role ($commit)"
    tar -xf "$archive" -C "$dest" || fail "tar extract failed for $role ($commit)"
    rm -f "$archive" "$fetch_repo" 2>/dev/null || true
    rm -rf "$fetch_repo"
    resolved_tree=$dest
    return 0
  fi
  if git -C "$root" cat-file -e "$commit^{commit}" 2>/dev/null; then
    mkdir -p "$dest"
    local archive="$work/trees/$role-$commit.tar"
    git -C "$root" archive --format=tar "$commit" -o "$archive" || fail "git archive failed for $role ($commit)"
    resolved_archive_sha=$(file_sha256 "$archive")
    tar -xf "$archive" -C "$dest" || fail "tar extract failed for $role ($commit)"
    rm -f "$archive"
    resolved_tree=$dest
    resolved_tree_id=$(git -C "$root" rev-parse "$commit^{tree}") || fail "cannot read the tree of $role ($commit)"
    return 0
  fi
  fail "cannot locate commit $commit for role $role (not HEAD, not RT_SECOND_ROOT, not in local git history or remote)"
}

# source_tree_of ROLE COMMIT TREE sets source_tree_dir to a directory that holds COMMIT's files and
# no others, from which the test reads the role's own source and which it checks against the git
# tree of COMMIT: TREE itself where resolve_tree extracted COMMIT there, or, for a checkout, whose
# directory also holds files no commit names (its .git, the packages bun installed), COMMIT's
# archive extracted under $work/trees, once for each commit.
source_tree_dir=""
source_tree_of() {
  local role=$1 commit=$2 tree=$3
  source_tree_dir=$tree
  if [ -e "$tree/.git" ]; then
    source_tree_dir="$work/trees/source-$commit"
    if [ ! -d "$source_tree_dir" ]; then
      local archive="$work/trees/source-$commit.tar"
      mkdir -p "$source_tree_dir"
      git -C "$tree" archive --format=tar "$commit" -o "$archive" || fail "git archive of $role's source ($commit) failed"
      tar -xf "$archive" -C "$source_tree_dir" || fail "extracting $role's source ($commit) failed"
      rm -f "$archive"
    fi
  fi
  [ -d "$source_tree_dir" ] || fail "$role's source tree $source_tree_dir is not a directory"
}

build_dispatch_bin() {
  local tree=$1 commit=$2 out=$3 tags=${4:-}
  local ldflags="-X main.buildCommit=$commit -X github.com/sjawhar/envoy/internal/buildversion.commit=$commit"
  go -C "$tree/packages/envoy" build ${tags:+-tags "$tags"} -ldflags "$ldflags" -o "$out" ./cmd/dispatch ||
    fail "building ./cmd/dispatch from $commit failed"
}

build_listener_bin() {
  local tree=$1 commit=$2 out=$3
  local ldflags="-X github.com/sjawhar/envoy/internal/buildversion.commit=$commit"
  go -C "$tree/packages/envoy" build -ldflags "$ldflags" -o "$out" ./cmd/listener ||
    fail "building ./cmd/listener from $commit failed"
}

# go_package_source_sha256 TREE PKG [EXCLUDE_DIR] [TAGS] hashes the files that go build -tags TAGS of
# PKG compiles from TREE, so a server built with testhooks is hashed over the files that tag selects.
go_package_source_sha256() {
  local tree=$1 pkg_spec=$2 exclude_pkg_dir=${3:-} tags=${4:-}
  python3 - "$tree" "$pkg_spec" "$exclude_pkg_dir" "$tags" <<'PY'
import hashlib, os, subprocess, sys

tree, pkg_spec, exclude_dir, tags = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
envoy_dir = os.path.join(tree, "packages", "envoy")
fmt = "{{.Dir}}\t{{range .GoFiles}}{{.}} {{end}}\t{{range .CgoFiles}}{{.}} {{end}}\t{{range .EmbedFiles}}{{.}} {{end}}"
out = subprocess.check_output(
    ["go", "-C", envoy_dir, "list", "-deps"] + (["-tags", tags] if tags else []) + ["-f", fmt, pkg_spec],
    text=True,
)
exclude_real = os.path.realpath(exclude_dir) if exclude_dir else ""
tree_real = os.path.realpath(tree)
files = set()
for line in out.splitlines():
    parts = line.split("\t")
    if len(parts) < 4:
        continue
    d = os.path.realpath(parts[0])
    if (exclude_real and d == exclude_real) or not (d == tree_real or d.startswith(tree_real + os.sep)):
        continue
    for bucket in parts[1:4]:
        for name in bucket.split():
            full = os.path.join(d, name)
            if os.path.isfile(full):
                files.add((os.path.relpath(full, tree_real), full))
for extra in ("packages/envoy/go.mod", "packages/envoy/go.sum", "go.work", "go.work.sum"):
    full = os.path.join(tree_real, extra)
    if os.path.isfile(full):
        files.add((extra, full))
outer = hashlib.sha256()
for rel, full in sorted(files):
    inner = hashlib.sha256()
    with open(full, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 16), b""):
            inner.update(chunk)
    outer.update(f"{rel}\0{inner.hexdigest()}\n".encode("utf-8"))
print(outer.hexdigest())
PY
}

apihost_version_m_revision() {
  local bin=$1
  local line
  line=$(go version -m "$bin" 2>/dev/null | grep -E $'^\tbuild\tvcs\.revision=' | head -n 1 || true)
  if [ -n "$line" ]; then
    printf '%s' "${line#$'\t'}"
    return 0
  fi
  line=$(go version -m "$bin" 2>/dev/null | grep -E $'^\tbuild\t-ldflags=' | head -n 1 || true)
  if [ -n "$line" ]; then
    printf 'vcs.revision=absent; %s' "${line#$'\t'}"
    return 0
  fi
  printf 'unavailable'
}

# prepare_apihost copies the harness source of TREE's package layout under a temporary package path
# inside TREE so it compiles against that revision's own internal packages without mutating
# committed source.
prepared_apihost_src_sha=""
prepared_apihost_rev=""
prepared_apihost_harness_src=""
prepare_apihost() {
  local tree=$1 commit=$2 out=$3 do_build=$4
  local pkg_dir pkg_name ldflags harness_src rc=0
  local people_pkg="$tree/packages/envoy/internal/dispatch/store/peoplestore" guard_pkg="$tree/packages/envoy/poolguard"
  prepared_apihost_src_sha=""
  prepared_apihost_rev=""
  prepared_apihost_harness_src=""
  if [ -d "$people_pkg" ] && [ -d "$guard_pkg" ]; then
    harness_src=$apihost_peoplestore_src
  elif [ ! -d "$people_pkg" ] && [ ! -d "$guard_pkg" ]; then
    harness_src=$apihost_store_src
  else
    fail "no API-host harness source matches revision $commit: it has one of internal/dispatch/store/peoplestore and poolguard but not the other, where main.go.txt needs neither and main_peoplestore.go.txt both"
  fi
  pkg_dir=$(mktemp -d "$tree/packages/envoy/cmd/apihost-harness-XXXXXXXX") ||
    fail "creating temporary API-host harness package under $tree failed"
  apihost_tmp_dirs+=("$pkg_dir")
  pkg_name=$(basename "$pkg_dir")
  cp "$harness_src" "$pkg_dir/main.go" || {
    rm -rf "$pkg_dir"
    fail "copying API-host harness source into $pkg_dir failed"
  }
  prepared_apihost_src_sha=$(go_package_source_sha256 "$tree" "./cmd/$pkg_name" "$pkg_dir") || rc=$?
  if [ "$rc" -eq 0 ] && [ "$do_build" = "1" ]; then
    ldflags="-X main.buildCommit=$commit -X github.com/sjawhar/envoy/internal/buildversion.commit=$commit"
    go -C "$tree/packages/envoy" build -ldflags "$ldflags" -o "$out" "./cmd/$pkg_name" || rc=$?
  fi
  rm -rf "$pkg_dir"
  [ "$rc" -eq 0 ] || fail "preparing API-host harness against revision $commit failed"
  prepared_apihost_rev=$(apihost_version_m_revision "$out")
  prepared_apihost_harness_src=$harness_src
}

if [ -z "$issuer_bin" ]; then
  issuer_bin="$work/bin/dev-oidc-issuer"
  go -C "$root/packages/envoy" build -o "$issuer_bin" ./cmd/dev-oidc-issuer ||
    fail "building ./cmd/dev-oidc-issuer failed"
else
  issuer_bin=$(abs_path "$issuer_bin")
fi

w_archive_sha="" b_archive_sha="" h_archive_sha=""
w_tree_id="" b_tree_id="" h_tree_id="" prestage_tree_id="" prod_w_seed_tree_id=""
historical_base_seed_tree_id="" historical_warning_seed_tree_id=""
w_tree="" b_tree="" h_tree=""
w_src_dir="" b_src_dir="" h_src_dir="" prestage_src_dir="" prod_w_seed_src_dir=""
historical_base_seed_src_dir="" historical_warning_seed_src_dir=""
w_apihost_src_sha="" b_apihost_src_sha="" h_apihost_src_sha=""
w_apihost_rev="" b_apihost_rev="" h_apihost_rev=""
w_apihost_harness_src="" b_apihost_harness_src="" h_apihost_harness_src=""
prestage_tree="" prestage_archive_sha="" prestage_src_sha="" prestage_rev=""
prod_w_seed_src_sha="" prod_w_seed_rev="" prod_w_seed_harness_src=""
historical_base_seed_tree="" historical_base_seed_archive_sha="" historical_base_seed_src_sha="" historical_base_seed_rev=""
historical_base_seed_listener_src_sha="" historical_base_seed_listener_rev=""
historical_warning_seed_tree="" historical_warning_seed_archive_sha="" historical_warning_seed_src_sha="" historical_warning_seed_rev=""
historical_warning_seed_listener_src_sha="" historical_warning_seed_listener_rev=""

if [ "$mode" = "complete" ] || [ "$mode" = "production" ]; then
  resolve_tree "head" "$dispatch_commit" "$work/trees/head"
  h_tree=$resolved_tree
  h_archive_sha=$resolved_archive_sha
  h_tree_id=$resolved_tree_id
  source_tree_of head "$dispatch_commit" "$h_tree"
  h_src_dir=$source_tree_dir
  if [ -z "$dispatch_bin" ]; then
    dispatch_bin="$work/bin/envoy-dispatch-head"
    # P is the production build, so production mode builds it as the release does, untagged.
    if [ "$mode" = "production" ]; then
      build_dispatch_bin "$h_tree" "$dispatch_commit" "$dispatch_bin"
    else
      build_dispatch_bin "$h_tree" "$dispatch_commit" "$dispatch_bin" testhooks
    fi
  else
    dispatch_bin=$(abs_path "$dispatch_bin")
  fi
  if [ -z "$listener_bin" ]; then
    listener_bin="$work/bin/envoy-listener-head"
    build_listener_bin "$h_tree" "$dispatch_commit" "$listener_bin"
  else
    listener_bin=$(abs_path "$listener_bin")
  fi
  if [ -z "$apihost_bin" ]; then
    apihost_bin="$work/bin/apihost-harness-head"
    prepare_apihost "$h_tree" "$dispatch_commit" "$apihost_bin" 1
  else
    apihost_bin=$(abs_path "$apihost_bin")
    prepare_apihost "$h_tree" "$dispatch_commit" "$apihost_bin" 0
  fi
  h_apihost_src_sha=$prepared_apihost_src_sha
  h_apihost_rev=$prepared_apihost_rev
  h_apihost_harness_src=$prepared_apihost_harness_src
  if [ -z "$dispatch_cli" ]; then
    dispatch_cli="$h_tree/packages/envoy-client/bin/dispatch.ts"
  fi
  [ -r "$dispatch_cli" ] || fail "DISPATCH_CLI=$dispatch_cli is not readable"
  dispatch_cli=$(abs_path "$dispatch_cli")
fi

if [ "$mode" = "complete" ]; then
  if [ "$base_commit" = "$dispatch_commit" ] && [ -z "$base_bin" ] && [ -z "$base_listener_bin" ] && [ -z "$base_apihost_bin" ]; then
    b_tree=$h_tree
    b_archive_sha=$h_archive_sha
    b_tree_id=$h_tree_id
    b_src_dir=$h_src_dir
    base_bin="$work/bin/envoy-dispatch-base"
    base_listener_bin="$work/bin/envoy-listener-base"
    base_apihost_bin="$work/bin/apihost-harness-base"
    cp "$dispatch_bin" "$base_bin"
    cp "$listener_bin" "$base_listener_bin"
    cp "$apihost_bin" "$base_apihost_bin"
    b_apihost_src_sha=$h_apihost_src_sha
    b_apihost_rev=$h_apihost_rev
    b_apihost_harness_src=$h_apihost_harness_src
    [ -n "$base_cli" ] || base_cli=$dispatch_cli
  else
    resolve_tree "base" "$base_commit" "$work/trees/base"
    b_tree=$resolved_tree
    b_archive_sha=$resolved_archive_sha
    b_tree_id=$resolved_tree_id
    source_tree_of base "$base_commit" "$b_tree"
    b_src_dir=$source_tree_dir
    if [ -z "$base_bin" ]; then
      base_bin="$work/bin/envoy-dispatch-base"
      build_dispatch_bin "$b_tree" "$base_commit" "$base_bin" testhooks
    else
      base_bin=$(abs_path "$base_bin")
    fi
    if [ -z "$base_listener_bin" ]; then
      base_listener_bin="$work/bin/envoy-listener-base"
      build_listener_bin "$b_tree" "$base_commit" "$base_listener_bin"
    else
      base_listener_bin=$(abs_path "$base_listener_bin")
    fi
    if [ -z "$base_apihost_bin" ]; then
      base_apihost_bin="$work/bin/apihost-harness-base"
      prepare_apihost "$b_tree" "$base_commit" "$base_apihost_bin" 1
    else
      base_apihost_bin=$(abs_path "$base_apihost_bin")
      prepare_apihost "$b_tree" "$base_commit" "$base_apihost_bin" 0
    fi
    b_apihost_src_sha=$prepared_apihost_src_sha
    b_apihost_rev=$prepared_apihost_rev
    b_apihost_harness_src=$prepared_apihost_harness_src
    if [ -z "$base_cli" ]; then
      base_cli="$b_tree/packages/envoy-client/bin/dispatch.ts"
    fi
  fi
  [ -r "$base_cli" ] || fail "BASE_CLI=$base_cli is not readable"
  base_cli=$(abs_path "$base_cli")
fi

if [ "$mode" = "complete" ] || [ "$mode" = "warning-only" ]; then
  resolve_tree "warning" "$warning_commit" "$work/trees/warning"
  w_tree=$resolved_tree
  w_archive_sha=$resolved_archive_sha
  w_tree_id=$resolved_tree_id
  source_tree_of warning "$warning_commit" "$w_tree"
  w_src_dir=$source_tree_dir
  if [ -z "$warning_bin" ]; then
    warning_bin="$work/bin/envoy-dispatch-warning"
    build_dispatch_bin "$w_tree" "$warning_commit" "$warning_bin" testhooks
  else
    warning_bin=$(abs_path "$warning_bin")
  fi
  if [ -z "$warning_listener_bin" ]; then
    warning_listener_bin="$work/bin/envoy-listener-warning"
    build_listener_bin "$w_tree" "$warning_commit" "$warning_listener_bin"
  else
    warning_listener_bin=$(abs_path "$warning_listener_bin")
  fi
  if [ -z "$warning_apihost_bin" ]; then
    warning_apihost_bin="$work/bin/apihost-harness-warning"
    prepare_apihost "$w_tree" "$warning_commit" "$warning_apihost_bin" 1
  else
    warning_apihost_bin=$(abs_path "$warning_apihost_bin")
    prepare_apihost "$w_tree" "$warning_commit" "$warning_apihost_bin" 0
  fi
  w_apihost_src_sha=$prepared_apihost_src_sha
  w_apihost_rev=$prepared_apihost_rev
  w_apihost_harness_src=$prepared_apihost_harness_src
  if [ -z "$warning_cli" ]; then
    warning_cli="$w_tree/packages/envoy-client/bin/dispatch.ts"
  fi
  [ -r "$warning_cli" ] || fail "WARNING_CLI=$warning_cli is not readable"
  warning_cli=$(abs_path "$warning_cli")
fi

if [ "$mode" = "complete" ] || [ "$mode" = "production" ]; then
  resolve_tree "prestage-seed" "$prestage_seed_commit" "$work/trees/prestage-seed"
  prestage_tree=$resolved_tree
  prestage_archive_sha=$resolved_archive_sha
  prestage_tree_id=$resolved_tree_id
  source_tree_of prestage-seed "$prestage_seed_commit" "$prestage_tree"
  prestage_src_dir=$source_tree_dir
  prestage_src_sha=$(go_package_source_sha256 "$prestage_tree" "./cmd/dispatch" "" testhooks) ||
    fail "hashing ./cmd/dispatch source at $prestage_seed_commit failed"
  if [ -z "$prestage_seed_bin" ]; then
    prestage_seed_bin="$work/bin/envoy-dispatch-prestage-seed"
    build_dispatch_bin "$prestage_tree" "$prestage_seed_commit" "$prestage_seed_bin" testhooks
  else
    prestage_seed_bin=$(abs_path "$prestage_seed_bin")
  fi
  prestage_rev=$(apihost_version_m_revision "$prestage_seed_bin")
fi

if [ "$mode" = "production" ]; then
  resolve_tree "warning-seed" "$warning_commit" "$work/trees/warning-seed"
  prod_w_seed_tree_id=$resolved_tree_id
  source_tree_of warning-seed "$warning_commit" "$resolved_tree"
  prod_w_seed_src_dir=$source_tree_dir
  if [ -z "$warning_apihost_bin" ]; then
    warning_apihost_bin="$work/bin/apihost-warning"
    prepare_apihost "$resolved_tree" "$warning_commit" "$warning_apihost_bin" 1
  else
    warning_apihost_bin=$(abs_path "$warning_apihost_bin")
    prepare_apihost "$resolved_tree" "$warning_commit" "$warning_apihost_bin" 0
  fi
  prod_w_seed_src_sha=$prepared_apihost_src_sha
  prod_w_seed_rev=$prepared_apihost_rev
  prod_w_seed_harness_src=$prepared_apihost_harness_src
fi

if [ "$mode" = "production" ]; then
  resolve_tree "historical-base-seed" "$historical_base_seed_commit" "$work/trees/historical-base-seed"
  historical_base_seed_tree=$resolved_tree
  historical_base_seed_archive_sha=$resolved_archive_sha
  historical_base_seed_tree_id=$resolved_tree_id
  source_tree_of historical-base-seed "$historical_base_seed_commit" "$historical_base_seed_tree"
  historical_base_seed_src_dir=$source_tree_dir
  if [ -z "$historical_base_seed_bin" ]; then
    historical_base_seed_bin="$work/bin/envoy-dispatch-historical-base-seed"
    build_dispatch_bin "$historical_base_seed_tree" "$historical_base_seed_commit" "$historical_base_seed_bin" testhooks
  else
    historical_base_seed_bin=$(abs_path "$historical_base_seed_bin")
  fi
  if [ -z "$historical_base_seed_listener_bin" ]; then
    historical_base_seed_listener_bin="$work/bin/envoy-listener-historical-base-seed"
    build_listener_bin "$historical_base_seed_tree" "$historical_base_seed_commit" "$historical_base_seed_listener_bin"
  else
    historical_base_seed_listener_bin=$(abs_path "$historical_base_seed_listener_bin")
  fi
  if [ -z "$historical_base_seed_cli" ]; then
    historical_base_seed_cli="$historical_base_seed_tree/packages/envoy-client/bin/dispatch.ts"
  fi
  [ -r "$historical_base_seed_cli" ] || fail "HISTORICAL_BASE_SEED_CLI=$historical_base_seed_cli is not readable"
  historical_base_seed_cli=$(abs_path "$historical_base_seed_cli")

  resolve_tree "historical-warning-seed" "$historical_warning_seed_commit" "$work/trees/historical-warning-seed"
  historical_warning_seed_tree=$resolved_tree
  historical_warning_seed_archive_sha=$resolved_archive_sha
  historical_warning_seed_tree_id=$resolved_tree_id
  source_tree_of historical-warning-seed "$historical_warning_seed_commit" "$historical_warning_seed_tree"
  historical_warning_seed_src_dir=$source_tree_dir
  if [ -z "$historical_warning_seed_bin" ]; then
    historical_warning_seed_bin="$work/bin/envoy-dispatch-historical-warning-seed"
    build_dispatch_bin "$historical_warning_seed_tree" "$historical_warning_seed_commit" "$historical_warning_seed_bin" testhooks
  else
    historical_warning_seed_bin=$(abs_path "$historical_warning_seed_bin")
  fi
  if [ -z "$historical_warning_seed_listener_bin" ]; then
    historical_warning_seed_listener_bin="$work/bin/envoy-listener-historical-warning-seed"
    build_listener_bin "$historical_warning_seed_tree" "$historical_warning_seed_commit" "$historical_warning_seed_listener_bin"
  else
    historical_warning_seed_listener_bin=$(abs_path "$historical_warning_seed_listener_bin")
  fi
  if [ -z "$historical_warning_seed_cli" ]; then
    historical_warning_seed_cli="$historical_warning_seed_tree/packages/envoy-client/bin/dispatch.ts"
  fi
  [ -r "$historical_warning_seed_cli" ] || fail "HISTORICAL_WARNING_SEED_CLI=$historical_warning_seed_cli is not readable"
  historical_warning_seed_cli=$(abs_path "$historical_warning_seed_cli")
  warning_bin=$historical_warning_seed_bin
  warning_listener_bin=$historical_warning_seed_listener_bin
  warning_cli=$historical_warning_seed_cli
  w_archive_sha=$historical_warning_seed_archive_sha
  w_tree_id=$historical_warning_seed_tree_id
  w_src_dir=$historical_warning_seed_src_dir
  w_apihost_src_sha=$prod_w_seed_src_sha
  w_apihost_rev=$prod_w_seed_rev
  w_apihost_harness_src=$prod_w_seed_harness_src
elif [ "$mode" = "complete" ]; then
  historical_base_seed_commit=$base_commit
  historical_base_seed_tree=$b_tree
  historical_base_seed_archive_sha=$b_archive_sha
  historical_base_seed_tree_id=$b_tree_id
  historical_base_seed_src_dir=$b_src_dir
  historical_base_seed_bin=$base_bin
  historical_base_seed_listener_bin=$base_listener_bin
  historical_base_seed_cli=$base_cli
  historical_warning_seed_commit=$warning_commit
  historical_warning_seed_tree=$w_tree
  historical_warning_seed_archive_sha=$w_archive_sha
  historical_warning_seed_tree_id=$w_tree_id
  historical_warning_seed_src_dir=$w_src_dir
  historical_warning_seed_bin=$warning_bin
  historical_warning_seed_listener_bin=$warning_listener_bin
  historical_warning_seed_cli=$warning_cli
fi

if [ "$mode" = "complete" ] || [ "$mode" = "production" ]; then
  historical_base_seed_src_sha=$(go_package_source_sha256 "$historical_base_seed_tree" "./cmd/dispatch" "" testhooks) ||
    fail "hashing ./cmd/dispatch source at $historical_base_seed_commit failed"
  historical_base_seed_listener_src_sha=$(go_package_source_sha256 "$historical_base_seed_tree" "./cmd/listener") ||
    fail "hashing ./cmd/listener source at $historical_base_seed_commit failed"
  historical_base_seed_rev=$(apihost_version_m_revision "$historical_base_seed_bin")
  historical_base_seed_listener_rev=$(apihost_version_m_revision "$historical_base_seed_listener_bin")
  historical_warning_seed_src_sha=$(go_package_source_sha256 "$historical_warning_seed_tree" "./cmd/dispatch" "" testhooks) ||
    fail "hashing ./cmd/dispatch source at $historical_warning_seed_commit failed"
  historical_warning_seed_listener_src_sha=$(go_package_source_sha256 "$historical_warning_seed_tree" "./cmd/listener") ||
    fail "hashing ./cmd/listener source at $historical_warning_seed_commit failed"
  historical_warning_seed_rev=$(apihost_version_m_revision "$historical_warning_seed_bin")
  historical_warning_seed_listener_rev=$(apihost_version_m_revision "$historical_warning_seed_listener_bin")
  for pair in \
    "HISTORICAL_BASE_SEED_BIN:$historical_base_seed_rev" \
    "HISTORICAL_BASE_SEED_LISTENER_BIN:$historical_base_seed_listener_rev" \
    "HISTORICAL_WARNING_SEED_BIN:$historical_warning_seed_rev" \
    "HISTORICAL_WARNING_SEED_LISTENER_BIN:$historical_warning_seed_listener_rev"; do
    [ "${pair#*:}" != "unavailable" ] ||
      fail "${pair%%:*} has no go version -m revision or build flags"
  done
fi

build_seconds=$((SECONDS - build_start))

# Write immutable build & input manifest.
manifest="$work/manifest.json"
python3 - "$manifest" \
  "$mode" "$compat_list_version" "$checkout_head" "$incorporated_main" "$dev_selector" "$base_equals_head_dev_mode" \
  "$shard" "$head_commit" "$checkout_tree" "$work" "$expected_tested_main" \
  "$warning_commit" "$warning_bin" "$warning_listener_bin" "$warning_cli" "$w_archive_sha" "$w_tree_id" "$warning_apihost_bin" "$w_apihost_src_sha" "$w_apihost_rev" \
  "$base_commit" "$base_bin" "$base_listener_bin" "$base_cli" "$b_archive_sha" "$b_tree_id" "$base_apihost_bin" "$b_apihost_src_sha" "$b_apihost_rev" \
  "$dispatch_commit" "$dispatch_bin" "$listener_bin" "$dispatch_cli" "$h_archive_sha" "$h_tree_id" "$apihost_bin" "$h_apihost_src_sha" "$h_apihost_rev" \
  "$prestage_seed_commit" "$prestage_archive_sha" "$prestage_tree_id" "$prestage_seed_bin" "$prestage_src_sha" "$prestage_rev" \
  "$historical_base_seed_commit" "$historical_base_seed_archive_sha" "$historical_base_seed_tree_id" "$historical_base_seed_bin" "$historical_base_seed_src_sha" "$historical_base_seed_rev" \
  "$historical_base_seed_listener_bin" "$historical_base_seed_listener_src_sha" "$historical_base_seed_listener_rev" "$historical_base_seed_cli" \
  "$historical_warning_seed_commit" "$historical_warning_seed_archive_sha" "$historical_warning_seed_tree_id" "$historical_warning_seed_bin" "$historical_warning_seed_src_sha" "$historical_warning_seed_rev" \
  "$historical_warning_seed_listener_bin" "$historical_warning_seed_listener_src_sha" "$historical_warning_seed_listener_rev" "$historical_warning_seed_cli" \
  "$w_apihost_harness_src" "$b_apihost_harness_src" "$h_apihost_harness_src" "$issuer_bin" "$build_seconds" "$go_test_timeout" "$difference_inventory" \
  "$w_src_dir" "$b_src_dir" "$h_src_dir" "$prestage_src_dir" "$historical_base_seed_src_dir" "$historical_warning_seed_src_dir" <<'PY'
import hashlib, json, os, sys

def sha(path):
    if not path or not os.path.isfile(path):
        return ""
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 16), b""):
            h.update(chunk)
    return h.hexdigest()

(out, mode, compat, head, inc_main, dev_sel, base_eq_head,
 shard, head_commit, checkout_tree, work_dir, expected_main,
 w_c, w_d, w_l, w_cli, w_arch, w_tree, w_ah, w_ah_src, w_ah_rev,
 b_c, b_d, b_l, b_cli, b_arch, b_tree, b_ah, b_ah_src, b_ah_rev,
 h_c, h_d, h_l, h_cli, h_arch, h_tree, h_ah, h_ah_src, h_ah_rev,
 pre_c, pre_arch, pre_tree, pre_bin, pre_src, pre_rev,
 hb_c, hb_arch, hb_tree, hb_bin, hb_src, hb_rev, hb_listener, hb_listener_src, hb_listener_rev, hb_cli,
 hw_c, hw_arch, hw_tree, hw_bin, hw_src, hw_rev, hw_listener, hw_listener_src, hw_listener_rev, hw_cli,
 w_ah_harness, b_ah_harness, h_ah_harness, issuer, build_s, go_timeout, diff_inventory,
 w_src_dir, b_src_dir, h_src_dir, pre_src_dir, hb_src_dir, hw_src_dir) = sys.argv[1:]

def role_obj(commit, dbin, lbin, cli, arch, tree, src_dir, ah_bin, ah_src_sha, ah_rev, ah_harness):
    if not commit or not dbin:
        return None
    return {
        "commit": commit,
        "archive_source": arch,
        "source_tree": tree,
        "source_tree_dir": src_dir,
        "dispatch_bin": dbin,
        "dispatch_sha256": sha(dbin),
        "listener_bin": lbin,
        "listener_sha256": sha(lbin),
        "cli_path": cli,
        "cli_sha256": sha(cli),
        "apihost_harness": {
            "label": f"api-host harness against revision {commit} (not cmd/dispatch, not serving image)",
            "source_sha256": ah_src_sha,
            "harness_bytes_sha256": sha(ah_harness),
            "executable_path": ah_bin,
            "executable_sha256": sha(ah_bin),
            "go_version_m_revision": ah_rev,
        },
    }

def prestage_seeder_obj():
    if not pre_bin:
        return None
    return {
        "label": f"pre-first-stage seeding build (normal cmd/dispatch at {pre_c}; isolated fixture DB writer only, not W/B/H/P, not serving proof)",
        "commit": pre_c,
        "archive_source": pre_arch,
        "source_tree": pre_tree,
        "source_tree_dir": pre_src_dir,
        "source_sha256": pre_src,
        "harness_bytes_sha256": None,
        "executable_path": pre_bin,
        "executable_sha256": sha(pre_bin),
        "go_version_m_revision": pre_rev,
    }

def native_seeder_obj(name, commit, arch, tree, src_dir, dbin, src, rev, listener, listener_src, listener_rev, cli):
    if not dbin:
        return None
    return {
        "label": f"historical {name} native seeding build (normal cmd/dispatch at {commit}; isolated fixture DB writer only, not a compared role, not serving proof)",
        "commit": commit,
        "archive_source": arch,
        "source_tree": tree,
        "source_tree_dir": src_dir,
        "package": "./cmd/dispatch",
        "source_sha256": src,
        "harness_bytes_sha256": None,
        "executable_path": dbin,
        "executable_sha256": sha(dbin),
        "go_version_m_revision": rev,
        "native_listener": {
            "commit": commit,
            "archive_source": arch,
            "source_tree": tree,
            "package": "./cmd/listener",
            "source_sha256": listener_src,
            "executable_path": listener,
            "executable_sha256": sha(listener),
            "go_version_m_revision": listener_rev,
        },
        "cli": {
            "commit": commit,
            "path": cli,
            "sha256": sha(cli),
        },
    }

doc = {
    "mode": mode,
    "non_proof_dev_selector": dev_sel,
    "base_equals_head_dev_mode": base_eq_head == "true",
    "w_to_b_compatibility_list": compat,
    "checkout_head": head,
    "head_commit": head_commit,
    "checkout_tree": checkout_tree,
    "incorporated_main": inc_main,
    "expected_tested_main": expected_main or None,
    "shard": shard or None,
    "work_dir": work_dir,
    "build_seconds": int(build_s),
    "go_test_timeout": go_timeout,
    "difference_inventory": diff_inventory or None,
    "issuer_sha256": sha(issuer),
    "roles": {
        "W": role_obj(w_c, w_d, w_l, w_cli, w_arch, w_tree, w_src_dir, w_ah, w_ah_src, w_ah_rev, w_ah_harness),
        "B": role_obj(b_c, b_d, b_l, b_cli, b_arch, b_tree, b_src_dir, b_ah, b_ah_src, b_ah_rev, b_ah_harness),
        "H_or_P": role_obj(h_c, h_d, h_l, h_cli, h_arch, h_tree, h_src_dir, h_ah, h_ah_src, h_ah_rev, h_ah_harness),
    },
    "seeding_builds": {
        "pre_first_stage_dispatch": prestage_seeder_obj(),
        "historical_base_dispatch": native_seeder_obj("base", hb_c, hb_arch, hb_tree, hb_src_dir, hb_bin, hb_src, hb_rev, hb_listener, hb_listener_src, hb_listener_rev, hb_cli),
        "historical_warning_dispatch": native_seeder_obj("warning", hw_c, hw_arch, hw_tree, hw_src_dir, hw_bin, hw_src, hw_rev, hw_listener, hw_listener_src, hw_listener_rev, hw_cli),
    },
}
with open(out, "w", encoding="utf-8") as f:
    json.dump(doc, f, indent=2, sort_keys=True)
    f.write("\n")
PY
note "build completed in ${build_seconds}s; manifest sha256=$(file_sha256 "$manifest")"
pass

# summarize_cases LOG SUMMARY RUN SELECTOR SHARD TEST_SECONDS writes to SUMMARY the TEST_SECONDS go
# test ran, a timed-out shard's included, so a split of the shards rests on a measurement; and the
# cases the go test log LOG started, in all and under each closure family's subtest paths, with how
# many of those passed and failed, and prints one line per family. A case is a leaf subtest two or
# more levels below TestIdentifierRefusalsLive: a subtest that runs others groups cases, and a
# family's own subtest (r4, reads) starts even where the selector matches none of its cases. A
# subtest named w-seed is no case: the harness seeds a case before it runs, in a subtest named along
# the case's own path, so its parent is the case, with that parent's own result, where that parent
# ran as a subtest (a seed named "<state>/w-seed" in one t.Run has no such parent). Cases are read
# from the RUN lines, since a run go test ends at its timeout prints no result line. It also writes
# the seconds of each subtest one or two levels below TestIdentifierRefusalsLive that printed its
# result line, a family's and each of its entries' or cases', so a split rests on where time went.
summarize_cases() {
  python3 - "$@" <<'PY'
import json, re, sys

log, out, run, selector, shard, test_seconds = sys.argv[1:]
top = "TestIdentifierRefusalsLive/"
# The subtest paths below TestIdentifierRefusalsLive/ that run each coverage closure's cases: the
# harness's refusal-build phase, its family names (registerIdentifierFamily) and its R4 case names
# (registerR4Case).
families = (
    ("G2", ["refusal-build/"]),
    ("G3", ["mixed-build/"]),
    ("G4", ["keyed/legacy-refusal-replay/"]),
    ("G5", ["reads/"]),
    ("G6", ["delivery-acceptance-controls/", "own-session-subscriber-controls/", "reply-controls/"]),
    ("G7", ["r4/target-read/", "r4/github/"]),
    ("G8", ["r4/outputs/"]),
    ("G9", ["r4/refusal/not-removable/"]),
)
started, results, seconds = set(), {}, {}
with open(log, encoding="utf-8", errors="replace") as f:
    for line in f:
        if m := re.match(r"=== RUN +(\S+)\s*$", line):
            started.add(m[1])
        elif m := re.match(r" *--- (PASS|FAIL|SKIP): (\S+) \(([0-9.]+)s\)", line):
            results[m[2]] = m[1]
            seconds[m[2]] = float(m[3])
seeds = {name for name in started if name.endswith("/w-seed")}
runs = started - seeds
parents = {name[:i] for name in runs for i, ch in enumerate(name) if ch == "/"}
cases = (runs - parents) | ({name[: -len("/w-seed")] for name in seeds} & started)
cases = [name for name in cases if name.startswith(top) and name.count("/") >= 2]
summary = dict(
    go_test_run=run,
    non_proof_dev_selector=selector or None,
    shard=shard or None,
    test_seconds=int(test_seconds),
    cases_started=len(cases),
    families={},
    subtest_seconds={name[len(top):]: s for name, s in sorted(seconds.items()) if name.startswith(top) and name.count("/") <= 2},
)
for family, prefixes in families:
    mine = [name for name in cases if name[len(top):].startswith(tuple(prefixes))]
    counts = {
        "prefixes": prefixes,
        "started": len(mine),
        "passed": sum(results.get(name) == "PASS" for name in mine),
        "failed": sum(results.get(name) == "FAIL" for name in mine),
    }
    summary["families"][family] = counts
    print(f"   {family} {' '.join(prefixes)}: {counts['started']} cases started, {counts['passed']} passed, {counts['failed']} failed")
for name, s in summary["subtest_seconds"].items():
    if "/" not in name:
        print(f"   {name}: {s:.1f}s")
with open(out, "w", encoding="utf-8") as f:
    json.dump(summary, f, indent=2, sort_keys=True)
    f.write("\n")
print(f"   {len(cases)} cases started in all; run summary {out}")
PY
}

begin tests
test_start=$SECONDS
log=$work/go-test.log
run_summary=${evidence_dir:-$work/evidence}/run-summary.json
status=0
if [ -n "$dev_selector" ]; then
  run=$dev_selector
else
  run="^TestIdentifierRefusalsLive\$"
fi
# A record left from an earlier run would take this run's verdict, and a run summary its counts.
[ -z "$evidence_dir" ] || rm -f "$evidence_dir/$shard_record_name" "$run_summary"
start_progress

(
  export_test_database_url() {
    local -
    set +x
    export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
  }
  export_test_database_url
  IDENTIFIER_REFUSALS_E2E_MODE="$mode" \
    IDENTIFIER_REFUSALS_E2E_DISPATCH_BIN="$dispatch_bin" \
    IDENTIFIER_REFUSALS_E2E_DISPATCH_COMMIT="$dispatch_commit" \
    IDENTIFIER_REFUSALS_E2E_DISPATCH_CLI="$dispatch_cli" \
    IDENTIFIER_REFUSALS_E2E_BASE_BIN="$base_bin" \
    IDENTIFIER_REFUSALS_E2E_BASE_COMMIT="$base_commit" \
    IDENTIFIER_REFUSALS_E2E_BASE_CLI="$base_cli" \
    IDENTIFIER_REFUSALS_E2E_WARNING_BIN="$warning_bin" \
    IDENTIFIER_REFUSALS_E2E_WARNING_COMMIT="$warning_commit" \
    IDENTIFIER_REFUSALS_E2E_WARNING_CLI="$warning_cli" \
    IDENTIFIER_REFUSALS_E2E_LISTENER_BIN="$listener_bin" \
    IDENTIFIER_REFUSALS_E2E_BASE_LISTENER_BIN="$base_listener_bin" \
    IDENTIFIER_REFUSALS_E2E_WARNING_LISTENER_BIN="$warning_listener_bin" \
    IDENTIFIER_REFUSALS_E2E_W_APIHOST_BIN="$warning_apihost_bin" \
    IDENTIFIER_REFUSALS_E2E_B_APIHOST_BIN="$base_apihost_bin" \
    IDENTIFIER_REFUSALS_E2E_H_APIHOST_BIN="$apihost_bin" \
    IDENTIFIER_REFUSALS_E2E_PRESTAGE_SEED_BIN="$prestage_seed_bin" \
    IDENTIFIER_REFUSALS_E2E_PRESTAGE_SEED_COMMIT="$prestage_seed_commit" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_BASE_SEED_BIN="$historical_base_seed_bin" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_BASE_SEED_COMMIT="$historical_base_seed_commit" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_BASE_SEED_LISTENER_BIN="$historical_base_seed_listener_bin" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_BASE_SEED_CLI="$historical_base_seed_cli" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_WARNING_SEED_BIN="$historical_warning_seed_bin" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_WARNING_SEED_COMMIT="$historical_warning_seed_commit" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_WARNING_SEED_LISTENER_BIN="$historical_warning_seed_listener_bin" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_WARNING_SEED_CLI="$historical_warning_seed_cli" \
    IDENTIFIER_REFUSALS_E2E_HEAD_TREE="$h_src_dir" \
    IDENTIFIER_REFUSALS_E2E_HEAD_TREE_ID="$h_tree_id" \
    IDENTIFIER_REFUSALS_E2E_BASE_TREE="$b_src_dir" \
    IDENTIFIER_REFUSALS_E2E_BASE_TREE_ID="$b_tree_id" \
    IDENTIFIER_REFUSALS_E2E_WARNING_TREE="${w_src_dir:-$prod_w_seed_src_dir}" \
    IDENTIFIER_REFUSALS_E2E_WARNING_TREE_ID="${w_tree_id:-$prod_w_seed_tree_id}" \
    IDENTIFIER_REFUSALS_E2E_PRESTAGE_SEED_TREE="$prestage_src_dir" \
    IDENTIFIER_REFUSALS_E2E_PRESTAGE_SEED_TREE_ID="$prestage_tree_id" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_BASE_SEED_TREE="$historical_base_seed_src_dir" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_BASE_SEED_TREE_ID="$historical_base_seed_tree_id" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_WARNING_SEED_TREE="$historical_warning_seed_src_dir" \
    IDENTIFIER_REFUSALS_E2E_HISTORICAL_WARNING_SEED_TREE_ID="$historical_warning_seed_tree_id" \
    IDENTIFIER_REFUSALS_E2E_ISSUER_BIN="$issuer_bin" \
    IDENTIFIER_REFUSALS_E2E_EVIDENCE_DIR="${evidence_dir:-$work/evidence}" \
    IDENTIFIER_REFUSALS_E2E_MANIFEST="$manifest" \
    IDENTIFIER_REFUSALS_E2E_DEV_SELECTOR="$dev_selector" \
    IDENTIFIER_REFUSALS_E2E_CAPTURE_MEASURE="$capture_measure" \
    IDENTIFIER_REFUSALS_E2E_SHARD="$shard" \
    IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY="$difference_inventory" \
    IDENTIFIER_REFUSALS_PRIVATE_ANSWERS="$private_answers" \
    TMPDIR="$work/tmp" \
    go -C "$root/packages/envoy" test -tags e2e -count=1 -v -timeout "$go_test_timeout" -run "$run" ./cmd/dispatch
) 2>&1 | tee "$log" || status=$?
stop_progress

test_seconds=$((SECONDS - test_start))
failed=$(sed -n 's/^ *--- FAIL: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
skipped=$(sed -n 's/^ *--- SKIP: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
passed_count=$(grep -c '^  *--- PASS: ' "$log" || true)
mkdir -p "${run_summary%/*}"
summarize_cases "$log" "$run_summary" "$run" "$dev_selector" "$shard" "$test_seconds"
cases_started=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["cases_started"])' "$run_summary")

if [ -n "$difference_inventory" ]; then
  if [ -f "$difference_inventory/summary.json" ]; then
    note "difference inventory summary sha256=$(file_sha256 "$difference_inventory/summary.json")"
    python3 - "$difference_inventory/summary.json" <<'PY'
import json, sys

with open(sys.argv[1], encoding="utf-8") as f:
    s = json.load(f)
groups = s.get("difference_groups") or []
print(f"   difference inventory: {s['w_to_b_comparisons']} W-to-B comparisons, {s['unexplained_differences']} unexplained differences in {len(groups)} groups; "
      f"{s['cases_compared']} cases compared, {s['cases_not_compared']} not compared {json.dumps(s['not_compared_by_reason'], sort_keys=True)}")
failed_by_family = s["failed_before_comparison_by_family"]
print("   families not complete, by cases that failed before comparison: "
      f"{' '.join(f'{family}={n}' for family, n in sorted(failed_by_family.items())) or 'none'}")
compat = s["compat_rule_failures"]
print(f"   compat-rule failures: {len(compat)} texts")
for f in compat:
    families = " ".join(f"{family}={n}" for family, n in sorted(f["cases_by_family"].items()))
    print(f"   compat-rule failure {f['rule']} message_sha256={f['message_sha256']}: {f['count']} records in {f['case_count']} cases; "
          f"cases by family {families}; text {json.dumps(f['message'])}")
print(f"   uncompared areas: {s['cases_with_uncompared_areas']} cases; "
      f"cases by area={json.dumps(s['cases_by_uncompared_area'], sort_keys=True)}; "
      f"comparisons by area={json.dumps(s['comparisons_by_uncompared_area'], sort_keys=True)}; "
      "these areas are not no-difference evidence")
print(f"   compared areas: cases by area={json.dumps(s['cases_by_area_compared'], sort_keys=True)}; "
      f"{s['comparisons_without_label']} W-to-B comparisons without a label")
for mode, m in sorted(s["modes"].items()):
    print(f"   {mode}: {m['comparisons']} comparisons in {m['cases']} cases, {m['differences']} differences; "
          f"uncompared areas: {m['cases_with_uncompared_areas']} cases; "
          f"cases by area={json.dumps(m['cases_by_uncompared_area'], sort_keys=True)}; "
          f"comparisons by area={json.dumps(m['comparisons_by_uncompared_area'], sort_keys=True)}; "
          f"compared areas: cases by area={json.dumps(m['cases_by_area_compared'], sort_keys=True)}; "
          f"{m['comparisons_without_label']} comparisons without a label")
print(f"   comparator controls (counted in no mode): {json.dumps(s['controls_by_mode'], sort_keys=True)}")
mixed = s["mixed_build"]
mixed_failed = failed_by_family.get("mixed-build", 0)
print(f"   mixed-build: {mixed['cases_compared']} cases compared, {mixed_failed} failed before comparison"
      f"{'; not complete' if mixed_failed else ''}")
for entry, compared in sorted(mixed["entries"].items()):
    print(f"   mixed-build entry {entry}: {compared} compared")
for g in groups[:40]:
    left, right = g["left"], g["right"]
    print(f"   difference group count={g['count']} cases={g['case_count']} area={g['area']} kind={g['kind']} location={g['location_group']} detail={g['detail']!r} "
          f"W={left.get('class', '-')}/{left.get('type', '-')} B={right.get('class', '-')}/{right.get('type', '-')}")
PY
  else
    note "difference inventory wrote no summary.json (the test ended before its last cleanup); differences.jsonl, comparisons.jsonl and cases.jsonl hold the records written before the stop"
  fi
fi

[ -z "$failed" ] || fail "tests failed (go test exited $status)"
[ -z "$skipped" ] || fail "subtests were skipped, so their steps were not proved"
selector="-run '$run'"
[ -z "$dev_selector" ] || selector="the development selector IDENTIFIER_REFUSALS_GO_TEST_RUN '$dev_selector'"
[ -z "$shard" ] || selector="shard $shard (-run '$run')"
if grep -Eq '^testing: warning: no tests to run$|\[no tests to run\]$' "$log"; then
  fail "$selector matched no case: go test printed no tests to run (-run splits a pattern into levels only at slashes outside parentheses)"
fi
[ "$cases_started" -gt 0 ] ||
  fail "$selector started no case: no leaf subtest two or more levels below TestIdentifierRefusalsLive started (go test exited $status)"
missing=$(go_tests_passed "$log" "${tests[@]}") ||
  fail "$missing printed no --- PASS line (go test exited $status)"
[ "$status" -eq 0 ] || fail "go test exited $status with no subtest failed"
pass
run_end
