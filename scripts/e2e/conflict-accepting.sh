#!/usr/bin/env bash
# conflict-accepting.sh runs a live proof that the review App's approval of head H stands at M, a
# merge of main pushed after the approval, and its negative controls:
#
#   bash scripts/e2e/conflict-accepting.sh [--landing accepting|retro|reviewing] [--control <name>]
#
# The landing is the phase the merge lands in, accepting where none is given; conflict-retro.sh and
# conflict-reviewing.sh run this script with --landing retro and --landing reviewing. The daemon
# judges the move to M a forward merge of main from M's parents, which GitHub's commit read answers,
# asks no review, the required check runs again at M, and the merger merges M once that check
# passed. The accepting test also drives a
# confirmed conflict through the daemon and a real Git merge by the merger. The driver is one test of
# packages/daemon/internal/daemon/conflict_after_review_live_test.go on the whole-daemon harness
# (lib/live-daemon-proof.sh): TestAForwardMergeInAcceptingAsksNoReviewLive,
# TestAForwardMergeInRetroAsksNoReviewLive or TestAForwardMergeInReviewingWaitsForItsChecksLive.
#
# Each control's driver is built from a scratch copy of this checkout carrying one change to the
# daemon's rules (scripts/e2e/scratch-world/mutate.mjs, through lib/controller-rig.sh's
# controller_rig_control_driver), and a control's run exits 0 only where the driver fails at its
# line:
#   approval-exact-head   reviewing: FAIL step3-a-merge-of-main-lands-in-reviewing at approval-stands-at-the-merge;
#                         accepting and retro: FAIL step3-a-merge-of-main-lands-in-<landing> at approval-carries-past-review
#                         (the approval set to no there returns the task to testing)
#   linked-approval-exact-head accepting and retro: FAIL step4-the-merger-merges-the-merge-once-its-checks-pass at merger-sees-linked-approval
#   carry-ignores-checks  FAIL step3-a-merge-of-main-lands-in-reviewing at waits-for-the-merges-checks
#   post-review-asks-implementer FAIL step-real-git-confirmed-conflict-after-review at post-review-conflict-waits-for-merger
#   told-each-tick        reviewing: FAIL step4-the-round-ends-once-the-merges-checks-pass at waits-for-the-merges-checks
#                         accepting and retro: FAIL step4-the-merger-merges-the-merge-once-its-checks-pass at merger-waits-for-the-merges-checks
# carry-ignores-checks takes --landing reviewing alone: past the review there is no review round
# waiting for the merge's checks. told-each-tick sends a message at each controller turn, so it
# fails the read each landing makes after two turns: it shows that read sees what a turn sends.
# In reviewing it sends once the daemon has judged the move to M; step 3 reads the reviewer's topic
# just after that judgement, so a turn landing in that moment would fail step 3 instead.
#
# Inputs: LEGION_TEST_PG_DSN, as lib/live-daemon-proof.sh reads it. The evidence directory is
# CONFLICT_ACCEPTING_EVIDENCE_DIR, CONFLICT_RETRO_EVIDENCE_DIR or CONFLICT_REVIEWING_EVIDENCE_DIR,
# by the landing, and a fresh temporary directory where that is unset. Run on Linux with go, git,
# jj, awk and python3, and bun and jq for a control; no agent or production credential is needed.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)

landing=accepting arm=check
while [ $# -gt 0 ]; do
  case $1 in
    --landing)
      case "${2:-}" in
        accepting | retro | reviewing) landing=$2 ;;
        *)
          echo "FAIL setup: --landing takes accepting, retro or reviewing, not '${2:-}'" >&2
          exit 2
          ;;
      esac
      shift 2
      ;;
    --control)
      [ -n "${2:-}" ] || {
        echo "FAIL setup: --control needs a name" >&2
        exit 2
      }
      arm=$2
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': conflict-accepting.sh takes --landing <phase> and, optionally, --control <name>" >&2
      exit 2
      ;;
  esac
