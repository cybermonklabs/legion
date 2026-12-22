#!/usr/bin/env bash
# On demand, never in CI: a measurement of the prepush strace recorder's recipe on a native host's
# ptrace, not a merge test. Run it by hand as scripts/e2e/README.md's "On-demand proofs" says.
# Stage 1 of the prepush strace control: feasibility only, and it counts nothing
# (scripts/e2e/docs/prepush-strace-experiment.md). It builds the corrected recorder from the
# checkout's recipe and the base recorder from that recipe with the correction taken out
# (ps_setup in lib/prepush-strace/common.sh), and the native helpers, then runs, in this order:
# the mechanics-only arm, the supervisor, outer tracer and disposable helper against the helper
# alone with no legion kit; the rig's unit test, its smoke and both compatibility checks on the
# corrected recorder; the kill-only, no-fault baseline on the base recorder; one base fault arm;
# one corrected fault arm. Then the stop gate: a missing facility, a missing witness, a failure the
# helper made, or arms that do not fail as the task requires ends the run non-zero with each
# condition named. A failed gate means no Stage 2 and a changed method, never a rerun.
#
# Run it on a native Linux host (ptrace and seccomp user notification; a gVisor issue pod has
# neither) with go, git, jj, gcc and the recipe's tools, from a checkout of the branch:
#   bash scripts/e2e/prepush-strace-experiment.sh
# or on a GitHub-hosted runner, where only a dispatch at the branch runs it:
#   gh workflow run e2e.yaml --ref <branch> -f script=prepush-strace-experiment
# PREPUSH_STRACE_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed) keeps the
# transcript, every command, each native go test -json stream and exit, both install-identity.json
# files and binaries' SHA-256, each launch's outer trace, supervisor and launcher logs, the inner
# recorder's diagnostics and the helper's wait status, and stage1-result.json.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
ps_lib=$root/scripts/e2e/lib/prepush-strace
evidence=${PREPUSH_STRACE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/prepush-strace-experiment-evidence.XXXXXXXX")}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/print-log.sh
. "$root/scripts/e2e/lib/print-log.sh"
# shellcheck source-path=SCRIPTDIR source=lib/prepush-strace/common.sh
. "$ps_lib/common.sh"
ps_kind=experiment
# Each go test's bound: the rig's own five-minute push bound for each of the case's two pushes,
# and the two kits' legion builds and the package's compile, with room.
ps_timeout=20m
ps_outcome=''
trap 'ps_cleanup "$?"' EXIT
echo "Evidence: $evidence"
ps_setup
ps_arm mechanics "$ps_corrected" fault
ps_arm nofault "$ps_base_recorder" nofault
ps_arm base "$ps_base_recorder" fault
ps_arm corrected "$ps_corrected" fault
ps_freeze

ps_begin mechanics
run=$evidence/runs/mechanics
mkdir -p "$run" "$ps_work/mechanics/stepless/bin" "$ps_work/mechanics/push"
# The helper tells the stepless push by a PATH entry ending in /stepless/bin, and publishes its
# child's pid beside PREPUSH_HARNESS_CHECK_LOG; this arm gives it both and nothing of a kit.
mechanics=(env -i "PATH=$ps_work/mechanics/stepless/bin:/usr/bin:/bin"
  "PREPUSH_HARNESS_CHECK_LOG=$ps_work/mechanics/push/update-lines"
  "$evidence/arms/mechanics/launcher" -f -qq -v -e trace=execve -e signal=none -s 65535
  -o "$run/inner.trace" "$evidence/native/disposable")
printf '%q ' timeout --kill-after=10s 120s "${mechanics[@]}" >"$run/command"
printf '\n' >>"$run/command"
status=0
start=$SECONDS
timeout --kill-after=10s 120s "${mechanics[@]}" >"$run/stdout.log" 2>"$run/inner.stderr" || status=$?
printf '%s\n' "$status" >"$run/exit"
printf '%s\n' "$((SECONDS - start))" >"$run/seconds"
cp "$ps_work/mechanics/push/disposable.pid" "$run/" 2>/dev/null || :
ps_collect mechanics mechanics
print_log "$run/inner.stderr"
echo "mechanics: the launcher exited $status after $((SECONDS - start))s"
ps_end

ps_begin corrected-recorder
ps_go unit "$ps_corrected" '^TestPrepushRecorderRequiresAbsoluteTool$'
ps_go smoke "$ps_corrected" '^TestPushStepRecorderRecordsExecs$'
ps_go served-compatibility "$ps_corrected" "$ps_pattern"
ps_go local-compatibility "$ps_corrected" '^TestPushStepRunsNothingForALocalPush$/^jj_git_push$/^a_push_by_path_to_the_listed_local_repository$'
ps_end

ps_begin arms
for arm in nofault base corrected; do
  ps_go "$arm" "$evidence/arms/$arm/launcher" "$ps_pattern" "$ps_overlay"
  ps_collect "$arm" "$arm"
done
ps_end

ps_begin stop-gate
sha256sum --check "$evidence/frozen.sha256" >"$evidence/frozen-check.log" 2>&1 ||
  ps_fail 'missing facility: an input changed between the first run and the last (frozen-check.log)'
python3 - "$evidence" "$root" "$ps_case" <<'PY' || ps_fail 'the stop gate holds: read the STOP lines above and stage1-result.json'
import json
import re
import sys
from pathlib import Path

evidence, checkout, case = Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3]
local_case = "TestPushStepRunsNothingForALocalPush/jj_git_push/a_push_by_path_to_the_listed_local_repository"
stops = []
facts = {}


