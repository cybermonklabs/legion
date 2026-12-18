#!/usr/bin/env bash
# Real daemon, scratch Dispatch, PostgreSQL and private JetStream; no Docker or cluster.
# Keep the original three live scenarios, all five complete reference entries, and compiled
# production-only controls. Only the RPC agents and the documented runtime/API boundaries are
# stand-ins. Prebuilt programs must come from this checkout; mutations touch one owned copy only.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
for input in \
  LEGION_E2E_ADMISSION_DISPATCH_BIN:"${LEGION_E2E_ADMISSION_DISPATCH_BIN:-}" \
  ADMISSION_CONTINUATION_DRIVER:"${ADMISSION_CONTINUATION_DRIVER:-}" \
  LEGION_E2E_ADMISSION_CURRENT_BIN:"${LEGION_E2E_ADMISSION_CURRENT_BIN:-}" \
  LEGION_E2E_ADMISSION_OMP_STANDIN:"${LEGION_E2E_ADMISSION_OMP_STANDIN:-}" \
  LEGION_E2E_NATS_BIN:"${LEGION_E2E_NATS_BIN:-}"; do
  if [ -n "${input#*:}" ] && [ ! -x "${input#*:}" ]; then
    echo "FAIL prerequisites: ${input%%:*} is not executable" >&2
    exit 2
  fi
done
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/report-port.sh
. "$root/scripts/e2e/lib/report-port.sh"
# shellcheck source-path=SCRIPTDIR source=../../.github/scripts/ci-tools.sh
. "$root/.github/scripts/ci-tools.sh"