done
case $landing in
  accepting) test=TestAForwardMergeInAcceptingAsksNoReviewLive evidence_dir=${CONFLICT_ACCEPTING_EVIDENCE_DIR:-} ;;
  retro) test=TestAForwardMergeInRetroAsksNoReviewLive evidence_dir=${CONFLICT_RETRO_EVIDENCE_DIR:-} ;;
  reviewing) test=TestAForwardMergeInReviewingWaitsForItsChecksLive evidence_dir=${CONFLICT_REVIEWING_EVIDENCE_DIR:-} ;;
esac
case $arm in
  check) ;;
  approval-exact-head)
    want="FAIL step3-a-merge-of-main-lands-in-${landing} at approval-stands-at-the-merge"
    if [ "$landing" != reviewing ]; then
      want="FAIL step3-a-merge-of-main-lands-in-${landing} at approval-carries-past-review"
    fi
    ;;
  linked-approval-exact-head)
    if [ "$landing" = reviewing ]; then
      echo "FAIL setup: linked-approval-exact-head takes accepting or retro: reviewing has no linked pull request" >&2
      exit 2
    fi
    want="FAIL step4-the-merger-merges-the-merge-once-its-checks-pass at merger-sees-linked-approval"
    ;;
  carry-ignores-checks)
    if [ "$landing" != reviewing ]; then
      echo "FAIL setup: carry-ignores-checks takes --landing reviewing alone: past the review there is no review round waiting for the checks" >&2
      exit 2
    fi
    want="FAIL step3-a-merge-of-main-lands-in-reviewing at waits-for-the-merges-checks"
    ;;
  post-review-asks-implementer)
    if [ "$landing" != accepting ]; then
      echo "FAIL setup: post-review-asks-implementer takes --landing accepting alone" >&2
      exit 2
    fi
    want="FAIL step-real-git-confirmed-conflict-after-review at post-review-conflict-waits-for-merger"
    ;;
  told-each-tick)
    if [ "$landing" = reviewing ]; then
      want="FAIL step4-the-round-ends-once-the-merges-checks-pass at waits-for-the-merges-checks"
    else
      want="FAIL step4-the-merger-merges-the-merge-once-its-checks-pass at merger-waits-for-the-merges-checks"
    fi
    ;;
  *)
    echo "FAIL setup: --control takes approval-exact-head, linked-approval-exact-head, carry-ignores-checks, post-review-asks-implementer or told-each-tick, not '$arm'" >&2
    exit 2
    ;;
esac
if [ "$arm" != check ]; then

evidence_dir=${evidence_dir:-$(mktemp -d "${TMPDIR:-/tmp}/conflict-$landing-$arm-evidence.XXXXXXXX")}
mkdir -p "$evidence_dir"
kit=$(mktemp -d "${TMPDIR:-/tmp}/conflict-$landing-kit.XXXXXXXX")
trap 'rm -rf "$kit"' EXIT
log=$evidence_dir/run.log
say() { echo "conflict-${landing}[$arm]: $*" | tee -a "$log"; }
die() {
  say "FAIL $1"
  exit "${2:-1}"
}
started_at=$(date +%s)
say "evidence $evidence_dir; head $(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown)"
for tool in bun jq; do
  command -v "$tool" >/dev/null || die "a control needs $tool on PATH"
done
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh disable=SC1091
. "$root/scripts/e2e/lib/controller-rig.sh"
controller_rig_control_driver "$arm" "$kit/copy" "$kit/driver" "$evidence_dir" "$log" || die "the $arm control's driver was not built"

status=0
(
  # lib/live-daemon-proof.sh empties `evidence` and `driver` as it loads.
  proof_evidence=$evidence_dir proof_driver=$kit/driver
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh disable=SC1091
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  live_daemon_proof "conflict $landing $arm" "conflict-$landing-$arm" "$test" "$proof_evidence" 20m "$proof_driver"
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
  live_daemon_proof "conflict $landing" "conflict-$landing" "$test" "$evidence_dir"
fi
