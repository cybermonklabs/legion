#!/usr/bin/env bash
# Task E c-quiet-tree gate arm (INFRA-9487). usage: quiet-tree-gate.sh <arm> <evidence dir>
# arms: missing-state (control: the goal-check reader loses claim state and last movement),
#       restored-notice (control: run at a commit that restores the old detector/notice),
#       before (subject at the build before the retirement), current (subject at the candidate or a head).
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
  restored-notice)
    grep -q '^--- FAIL: TestQuietTreeBranchLive (' "$log"
    grep -q 'old receipt session=.*seq=[0-9]' "$log"
    grep -q 'unexpected-quiet-tree-notice: controller received 1 old receipts and [1-9][0-9]* model inputs' "$log"
    ;;
  before)
    grep -q '^--- PASS: TestQuietTreeBranchLive (' "$log"
    grep -q 'controller ordinary receipt=1 old receipts=1 old model inputs=[1-9]' "$log"
    ;;
  current)
    grep -q '^--- PASS: TestQuietTreeBranchLive (' "$log"
    grep -q 'controller ordinary receipt=1 old receipts=0 old model inputs=0' "$log"
    ;;
esac
printf 'qualified %s\n' "$arm"
