#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
controls='c-needs-nothing, rows-deleted, node-task-deleted, y-own-agent, v3-changes-g, cycle-cut, joined-shared-agent, joined-needs-attested, joined-first-need-only, joined-return-both, joined-old-rejoin, joined-tester-new-session, joined-review-early, joined-review-rejoin, joined-stale-evidence, joined-own-pass-is-attested, joined-old-pass-attests, joined-merge-never, joined-merge-rejoin, joined-retro-start-lost, joined-merger-start-lost, joined-replay-state-lost and joined-one-task-replaced'
case "${TASKS_CONTROL:-}" in
  '' | c-needs-nothing | rows-deleted | node-task-deleted | y-own-agent | v3-changes-g | cycle-cut | \
    joined-shared-agent | joined-needs-attested | joined-first-need-only | joined-return-both | joined-old-rejoin | \
    joined-tester-new-session | joined-review-early | joined-review-rejoin | joined-stale-evidence | \
    joined-own-pass-is-attested | joined-old-pass-attests | joined-merge-never | joined-merge-rejoin | \
    joined-retro-start-lost | joined-merger-start-lost | joined-replay-state-lost | joined-one-task-replaced) ;;
  *)
    echo "FAIL prerequisites: TASKS_CONTROL is \"$TASKS_CONTROL\"; the controls are $controls" >&2
    exit 2
    ;;
esac

export TASKS_CASE=${1:-}
case "$#:$TASKS_CASE" in
  0: | 1:four-issues | 1:joined | 1:joined-while-running | 1:joined-after-failure | \
    1:joined-after-test-pass | 1:joined-after-approval) ;;
  *)
    echo "FAIL prerequisites: the arguments are \"$*\"; the one argument is a case (four-issues, joined, or joined with one restart: joined-while-running, joined-after-failure, joined-after-test-pass or joined-after-approval), and no argument runs four-issues and joined" >&2
    exit 2
    ;;
esac
if [ -n "$TASKS_CASE" ] && [ -n "${TASKS_CONTROL:-}" ]; then
  echo "FAIL prerequisites: TASKS_CONTROL=$TASKS_CONTROL runs four-issues and joined, and the argument names $TASKS_CASE alone" >&2
  exit 2
fi

