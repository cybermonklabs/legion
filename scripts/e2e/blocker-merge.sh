#!/usr/bin/env bash
# blocker-merge.sh runs a live proof that a blocked_by wait ends at the blocker's merge (INFRA-6366
# R14), and its negative controls:
#
#   bash scripts/e2e/blocker-merge.sh [--control blocker-done-only|blocker-any-branch|blocker-unrecorded-done-only|blocker-unrecorded-read-ends-wait|blocker-reopen-takes-slot|blocker-reopen-keeps-slot]
#
# Two roots are handed to Legion, each blocked by an issue the daemon runs and records with its
# open pull request. GitHub's event of one blocker's pull request merged into the other's branch
# leaves its dependent held. GitHub's event of the other's pull request merged into the default
# branch starts its dependent, while that blocker stands in verifying and Dispatch shows it not
# done. A second scenario reads a merge from GitHub for a blocker Legion does not run.
# Both run the whole daemon against external-service stand-ins, not a kind driver.
# A third, on the same harness, reopens a done blocker of a root that started past it: the root
# keeps its slot where the blocker's pull request had merged, and gives it back where it had not.
#
# Each control's driver is built from a scratch copy of this checkout with one change to the rule
# of a finished blocker (scripts/e2e/scratch-world/mutate.mjs, through lib/controller-rig.sh's
# controller_rig_control_driver), and a control's run exits 0 only where the driver fails at its
# line:
#   blocker-done-only   FAIL step3-a-merge-into-the-default-branch-starts-the-root-it-held at starts-at-the-merge
#   blocker-any-branch  FAIL step2-a-merge-into-another-issues-branch-ends-no-wait at held-by-a-merge-into-another-branch
#   blocker-unrecorded-done-only  FAIL step2-that-issues-merge-into-main-starts-the-root at starts-at-the-merge
#   blocker-unrecorded-read-ends-wait  FAIL step1-a-root-waits-on-an-issue-legion-does-not-run at root-held-after-ticks
#   blocker-reopen-takes-slot  FAIL step2-its-reopen-keeps-the-started-slot at keeps-its-slot
#   blocker-reopen-keeps-slot  FAIL step3-a-reopen-of-a-done-unmerged-blocker-takes-the-slot at gives-its-slot-back
#
# Inputs: LEGION_TEST_PG_DSN, as lib/live-daemon-proof.sh reads it. BLOCKER_MERGE_EVIDENCE_DIR,
# optional, is the evidence directory, a fresh temporary directory where it is unset. Run on Linux
# with go, git, jj, awk and python3, and bun and jq for a control; no agent or production
# credential is needed.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)

arm=check
while [ $# -gt 0 ]; do
  case $1 in
    --control)
      [ -n "${2:-}" ] || {
        echo "FAIL setup: --control needs a name" >&2
        exit 2
      }
      arm=$2
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': blocker-merge.sh takes, optionally, --control <name>" >&2
      exit 2
      ;;
  esac
done
test=TestARootStartsWhenItsBlockersPullRequestMergesLive
evidence_dir=${BLOCKER_MERGE_EVIDENCE_DIR:-}
mutation=$arm
if [ "$arm" != check ]; then
case $arm in
  blocker-done-only) want="FAIL step3-a-merge-into-the-default-branch-starts-the-root-it-held at starts-at-the-merge" ;;
  blocker-any-branch) want="FAIL step2-a-merge-into-another-issues-branch-ends-no-wait at held-by-a-merge-into-another-branch" ;;
  blocker-unrecorded-done-only)
    mutation=blocker-done-only
    test=TestAnUnrecordedBlockersMergeStartsItsRootLive
    want="FAIL step2-that-issues-merge-into-main-starts-the-root at starts-at-the-merge"
    ;;
  blocker-unrecorded-read-ends-wait)
    mutation=blocker-read-ends-wait
    test=TestAnUnrecordedBlockersMergeStartsItsRootLive
    want="FAIL step1-a-root-waits-on-an-issue-legion-does-not-run at root-held-after-ticks"
    ;;
  blocker-reopen-takes-slot)
    test=TestABlockersReopenTakesTheStartedSlotOnlyWhereItHadNotMergedLive
    want="FAIL step2-its-reopen-keeps-the-started-slot at keeps-its-slot"
    ;;
  blocker-reopen-keeps-slot)
    test=TestABlockersReopenTakesTheStartedSlotOnlyWhereItHadNotMergedLive
    want="FAIL step3-a-reopen-of-a-done-unmerged-blocker-takes-the-slot at gives-its-slot-back"
    ;;
  *)
    echo "FAIL setup: --control takes blocker-done-only, blocker-any-branch, blocker-unrecorded-done-only, blocker-unrecorded-read-ends-wait, blocker-reopen-takes-slot or blocker-reopen-keeps-slot, not '$arm'" >&2
    exit 2
    ;;
esac

evidence_dir=${evidence_dir:-$(mktemp -d "${TMPDIR:-/tmp}/blocker-merge-$arm-evidence.XXXXXXXX")}
mkdir -p "$evidence_dir"
kit=$(mktemp -d "${TMPDIR:-/tmp}/blocker-merge-kit.XXXXXXXX")
trap 'rm -rf "$kit"' EXIT
log=$evidence_dir/run.log
say() { echo "blocker-merge[$arm]: $*" | tee -a "$log"; }
die() {
  say "FAIL $1"
  exit "${2:-1}"
}
started_at=$(date +%s)
say "evidence $evidence_dir; head $(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown)"
for tool in bun jq; do
  command -v "$tool" >/dev/null || die "the control needs $tool on PATH"
done
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh disable=SC1091
. "$root/scripts/e2e/lib/controller-rig.sh"
controller_rig_control_driver "$mutation" "$kit/copy" "$kit/driver" "$evidence_dir" "$log" || die "the $arm control's driver was not built"

status=0
(
  # lib/live-daemon-proof.sh empties `evidence` and `driver` as it loads.
  proof_evidence=$evidence_dir proof_driver=$kit/driver
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh disable=SC1091
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  live_daemon_proof "blocker merge $arm" "blocker-merge-$arm" "$test" "$proof_evidence" 20m "$proof_driver"
) || status=$?
say "the run exited $status (its transcript: $evidence_dir/transcript.log)"
if grep -qF -- "$want (" "$evidence_dir/proof.log" 2>/dev/null; then
  say "PASS ($arm) in $(($(date +%s) - started_at))s: the run failed where the control must: $(grep -F -- "$want (" "$evidence_dir/proof.log" | head -1)"
  exit 0
fi
die "the control $arm did not fail where it must: no line \"$want\" in $evidence_dir/proof.log"
else
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh disable=SC1091
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  live_daemon_proof 'blocker merge' blocker-merge TestRecordedAndUnrecordedBlockerMergeLive "$evidence_dir"
fi