proof_evidence=${ADMISSION_CONTINUATION_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-admission-continuation-evidence.XXXXXXXX")}
mkdir -p "$proof_evidence"
proof_evidence=$(cd "$proof_evidence" && pwd)
proof_started=$SECONDS
proof_work=''
reference_pid=''
command_status=0
export GOMAXPROCS=${GOMAXPROCS:-2}
# All builds are serial and share the caller's cache, including the one stable mutation tree.
export GOFLAGS="${GOFLAGS:-} -p=1"

admission_finish() {
  local status=$? verdict_status=0 elapsed=$((SECONDS - proof_started))
  if [ -n "$reference_pid" ]; then
    kill -TERM "$reference_pid" 2>/dev/null || true
    wait "$reference_pid" 2>/dev/null || true
  fi
  release_nats_host
  [ -z "$proof_work" ] || rm -rf -- "$proof_work"
  printf 'total\t%s\t%s\n' "$status" "$elapsed" >>"$proof_evidence/durations.tsv"
  { (run_verdict "$status" \
    "admission continuation e2e: PASS in ${elapsed}s (evidence: $proof_evidence)" \
    "admission continuation e2e: FAIL at $check after ${elapsed}s (evidence: $proof_evidence)") 2>&3 ||
    verdict_status=$?; } 3>&2 2>/dev/null
  transcript_close
  exit "$verdict_status"
}

# Record the producer/test's raw exit separately from tee's. Callers judge it explicitly, so an
# expected control exit never disables errexit around the rest of a composite proof.
run_recorded() {
  local log=$1 command_started=$SECONDS
  local statuses=()
  shift
  { printf 'command:'; printf ' %q' "$@"; printf '\n'; } | tee -a "$proof_evidence/commands.log"
  set +e
  "$@" 2>&1 | tee "$log"
  statuses=("${PIPESTATUS[@]}")
  set -e
  command_status=${statuses[0]}
  printf '%s\t%s\t%s\n' "${log#"$proof_evidence/"}" "$command_status" "$((SECONDS - command_started))" \
    >>"$proof_evidence/durations.tsv"
  printf 'exit: %s; tee: %s; duration: %ss; log: %s\n' \
    "$command_status" "${statuses[1]}" "$((SECONDS - command_started))" "$log" | tee -a "$proof_evidence/commands.log"
  [ "${statuses[1]}" -eq 0 ] || fail "could not keep the complete command log $log"
}

build_input() {
  local name=$1
  shift
  run_recorded "$proof_evidence/build-$name.log" "$@"
  [ "$command_status" -eq 0 ] || fail "$name did not build; see $proof_evidence/build-$name.log"
}

# Use the existing driver builder at the same scratch source path for every build.
build_scratch_driver() {
  (
    set -e
    root=$source_root
    # Keep the builder's exact Go command in its build log, without tracing any fixture input.
    set -x
    build_daemon_driver "$1"
  )
}

# live_daemon_proof owns an EXIT trap and calls run_end LAST. Its mark must stay in this
# subshell: nothing after the original proof can inherit a whole-script success mark.
run_live_baseline() {
  (
    set -e
    export LEGION_E2E_ADMISSION_EVIDENCE_DIR="$proof_evidence/live"
    live_daemon_proof 'admission continuation live scenarios' admission-continuation TestAdmissionContinuationLive \
      "$proof_evidence/live" "${ADMISSION_CONTINUATION_TIMEOUT:-20m}" "$baseline_driver"
  )
}

start_reference_broker() {
  local client_port='' monitor_port=''
  claim_nats_host "$proof_work/bin" || fail "could not claim the reference broker's loopback address"
  # An explicit monitor address prevents an HTTP listener on a wildcard address. Both ports
  # are kernel-assigned and read only after the server has bound them.
  python3 - "$proof_work/reference-nats.json" "$nats_host" "$proof_work/reference-store" <<'PY'
import json
import sys
from pathlib import Path

path, host, store = sys.argv[1:]
Path(path).write_text(json.dumps({"host": host, "port": -1, "http": f"{host}:-1",
                                "jetstream": {"store_dir": store}}) + "\n")
PY
  printf 'command: %q --config %q\n' "$LEGION_E2E_NATS_BIN" "$proof_work/reference-nats.json" \
    >>"$proof_evidence/commands.log"
  "$LEGION_E2E_NATS_BIN" --config "$proof_work/reference-nats.json" >"$proof_evidence/reference-nats.log" 2>&1 &
  reference_pid=$!
  for _ in $(seq 1 120); do
    if grep -q 'Server is ready' "$proof_evidence/reference-nats.log" &&
      reported_port "$proof_evidence/reference-nats.log" 'Listening for client connections on [^ ]*:' client_port &&
      reported_port "$proof_evidence/reference-nats.log" 'Starting http monitor on [^ ]*:' monitor_port; then
      break
    fi
    kill -0 "$reference_pid" 2>/dev/null || fail "the reference broker exited; see reference-nats.log"
    sleep 0.5
  done
  [ -n "$client_port" ] && [ -n "$monitor_port" ] || fail "the reference broker reported no ready client/monitor pair within 60s"
  export LEGION_TEST_NATS_URL="nats://$nats_host:$client_port"
  export LEGION_TEST_NATS_MONITOR_URL="http://$nats_host:$monitor_port"
  printf 'LEGION_TEST_NATS_URL=%s\nLEGION_TEST_NATS_MONITOR_URL=%s\npid=%s\n' \
    "$LEGION_TEST_NATS_URL" "$LEGION_TEST_NATS_MONITOR_URL" "$reference_pid" | tee "$proof_evidence/reference-broker.txt"
}

# Read the fixture's own structured disagreement, not a generic nonzero or a phase timeout.
# The required subtest results also keep both boards, all inheritance variants, and both
# progress families in the selection. Nothing changes the Go comparison or its expected result.
judge_reference() {
  python3 - "$@" <<'PY'
import json
import re
import sys
from pathlib import Path

log_path, test, fault, raw_status = sys.argv[1:]
text = Path(log_path).read_text()
lines = text.splitlines()
status = int(raw_status)
order = "TestAdmissionReferenceSelectsHighestEligibleFirst"
inheritance = "TestAdmissionReferenceInheritsTransitiveRankAndRemovesIt"
continuation = "TestAdmissionReferenceContinuesStartedRunWithoutNewAdmission"
restart = "TestAdmissionReferenceContinuationSurvivesProcessRestart"
progress = "TestAdmissionReferenceCompletesAcyclicWorkAtFiniteCapacity"
variants = {
    order: ["reverse-filing-order", "middle-filed-first"],
    inheritance: ["inherited", "link-removed", "lender-finished"],
    continuation: [], restart: [],
    progress: ["parent-child-chain", "cross-dependency-chain"],
    "TestAdmissionContinuationLive": [],
}
required = {test, *(f"{test}/{name}" for name in variants[test])}
pass_results = [m.group(1) for m in re.finditer(r"(?m)^\s*--- PASS: (\S+) \(", text)]
passed = set(pass_results)
failed = [m.group(1) for m in re.finditer(r"(?m)^\s*--- FAIL: (\S+) \(", text)]
records = []
for line in lines:
    if "model disagreement: " in line:
        records.append(json.loads(line.split("model disagreement: ", 1)[1]))

def refuse(message):
    raise SystemExit(f"not an admission proof result: {message}; see {log_path}")

if re.search(r"(?m)^\s*--- SKIP:|^panic:|^fatal error:|test timed out|\[no tests to run\]|FAIL setup|SQLSTATE", text):
    refuse("skip, panic, timeout, empty selection, setup or SQL failure")
if not fault:
    if status != 0 or failed or records or not required <= passed or lines.count("PASS") != 1:
        refuse(f"incomplete baseline: raw exit {status}, missing {sorted(required - passed)}, failures {failed}")
    print(f"complete baseline: {test}; raw exit 0; every required entry passed without a skip")
    raise SystemExit(0)

expected = {}
expected_barriers = {}
if fault == "reverse-shared-rank":
    for variant, winner in [("reverse-filing-order", "p3"), ("middle-filed-first", "p1")]:
        expected[f"{order}/{variant}"] = {
            "family": "admission-highest-eligible-first", "kind": "ordinary-grant-order",
            "state": "2", "action": "free-initial-capacity", "step": "free-initial-capacity",
            "expected": f"occupant,{winner}", "actual": "occupant,p0",
            "expected_order": f"occupant,{winner}", "actual_order": "occupant,p0", "grant_index": "1",
        }
elif fault in ("drop-transitive-rank-read", "drop-transitive-rank-propagation"):
    if test != inheritance:
        refuse("a transitive-rank control must run the complete inheritance entry")
    expected[f"{inheritance}/inherited"] = {
        "family": "admission-transitive-rank", "kind": "ordinary-grant-order", "state": "3",
        "action": "free-initial-capacity", "step": "free-initial-capacity",
        "expected": "occupant,prerequisite", "actual": "occupant,rival",
        "expected_order": "occupant,prerequisite", "actual_order": "occupant,rival", "grant_index": "1",
    }
    if fault == "drop-transitive-rank-read":
        expected_barriers[f"{inheritance}/lender-finished"] = {
            "kind": "older-request-freshness-refusal",
            "diagnostic_pattern": (
                r"    admission_reference_inheritance_test\.go:[1-9][0-9]*: "
                r"observe the completed fact/rank barrier: no fresh valid rank read after the scripted fact: "
                r"\{Decision:0x[0-9a-f]*[1-9a-f][0-9a-f]* Unread:<nil>\}"
            ),
        }
elif fault == "require-free-slot-for-continuation":
    action = {continuation: "answer-person-ask", restart: "finish-prerequisite-after-restart"}[test]
    expected[test] = {"family": "admission-continuation", "kind": "holder-transition", "state": "2",
                      "action": action, "step": action}
elif fault == "parent-holds-child-capacity":
    expected[f"{progress}/parent-child-chain"] = {
        "family": "admission-bounded-progress", "kind": "holder-transition", "state": "1",
        "action": "release-first-child", "step": "release-first-child",
    }
else:
    refuse(f"unknown compiled control {fault}")
for fields in expected.values():
    if fields["kind"] == "holder-transition":
        fields.update(expected="took one of the cap's slots", actual="neither took a slot nor gave one back")
Path(log_path).with_name("intended-disagreements.json").write_text(json.dumps(expected, indent=2) + "\n")
Path(log_path).with_name("intended-barrier-refusals.json").write_text(json.dumps(expected_barriers, indent=2) + "\n")
expected_failures = {test, *expected, *expected_barriers}
if (status != 1 or set(failed) != expected_failures or len(failed) != len(expected_failures)
        or not any(line.startswith(f"--- FAIL: {test} (") for line in lines) or lines.count("FAIL") != 1):
    refuse(f"control needs raw exit 1 and only {sorted(expected_failures)}; got exit {status}, failures {failed}")
if not required - expected_failures <= passed:
    refuse(f"the unaffected variants did not complete: {sorted(required - expected_failures - passed)}")
if len(records) != len(expected) or {record.get("test") for record in records} != set(expected):
    refuse("missing, duplicate or unrelated structured disagreement")
comparison_summaries = {}
for record in records:
    fields = expected[record["test"]]
    if any(record.get(key) != value for key, value in fields.items()) or not record.get("issue"):
        refuse(f"wrong disagreement: {record}")
    if fields["kind"] == "ordinary-grant-order":
        if not record.get("expected_issue") or not record.get("actual_issue") or record["expected_issue"] == record["actual_issue"]:
            refuse("the first wrong grant has no distinct native issue identities")
        if record["issue"] != record["actual_issue"]:
            refuse("the grant disagreement does not name the actual wrong winner")
    summary = f'{record["kind"]} at {record["action"]} for {record["issue"]}: expected {record["expected"]}, actual {record["actual"]}'
    comparison_summaries[record["test"]] = summary
    if sum(line.endswith(summary) for line in lines) != 1:
        refuse("the structured disagreement has no unique matching fatal comparison")

detected_barriers = []
if fault in ("drop-transitive-rank-read", "drop-transitive-rank-propagation"):
    active_test = ""
    starts = []
    outcomes = {}
    for line in lines:
        marker = re.fullmatch(r"=== (RUN|CONT|NAME|PAUSE) +(\S+)", line)
        if marker:
            event, name = marker.groups()
            if name not in required:
                refuse(f"unrelated selected test: {name}")
            active_test = "" if event == "PAUSE" else name
            if event == "RUN":
                starts.append(name)
            continue
        if line.lstrip().startswith("---"):
            outcome = re.fullmatch(r"( *)--- (PASS|FAIL): (\S+) \([0-9]+(?:\.[0-9]+)?s\)", line)
            if not outcome:
                refuse(f"malformed transitive-rank outcome: {line}")
            indent, result, name = outcome.groups()
            if name not in required or name in outcomes or indent != ("" if name == test else "    "):
                refuse(f"duplicate, unrelated or malformed transitive-rank outcome: {line}")
            outcomes[name] = result
            active_test = ""
        elif "observe the completed fact/rank barrier" in line or "no fresh valid rank read after the scripted fact" in line:
            if (active_test not in expected_barriers
                    or not re.fullmatch(expected_barriers[active_test]["diagnostic_pattern"], line)):
                refuse(f"unexpected freshness refusal in {active_test}: {line}")
            detected_barriers.append({"test": active_test, "kind": expected_barriers[active_test]["kind"],
                                      "diagnostic": line.strip()})
        elif re.match(r"\s+\S+\.go:", line):
            diagnostic = re.fullmatch(r"    admission_reference_inheritance_test\.go:[1-9][0-9]*: (.*)", line)
            if active_test not in comparison_summaries or diagnostic is None:
                refuse(f"unrelated transitive-rank diagnostic in {active_test}: {line}")
            message = diagnostic.group(1)
            if message.startswith("model disagreement: "):
                if json.loads(message.split("model disagreement: ", 1)[1]).get("test") != active_test:
                    refuse("the structured disagreement was emitted by another subtest")
            elif message != comparison_summaries[active_test]:
                refuse(f"unexpected transitive-rank comparison diagnostic: {line}")
    if (len(starts) != len(required) or set(starts) != required or set(outcomes) != required
            or any(result != ("FAIL" if name in expected_failures else "PASS") for name, result in outcomes.items())
            or len(pass_results) != len(passed) or passed != required - expected_failures
            or lines[-1:] != ["FAIL"] or lines.count("PASS") != 0):
        refuse("the complete transitive-rank entry has missing, duplicate or unexpected outcomes")
    if (len(detected_barriers) != len(expected_barriers)
            or {barrier["test"] for barrier in detected_barriers} != set(expected_barriers)):
        refuse("missing, duplicate or unrelated older-request freshness refusal")
Path(log_path).with_name("detected-disagreements.jsonl").write_text(
    "".join(json.dumps(record, sort_keys=True) + "\n" for record in records))
Path(log_path).with_name("detected-barrier-refusals.jsonl").write_text(
    "".join(json.dumps(barrier, sort_keys=True) + "\n" for barrier in detected_barriers))
print(f"compiled control detected: {fault}; {test}; raw exit 1; "
      f"{len(records)} intended structured comparison failure(s); "
      f"{len(detected_barriers)} separate older-request freshness refusal(s); every unaffected variant passed")
PY
}

run_reference() {
  local slug=$1 entry=$2 selected_driver=$3 dispatch_bin=$4 current_bin=$5 fault=${6:-}
  local case_evidence="$proof_evidence/$slug" case_work missing
  mkdir -p "$case_evidence"
  case_work=$(mktemp -d "$proof_work/r.XXXXXXXX")
  sha256sum "$selected_driver" "$dispatch_bin" "$current_bin" "$LEGION_E2E_ADMISSION_OMP_STANDIN" \
    >"$case_evidence/programs.sha256"
  run_recorded "$case_evidence/proof.log" env -u LEGION_E2E_NATS_URL \
    LEGION_E2E_REPO_ROOT="$source_root" LEGION_E2E_ADMISSION_DISPATCH_BIN="$dispatch_bin" \
    LEGION_E2E_ADMISSION_CURRENT_BIN="$current_bin" LEGION_E2E_ADMISSION_EVIDENCE_DIR="$case_evidence" \
    LEGION_E2E_DAEMON_LOG="$case_evidence/daemon.log" TMPDIR="$case_work" \
    "$selected_driver" -test.count=1 -test.timeout=150s -test.parallel=1 -test.v -test.run "^$entry\$"
  if [ -z "$fault" ]; then
    [ "$command_status" -eq 0 ] || fail "$entry baseline exited $command_status; no controls may run"
    missing=$(go_tests_passed "$case_evidence/proof.log" "$entry") || fail "no literal top-level PASS for $missing"
  fi
  judge_reference "$case_evidence/proof.log" "$entry" "$fault" "$command_status" ||
    fail "$entry did not produce the required ${fault:-baseline} result"
}

transcript_to "$proof_evidence/transcript.log"
trap admission_finish EXIT
printf 'command_log\traw_exit\tduration_seconds\n' >"$proof_evidence/durations.tsv"
proof_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-admission.XXXXXXXX")
mkdir -p "$proof_work/bin" "$proof_work/source" "$proof_evidence/patches"
source_root="$proof_work/source"

begin prerequisites
require_test_pg_dsn go git tar awk python3 curl sha256sum tee tmux
check_jj || fail "the current-process restart needs jj 0.38 or later"
pass

begin inputs
# Copy tracked working-copy bytes, not just HEAD, so every compiled mutation has exactly this
# checkout's sources. Keep one path throughout; git apply below never runs in a human checkout.
git -C "$root" ls-files -z >"$proof_work/source-files"
tar -C "$root" --null -T "$proof_work/source-files" -cf "$proof_work/source.tar"
sha256sum "$proof_work/source.tar" >"$proof_evidence/source.sha256"
git -C "$root" rev-parse HEAD >"$proof_evidence/source-head.txt"
tar -xf "$proof_work/source.tar" -C "$source_root"
cp "$root"/packages/daemon/internal/daemon/testdata/admission/*.patch "$proof_evidence/patches/"
sha256sum "$proof_evidence"/patches/*.patch >"$proof_evidence/patches.sha256"
if [ -z "${LEGION_E2E_ADMISSION_DISPATCH_BIN:-}" ]; then
  export LEGION_E2E_ADMISSION_DISPATCH_BIN="$proof_work/bin/dispatch"
  build_input dispatch go -C "$source_root/packages/envoy" build -o "$LEGION_E2E_ADMISSION_DISPATCH_BIN" ./cmd/dispatch
fi
baseline_driver=${ADMISSION_CONTINUATION_DRIVER:-$proof_work/bin/admission.test}
if [ -z "${ADMISSION_CONTINUATION_DRIVER:-}" ]; then
  build_input driver build_scratch_driver "$baseline_driver"
fi
if [ -z "${LEGION_E2E_ADMISSION_CURRENT_BIN:-}" ]; then
  export LEGION_E2E_ADMISSION_CURRENT_BIN="$proof_work/bin/legion"
  build_input legion go -C "$source_root/packages/daemon" build -o "$LEGION_E2E_ADMISSION_CURRENT_BIN" ./cmd/legion
fi
if [ -z "${LEGION_E2E_ADMISSION_OMP_STANDIN:-}" ]; then
  export LEGION_E2E_ADMISSION_OMP_STANDIN="$proof_work/bin/omp-standin"
  build_input omp-standin go -C "$source_root/packages/daemon" build -o "$LEGION_E2E_ADMISSION_OMP_STANDIN" ./internal/runtime/tmux/testdata/omp-standin.go
fi
export LEGION_E2E_ADMISSION_DISPATCH_BIN LEGION_E2E_ADMISSION_CURRENT_BIN LEGION_E2E_ADMISSION_OMP_STANDIN
if [ -z "${LEGION_E2E_NATS_BIN:-}" ]; then
  case "$(uname -s)/$(uname -m)" in
    Linux/x86_64) nats_row=nats-server ;;
    Linux/aarch64 | Linux/arm64) nats_row=nats-server-aarch64 ;;
    *) refuse "name a compatible prebuilt LEGION_E2E_NATS_BIN on a platform without a ci-tools NATS row" ;;
  esac
  nats_archive="$proof_work/nats-server.tar.gz"
  nats_url=$(ci_tools_field "$nats_row" primary)
  nats_member=${nats_url##*/}
  nats_member=${nats_member%.tar.gz}/nats-server
  run_recorded "$proof_evidence/fetch-nats.log" ci_tools_fetch "$nats_row" "$nats_archive"
  [ "$command_status" -eq 0 ] || fail "could not fetch the pinned reference-compatible NATS archive"
  ci_tools_extract "$nats_archive" "$nats_member" "$proof_work/bin/nats-server" "$nats_url"
  chmod +x "$proof_work/bin/nats-server"
  export LEGION_E2E_NATS_BIN="$proof_work/bin/nats-server"
  printf 'row=%s\nversion=%s\nmember=%s\narchive_digest=%s\n' "$nats_row" \
    "$(ci_tools_field "$nats_row" version)" "$nats_member" "$(ci_tools_field "$nats_row" digest)" >"$proof_evidence/nats-pin.txt"