control_edit() {
  edit_file='' edit_function='' edit_old='' edit_new=''
  case "$1" in
    joined-needs-attested)
      edit_file=packages/daemon/internal/workflow/tasks.go edit_function=needsDone
      edit_old=$'\t\tif row, ok := stored.TaskOf(need); !ok || row.State != record.TaskDone && !(stored.TaskAttestations && row.State == record.TaskPassed) {'
      edit_new=$'\t\tif row, ok := stored.TaskOf(need); !ok || row.State != record.TaskDone {'
      ;;
    joined-return-both)
      edit_file=packages/daemon/internal/core/workflow/attest.go edit_function=returnAttested
      edit_old=$'\tfailed := failedInputs(st.s, t, t.At, entry.Entry)'
      edit_new=$'\tfailed := failedInputs(st.s, t, t.At, entry.Entry)\n\tif len(failed) != 0 {\n\t\tfailed = attestedInputs(st.s, t, t.At)\n\t}'
      ;;
    joined-tester-new-session)
      edit_file=packages/daemon/internal/workflow/effects_start_requests.go edit_function=started
      edit_old=$'\tstart := startRequest(s, role, worker, task, entry, marks)'
      edit_new=$'\tstart := startRequest(s, role, worker, task, entry, marks)\n\tif role == claim.RoleTester && entry > 1 && s.plan != nil && len(s.plan.Tasks) > 1 {\n\t\tstart.Agent += "#fresh-session"\n\t}'
      ;;
    joined-review-early)
      edit_file=packages/daemon/internal/core/workflow/attest.go edit_function=settlePass
      edit_old=$'\t\tif !implements(t) && (rejected || unreported(row) || !joinedCurrent(settled.Tasks, t)) {'
      edit_new=$'\t\tif !implements(t) && row.Verdict != VerdictFail && (rejected || unreported(row) || !joinedCurrent(settled.Tasks, t)) {'
      ;;
    joined-review-rejoin)
      edit_file=packages/daemon/internal/core/workflow/attest.go edit_function=rejoinAttester
      edit_old=$'\tplace := firstAttesting(t)\n\tstep, ok := stepAt(t, place)\n'
      edit_new=$'\tplace := firstAttesting(t) + 1\n\tstep, ok := stepAt(t, place)\n'
      ;;
    joined-own-pass-is-attested)
      edit_file=packages/daemon/internal/workflow/attestation.go edit_function=attesterCovered
      edit_old=$'\t\t\ta, ok := evidenceOf(evidence, id, task, step.Position)'
      edit_new=$'\t\t\ta, ok := evidenceOf(evidence, id, task, step.Position)\n\t\t\tif !ok {\n\t\t\t\ta, ok = record.Attestation{SourceHead: input.PassedHead, ReadHead: input.PassedHead, Verdict: "pass"}, true\n\t\t\t}'
      ;;
    joined-old-pass-attests)
      edit_file=packages/daemon/internal/workflow/attestation.go edit_function=attesterCovered
      edit_old=$'\t\t\t\ta.SourceHead != input.PassedHead || a.Verdict != "pass" || a.ReadHead == "" {'
      edit_new=$'\t\t\t\ta.Verdict != "pass" || a.ReadHead == "" {'
      ;;
    joined-merge-never)
      edit_file=packages/daemon/internal/core/workflow/attest.go edit_function=mergeAttested
      edit_old=$'\t\tif u.ID != t.ID && !inputDone(u) {'
      edit_new=$'\t\tif !inputDone(u) {'
      ;;
    joined-merge-rejoin)
      edit_file=packages/daemon/internal/core/workflow/attest.go edit_function=rejoinAttester
      edit_old=$'\tplace := firstAttesting(t)\n\tstep, ok := stepAt(t, place)\n'
      edit_new=$'\tplace := firstAttesting(t)\n\tif Merges(t) {\n\t\tplace = int64(len(t.Line))\n\t}\n\tstep, ok := stepAt(t, place)\n'
      ;;
    joined-retro-start-lost)
      edit_file=packages/daemon/internal/workflow/retro.go edit_function=handRetroTask
      edit_old=$'\treturn e.enqueue(ctx, tx, issue.Key, start)'
      edit_new=$'\tif plan.besideMerge && ownersRetro(rs.walk) && rs.plan != nil && len(rs.plan.Tasks) > 1 {\n\t\treturn nil\n\t}\n\treturn e.enqueue(ctx, tx, issue.Key, start)'
      ;;
    joined-merger-start-lost)
      edit_file=packages/daemon/internal/workflow/effects_start_requests.go edit_function=started
      edit_old=$'\tstart.StartAt = startAtOf(s, role)'
      edit_new=$'\tstart.StartAt = startAtOf(s, role)\n\tif role == claim.RoleMerger && s.plan != nil && len(s.plan.Tasks) > 1 {\n\t\treturn nil\n\t}'
      ;;
    joined-replay-state-lost)
      edit_file=packages/daemon/internal/workflow/resume.go edit_function=booted
      edit_old=$'\tif err := e.correctStatuses(ctx, tx, owners.issues, owners.running, "boot"); err != nil {'
      edit_new=$'\tfor _, issue := range owners.issues {\n\t\tstored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)\n\t\tif err != nil {\n\t\t\treturn intake.Result{}, err\n\t\t}\n\t\tif stored == nil || len(stored.Tasks) <= 1 {\n\t\t\tcontinue\n\t\t}\n\t\truns, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})\n\t\tif err != nil {\n\t\t\treturn intake.Result{}, err\n\t\t}\n\t\tfor _, run := range runs {\n\t\t\tif _, _, err := e.store.EndRun(ctx, tx, run.Ref, ""); err != nil {\n\t\t\t\treturn intake.Result{}, err\n\t\t\t}\n\t\t\tat := e.now()\n\t\t\tif _, err := e.store.StartRun(ctx, tx, run.Ref.Task(), record.TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()}, record.RunStart{\n\t\t\t\tClaim: run.Claim, StartedAt: at, Entry: run.Entry,\n\t\t\t\tRecord: func(ref record.StepRef) record.StepRecord {\n\t\t\t\t\tkept := run.Kept\n\t\t\t\t\tkept.ID, kept.StartedAt = StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()), &at\n\t\t\t\t\treturn kept\n\t\t\t\t},\n\t\t\t}); err != nil {\n\t\t\t\treturn intake.Result{}, err\n\t\t\t}\n\t\t}\n\t}\n\tif err := e.correctStatuses(ctx, tx, owners.issues, owners.running, "boot"); err != nil {'
      ;;
  esac
}

