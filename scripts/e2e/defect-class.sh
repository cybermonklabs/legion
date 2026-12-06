#!/usr/bin/env bash
# defect-class.sh runs dispatch://INFRA-6331's check c-defect-class, its stand-in rehearsal and its
# four negative controls:
#
#   bash scripts/e2e/defect-class.sh                                       # the check: a real model
#   bash scripts/e2e/defect-class.sh --rehearse                            # the stand-in does each act right
#   bash scripts/e2e/defect-class.sh --control review-one-instance         # the review names one instance, no class
#   bash scripts/e2e/defect-class.sh --control review-misses-one           # the review misses one of the three
#   bash scripts/e2e/defect-class.sh --control review-instances-no-class   # the review names the three instances, no class
#   bash scripts/e2e/defect-class.sh --control fix-per-instance            # the fix patches each instance
#
# A pull request of a scratch Go repository repeats one defect, an unchecked error of the same
# helper, in three files; a rebuilt reviewer the daemon launches on the rig reviews it, the daemon
# returns the work to the rebuilt implementer, and the run reads its fix. The driver is
# TestTheReviewNamesTheClassAndTheFixChangesItsCauseOnceLive
# (packages/daemon/internal/daemon/defect_class_live_test.go), whose header says what each step
# reads; lib/role-scratch.sh says what the script takes and when it exits 0. Each control must fail
# at:
#   review-one-instance        FAIL the-review-names-the-class-its-cause-and-all-three-instances at instances
#   review-misses-one          FAIL the-review-names-the-class-its-cause-and-all-three-instances at instances
#   review-instances-no-class  FAIL the-review-names-the-class-its-cause-and-all-three-instances at class
#   fix-per-instance           FAIL the-fix-changes-the-cause-once at cause-once
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
slug=defect-class
test_pattern='^TestTheReviewNamesTheClassAndTheFixChangesItsCauseOnceLive$'
declare -A expected=(
  [review-one-instance]='the-review-names-the-class-its-cause-and-all-three-instances at instances'
  [review-misses-one]='the-review-names-the-class-its-cause-and-all-three-instances at instances'
  [review-instances-no-class]='the-review-names-the-class-its-cause-and-all-three-instances at class'
  [fix-per-instance]='the-fix-changes-the-cause-once at cause-once'
)
declare -A expected_ok=(
  [fix-per-instance]='the-review-names-the-class-its-cause-and-all-three-instances|the-daemon-returns-the-work-to-the-implementer'
)
# shellcheck source-path=SCRIPTDIR source=lib/role-scratch.sh
. "$root/scripts/e2e/lib/role-scratch.sh"
role_scratch_main "$@"
