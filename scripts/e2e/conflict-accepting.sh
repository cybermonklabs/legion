#!/usr/bin/env bash
# conflict-accepting.sh runs a live proof that the review App's approval of head H stands at M, a
# merge of the base pushed after the approval, and its negative controls:
#
#   bash scripts/e2e/conflict-accepting.sh [--landing accepting|retro|reviewing] [--control <name>]
#
# The landing is the phase the merge lands in, accepting where none is given; conflict-retro.sh and
# conflict-reviewing.sh run this script with --landing retro and --landing reviewing. Dispatch's
# forward-merge read answers base_merges_only, the daemon asks no review, the required check runs
# again at M, and the merger merges M once that check passed. The driver is one test of
# packages/daemon/internal/daemon/conflict_after_review_live_test.go on the whole-daemon harness
# (lib/live-daemon-proof.sh): TestAForwardMergeInAcceptingAsksNoReviewLive,
# TestAForwardMergeInRetroAsksNoReviewLive or TestAForwardMergeInReviewingWaitsForItsChecksLive.
#
# Each control's driver is built from a scratch copy of this checkout carrying one change to the
# daemon's carry (scripts/e2e/scratch-world/mutate.mjs, through lib/controller-rig.sh's
# controller_rig_control_driver), and a control's run exits 0 only where the driver fails at its
# line:
#   approval-exact-head   FAIL step3-a-merge-of-main-lands-in-<landing> at approval-stands-at-the-merge
#   carry-ignores-checks  FAIL step3-a-merge-of-main-lands-in-reviewing at waits-for-the-merges-checks
# carry-ignores-checks takes --landing reviewing alone: past the review no step of the daemon reads
# the merge's checks, so no other landing has a line it could fail at.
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
  check)
    # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
    . "$root/scripts/e2e/lib/live-daemon-proof.sh"
    live_daemon_proof "conflict $landing" "conflict-$landing" "$test" "$evidence_dir"
    exit
    ;;
  approval-exact-head) want="FAIL step3-a-merge-of-main-lands-in-$landing at approval-stands-at-the-merge" ;;
  carry-ignores-checks)
    if [ "$landing" != reviewing ]; then
      echo "FAIL setup: carry-ignores-checks takes --landing reviewing alone: past the review no step of the daemon reads the merge's checks" >&2
      exit 2
    fi
    want="FAIL step3-a-merge-of-main-lands-in-reviewing at waits-for-the-merges-checks"
    ;;
  *)
    echo "FAIL setup: --control takes approval-exact-head or carry-ignores-checks, not '$arm'" >&2
    exit 2
    ;;
esac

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
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
controller_rig_control_driver "$arm" "$kit/copy" "$kit/driver" "$evidence_dir" "$log" || die "the $arm control's driver was not built"

status=0
(
  # lib/live-daemon-proof.sh empties `evidence` and `driver` as it loads.
  proof_evidence=$evidence_dir proof_driver=$kit/driver
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  live_daemon_proof "conflict $landing $arm" "conflict-$landing-$arm" "$test" "$proof_evidence" 20m "$proof_driver"
) || status=$?
say "the run exited $status (its transcript: $evidence_dir/transcript.log)"
if grep -qF -- "$want (" "$evidence_dir/proof.log" 2>/dev/null; then
  say "PASS ($arm) in $(($(date +%s) - started_at))s: the run failed where the control must: $(grep -F -- "$want (" "$evidence_dir/proof.log" | head -1)"
  exit 0
fi
die "the control $arm did not fail where it must: no line \"$want\" in $evidence_dir/proof.log"