restore_control_edit() {
  git -C "$root" checkout --quiet -- "$edit_file"
}

apply_control_edit() {
  local control=$1 count
  control_edit "$control"
  [ -n "$edit_file" ] || return 0
  command -v git >/dev/null && command -v python3 >/dev/null || {
    echo "FAIL prerequisites: TASKS_CONTROL=$control edits $edit_file, which needs git and python3 on PATH" >&2
    exit 2
  }
  git -C "$root" rev-parse --git-dir >/dev/null 2>&1 || {
    echo "FAIL prerequisites: TASKS_CONTROL=$control edits $edit_file and puts it back with git, and $root is no git checkout" >&2
    exit 2
  }
  git -C "$root" diff --quiet -- "$edit_file" || {
    echo "FAIL prerequisites: TASKS_CONTROL=$control edits $edit_file, which holds changes of the checkout's own; commit them or set them aside first" >&2
    exit 2
  }
  trap restore_control_edit EXIT
  count=$(EDIT_OLD=$edit_old EDIT_NEW=$edit_new python3 - "$root/$edit_file" <<'PY'
import os
import sys

path = sys.argv[1]
with open(path, encoding="utf-8") as source:
    text = source.read()
old, new = os.environ["EDIT_OLD"], os.environ["EDIT_NEW"]
count = text.count(old)
if count == 1:
    with open(path, "w", encoding="utf-8") as source:
        source.write(text.replace(old, new, 1))
print(count)
PY
  )
  if [ "$count" != 1 ]; then
    echo "FAIL prerequisites: TASKS_CONTROL=$control: $edit_file holds the old text of its edit of $edit_function $count times, want once: $edit_old" >&2
    exit 2
  fi
  echo "   control $control: edited $edit_function in $edit_file before the build" >&2
}

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
apply_control_edit "${TASKS_CONTROL:-}"
proof_evidence=${TASKS_EVIDENCE_DIR:-}
if [ "${TASKS_CONTROL:-}" = joined-first-need-only ]; then
  evidence_parent=${proof_evidence:-${TMPDIR:-/tmp}}
  mkdir -p "$evidence_parent"
  proof_evidence=$(mktemp -d "$evidence_parent/legion-e2e-tasks-evidence.XXXXXXXX")
  set +e
fi
(
  set -e
  live_daemon_proof 'tasks' tasks TestTasksLive "$proof_evidence" 30m
)
status=$?
if [ "${TASKS_CONTROL:-}" != joined-first-need-only ] || [ "$status" -gt 1 ]; then
  exit "$status"
fi
set -e
if [ "$status" -ne 1 ] ||
  ! grep -sEq '^[[:space:]]+[^:]+:[0-9]+: daemon refused the tester handoff: 409 ATTESTATION_OLD_HEAD: read head [0-9a-f]{40} does not contain input b at [0-9a-f]{40};' "$proof_evidence/proof.log"; then
  echo "FAIL control TASKS_CONTROL=joined-first-need-only: no 409 ATTESTATION_OLD_HEAD refusal for input b; see $proof_evidence/proof.log" >&2
  exit 1
fi
echo "FAIL joined-initial-ancestry: 409 ATTESTATION_OLD_HEAD for input b" >&2
exit 1