def stop(condition, detail):
    stops.append(f"{condition}: {detail}")


def events(name):
    path = evidence / "runs" / name / "events.jsonl"
    stream = []
    for line in path.read_text().splitlines():
        try:
            stream.append(json.loads(line))
        except json.JSONDecodeError:
            pass
    return stream


def exit_of(name):
    return (evidence / "runs" / name / "exit").read_text().strip()


def passed(name, test):
    stream = events(name)
    return (exit_of(name) == "0"
            and any(e.get("Action") == "pass" and e.get("Test") == test for e in stream)
            and not any(e.get("Action") in ("fail", "skip") for e in stream))


def output(name, test):
    return "".join(e.get("Output", "") for e in events(name) if e.get("Test") == test)


def synchronization(name, fault):
    """The selected query's witness before the kill, and the helper's SIGKILL wait status."""
    run = evidence / "runs" / name
    selected = []
    for log in sorted((run / "launches").glob("launch.*/supervisor.log")):
        text = log.read_text()
        if "missing-facility" in text:
            stop("missing facility", f"{name}: {log.relative_to(evidence)} names one")
        if re.search(r" armed target=\d+ ", text):
            selected.append(log)
    if len(selected) != 1:
        stop("missing witness", f"{name}: {len(selected)} launches selected the disposable child's query, want 1")
        return None, None
    log = selected[0]
    text = log.read_text()
    target = re.search(r" armed target=(\d+) ", text).group(1)
    witness = re.search(rf"^\S+ witness target={target} line=(.*)$", text, re.M)
    killed = re.search(rf"^\S+ sigkill target={target} result=ok$", text, re.M)
    want = " = -1 ESRCH (No such process)" if fault else " = 0"
    if witness is None or not witness.group(1).endswith(want):
        stop("missing witness", f"{name}: no line of the outer tracer shows the selected query of {target} ending{want}")
    elif killed is None or killed.start() < witness.end():
        stop("missing witness", f"{name}: no SIGKILL to {target} sent after its witness")
    records = list((run / "helper").glob("*.status"))
    if len(records) != 1:
        stop("helper-induced failure", f"{name}: {len(records)} helper wait statuses, want 1")
    else:
        record = dict(line.split("=", 1) for line in records[0].read_text().splitlines() if "=" in line)
        facts[f"{name}_helper"] = record
        if (record.get("child") != target or record.get("signaled") != "1" or record.get("termsig") != "9"
                or record.get("killed_by_helper") != "0"):
            stop("helper-induced failure", f"{name}: the child {target} did not end of the supervisor's SIGKILL: {record}")
    facts[f"{name}_witness"] = witness.group(1) if witness else None
    return target, log.parent / "outer.trace"