fi
sha256sum "$baseline_driver" "$LEGION_E2E_ADMISSION_DISPATCH_BIN" "$LEGION_E2E_ADMISSION_CURRENT_BIN" \
  "$LEGION_E2E_ADMISSION_OMP_STANDIN" "$LEGION_E2E_NATS_BIN" >"$proof_evidence/programs.sha256"
"$LEGION_E2E_NATS_BIN" --version | tee "$proof_evidence/nats-version.txt"
pass

begin original-live-proof
printf 'original driver: %q -test.count=1 -test.timeout=%q -test.v -test.run %q\n' \
  "$baseline_driver" "${ADMISSION_CONTINUATION_TIMEOUT:-20m}" '^TestAdmissionContinuationLive$' >>"$proof_evidence/commands.log"
run_recorded "$proof_evidence/live-command.log" run_live_baseline
[ "$command_status" -eq 0 ] || fail "the original three-scenario live proof failed"
go_tests_passed "$proof_evidence/live/proof.log" TestAdmissionContinuationLive || fail "the original live proof has no literal top-level PASS"
judge_reference "$proof_evidence/live/proof.log" TestAdmissionContinuationLive '' "$command_status" || fail "the original live proof skipped or failed"
pass

begin reference-broker
start_reference_broker
pass

order_entry=TestAdmissionReferenceSelectsHighestEligibleFirst
inheritance_entry=TestAdmissionReferenceInheritsTransitiveRankAndRemovesIt
continuation_entry=TestAdmissionReferenceContinuesStartedRunWithoutNewAdmission
restart_entry=TestAdmissionReferenceContinuationSurvivesProcessRestart
progress_entry=TestAdmissionReferenceCompletesAcyclicWorkAtFiniteCapacity
begin complete-reference-baselines
run_reference baselines/order "$order_entry" "$baseline_driver" "$LEGION_E2E_ADMISSION_DISPATCH_BIN" "$LEGION_E2E_ADMISSION_CURRENT_BIN"
run_reference baselines/inheritance "$inheritance_entry" "$baseline_driver" "$LEGION_E2E_ADMISSION_DISPATCH_BIN" "$LEGION_E2E_ADMISSION_CURRENT_BIN"
run_reference baselines/continuation "$continuation_entry" "$baseline_driver" "$LEGION_E2E_ADMISSION_DISPATCH_BIN" "$LEGION_E2E_ADMISSION_CURRENT_BIN"
run_reference baselines/restart "$restart_entry" "$baseline_driver" "$LEGION_E2E_ADMISSION_DISPATCH_BIN" "$LEGION_E2E_ADMISSION_CURRENT_BIN"
run_reference baselines/progress "$progress_entry" "$baseline_driver" "$LEGION_E2E_ADMISSION_DISPATCH_BIN" "$LEGION_E2E_ADMISSION_CURRENT_BIN"
pass

