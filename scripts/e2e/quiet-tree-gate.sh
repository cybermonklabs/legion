#!/usr/bin/env bash
# Task E c-quiet-tree gate arm (INFRA-9487). usage: quiet-tree-gate.sh <arm> <evidence dir>
# Reading (B), design gate on, the goal check reads the quiet tree:
#   current          subject at the branch head: the goal document names the stuck task; the controller gets nothing.
#   before           the build before the retirement (4e4000c0): the same, and the controller gets the old notice.
#   missing-state    control (3): the goal check's read loses claim state and last movement -> document fails.
#   restored-notice  control (1) at the head with the old notice restored -> the controller gets it -> fails.
# Reading (A), design gate off, the daemon's notice alone carries the fact:
#   design-off                      subject at the branch head: one tree-stalled notice at the root's architect,
#                                   nothing about the tree in the same controller session.
#   design-off-before               4e4000c0: the same observer sees the old controller notice.
#   design-off-restored-notice      control (1) at the head with the old notice restored -> fails on the controller.
#   design-off-no-architect-notice  control (2) at the head with the architect notice left out -> fails on the
#                                   missing architect receipt, not passing on controller silence.
set -euo pipefail
. "$(dirname "$0")/lib/subreaper.sh"
root=$(cd "$(dirname "$0")/../.." && pwd)
. "$root/scripts/e2e/lib/controller-rig.sh"
. "$root/scripts/e2e/lib/live-rig.sh"
controller_rig_omp_binary
controller_rig_unset_session
export LEGION_E2E_CHECKOUT_ROOT="$root" LEGION_E2E_REPO_ROOT="$root"
arm=${1:?missing arm}
evidence=${2:?missing evidence path}
case "$arm" in
  missing-state) mode=missing-state expect=fail ;;
  restored-notice) mode=current expect=fail ;;
  before) mode=before expect=pass ;;
  current) mode=current expect=pass ;;
  design-off) mode=design-off expect=pass ;;
  design-off-before) mode=design-off-before expect=pass ;;
  design-off-restored-notice | design-off-no-architect-notice | design-off-duplicate-notice | design-off-no-duration) mode=design-off expect=fail ;;
  *) echo "unknown arm $arm" >&2; exit 2 ;;
esac
QUIET_TREE_BRANCH_ARM="$mode" LIVE_RIG_LISTENER=checkout LIVE_RIG_DISPATCH=checkout \
  live_rig_proof "quiet tree $arm" "quiet-tree-$arm" '^TestQuietTreeBranchLive$' "$evidence" "$expect" standin
log="$evidence/proof.log"
case "$arm" in
  missing-state)
    grep -q '^--- FAIL: TestQuietTreeBranchLive (' "$log"
    grep -q 'goal-document-missing-stuck-task: .*The state does not identify a stuck task' "$log"
    ;;
  restored-notice | design-off-restored-notice)
    grep -q '^--- FAIL: TestQuietTreeBranchLive (' "$log"
    grep -q 'old receipt session=.*seq=[0-9]' "$log"
    grep -q 'unexpected-quiet-tree-notice: controller received 1 old receipts and [1-9][0-9]* model inputs' "$log"
    ;;
  design-off-no-architect-notice)
    grep -q '^--- FAIL: TestQuietTreeBranchLive (' "$log"
    grep -q 'design-off-missing-architect-notice: architect received 0 tree-stalled receipts and 0 model inputs' "$log"
    ;;
  design-off-duplicate-notice)
    # control (7): the once-per-stall guard bypassed; the exactly-one architect assertion must fire on a count above 1.
    grep -q '^--- FAIL: TestQuietTreeBranchLive (' "$log"
    grep -qE 'design-off-missing-architect-notice: architect received ([2-9]|[1-9][0-9]+) tree-stalled receipts' "$log"
    ;;
  design-off-no-duration)
    # control (8): the notice leaves out the quiet duration; the notice-content assertion must fire.
    grep -q '^--- FAIL: TestQuietTreeBranchLive (' "$log"
    grep -q 'design-off-notice-text: the architect.s notice does not name .* and its quiet hours' "$log"
    ;;
  before)
    grep -q '^--- PASS: TestQuietTreeBranchLive (' "$log"
    grep -q 'controller ordinary receipt=1 old receipts=1 old model inputs=[1-9]' "$log"
    ;;
  current)
    grep -q '^--- PASS: TestQuietTreeBranchLive (' "$log"
    grep -q 'controller ordinary receipt=1 old receipts=0 old model inputs=0' "$log"
    ;;
  design-off)
    grep -q '^--- PASS: TestQuietTreeBranchLive (' "$log"
    grep -q 'design-off architect tree-stalled receipts=1 model inputs=[1-9][0-9]* published=1 told=1; controller ordinary receipt=1 old receipts=0 old model inputs=0 later entries naming the root=0' "$log"
    ;;
  design-off-before)
    grep -q '^--- PASS: TestQuietTreeBranchLive (' "$log"
    grep -q 'design-off controller ordinary receipt=1 old receipts=1 old model inputs=[1-9]' "$log"
    ;;
esac
printf 'qualified %s\n' "$arm"