synchronization("mechanics", True)
if exit_of("mechanics") != "0":
    stop("missing facility", f"the mechanics-only arm's launcher exited {exit_of('mechanics')}, want 0 (runs/mechanics/inner.stderr)")

for name, test in (("unit", "TestPrepushRecorderRequiresAbsoluteTool"), ("smoke", "TestPushStepRecorderRecordsExecs"),
                   ("served-compatibility", case), ("local-compatibility", local_case)):
    if not passed(name, test):
        stop("missing facility", f"{name} on the corrected recorder did not pass whole (exit {exit_of(name)})")

synchronization("nofault", False)
if not passed("nofault", case):
    stop("helper-induced failure", f"the kill-only, no-fault baseline on the base recorder did not pass whole (exit {exit_of('nofault')})")

base_target, base_trace = synchronization("base", True)
synchronization("corrected", True)
corrected_passed = passed("corrected", case)
base_failed = any(e.get("Action") == "fail" and e.get("Test") == case for e in events("base"))
if not corrected_passed:
    stop("equal failure across arms" if base_failed else "corrected arm failed",
         f"the corrected fault arm did not land with every existing assertion passing (exit {exit_of('corrected')})")
if not base_failed:
    stop("arms not distinguished", "the base fault arm did not fail the consumer")

source = (checkout / "packages/daemon/internal/leakguard/prepush_step_test.go").read_text().splitlines()
lines = [str(n) for n, text in enumerate(source, 1) if text.strip() == "untouched(t, without)"]
base_output = output("base", case)
assertion = None
if len(lines) != 1:
    stop("consumer changed", f"prepush_step_test.go calls untouched(t, without) {len(lines)} times, want once")
else:
    facts["destination_assertion_line"] = lines[0]
    assertion = re.search(rf"prepush_step_test\.go:{lines[0]}: the push exited (-?\d+), want it to reach its destination", base_output)
    if assertion is None:
        stop("base arm failed another way", f"no failure at the original destination assertion, prepush_step_test.go:{lines[0]}")
    else:
        facts["base_push_exit"] = assertion.group(1)
        # The base arm's push exit counts as 1, strace 6.8's exit after the failed PTRACE_LISTEN
        # (strace/strace#433), or -1, the rig's exit for a push it kills at its five-minute bound.
        if assertion.group(1) not in ("1", "-1"):
            stop("base arm failed another way", f"the push exited {assertion.group(1)}, neither 1 nor -1")
if base_target is not None:
    if f"ptrace(PTRACE_LISTEN,pid:{base_target},sig:0): Input/output error" not in base_output:
        stop("base arm failed another way", f"the base recorder printed no PTRACE_LISTEN EIO for the selected child {base_target}")
    listen = re.compile(rf"^ptrace\(PTRACE_LISTEN, {base_target}[,)].*= -1 EIO \(Input/output error\)$", re.M)
    if not listen.search(base_trace.read_text()):
        stop("missing witness", f"the outer tracer shows no real PTRACE_LISTEN of {base_target} returning EIO")

result = {
    "stage": 1,
    "counts": "nothing",
    "revisions": (evidence / "revisions.env").read_text().splitlines(),
    "distinguished": not stops,
    "stop_conditions": stops,
    "facts": facts,
}
(evidence / "stage1-result.json").write_text(json.dumps(result, indent=2) + "\n")
for line in stops:
    print(f"STOP {line}", file=sys.stderr)
sys.exit(1 if stops else 0)
PY
ps_end
ps_outcome="the arms are distinguished: mechanics, compatibility checks and baseline qualify, the base fault arm fails at the destination assertion with exit $(jq -r .facts.base_push_exit "$evidence/stage1-result.json") after a real PTRACE_LISTEN EIO and the corrected one lands; Stage 1 counts nothing"
run_end