# No mutation is reachable until every complete baseline above passed. Each changes only its
# production producer; the unmodified driver is reused when the producer is another executable.
for fault in reverse-shared-rank drop-transitive-rank-read drop-transitive-rank-propagation require-free-slot-for-continuation parent-holds-child-capacity; do
  begin "$fault"
  affected=()
  case "$fault" in
    reverse-shared-rank) affected=(packages/daemon/internal/record/admission_rank.go) ;;
    drop-transitive-rank-read) affected=(packages/envoy/internal/dispatch/deliveryrank/load.go) ;;
    drop-transitive-rank-propagation) affected=(packages/envoy/internal/dispatch/deliveryrank/resolve.go) ;;
    require-free-slot-for-continuation) affected=(packages/daemon/internal/admit/continuation.go packages/daemon/internal/admit/admit.go) ;;
    parent-holds-child-capacity) affected=(packages/daemon/internal/record/slot_rule.go) ;;
  esac
  source_files=()
  for file in "${affected[@]}"; do source_files+=("$source_root/$file"); done
  sha256sum "${source_files[@]}" >"$proof_evidence/$fault-before.sha256"
  patch="$proof_evidence/patches/$fault.patch"
  run_recorded "$proof_evidence/$fault-apply.log" env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE \
    GIT_CEILING_DIRECTORIES="$proof_work" git -C "$source_root" apply "$patch"
  [ "$command_status" -eq 0 ] || fail "could not apply $fault to the scratch sources"
  sha256sum "${source_files[@]}" >"$proof_evidence/$fault-mutated.sha256"
  selected_driver=$baseline_driver
  selected_dispatch=$LEGION_E2E_ADMISSION_DISPATCH_BIN
  selected_current=$LEGION_E2E_ADMISSION_CURRENT_BIN
  if [ "$fault" = drop-transitive-rank-read ] || [ "$fault" = drop-transitive-rank-propagation ]; then
    selected_dispatch="$proof_work/bin/fault-dispatch"
    build_input "$fault-dispatch" go -C "$source_root/packages/envoy" build -o "$selected_dispatch" ./cmd/dispatch
  else
    selected_driver="$proof_work/bin/fault-driver"
    build_input "$fault-driver" build_scratch_driver "$selected_driver"
  fi
  case "$fault" in
    reverse-shared-rank)
      run_reference "controls/$fault" "$order_entry" "$selected_driver" "$selected_dispatch" "$selected_current" "$fault"
      ;;
    drop-transitive-rank-read | drop-transitive-rank-propagation)
      run_reference "controls/$fault" "$inheritance_entry" "$selected_driver" "$selected_dispatch" "$selected_current" "$fault"
      ;;
    require-free-slot-for-continuation)
      run_reference "controls/$fault/live" "$continuation_entry" "$selected_driver" "$selected_dispatch" "$selected_current" "$fault"
      selected_current="$proof_work/bin/fault-legion"
      build_input "$fault-legion" go -C "$source_root/packages/daemon" build -o "$selected_current" ./cmd/legion
      run_reference "controls/$fault/restart" "$restart_entry" "$baseline_driver" "$selected_dispatch" "$selected_current" "$fault"
      ;;
    parent-holds-child-capacity)
      run_reference "controls/$fault" "$progress_entry" "$selected_driver" "$selected_dispatch" "$selected_current" "$fault"
      ;;
  esac
  run_recorded "$proof_evidence/$fault-restore.log" env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE \
    GIT_CEILING_DIRECTORIES="$proof_work" git -C "$source_root" apply -R "$patch"
  [ "$command_status" -eq 0 ] || fail "could not restore $fault in the scratch sources"
  sha256sum "${source_files[@]}" >"$proof_evidence/$fault-restored.sha256"
  cmp "$proof_evidence/$fault-before.sha256" "$proof_evidence/$fault-restored.sha256" || fail "$fault did not restore its exact source bytes"
  pass
done
run_end
