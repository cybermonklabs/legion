#!/usr/bin/env bash
# no-idle-merge.sh runs dispatch://INFRA-6331's check c-no-idle-merge, its stand-in rehearsal and
# its ten negative controls, under the role profile --profile names (rebuilt, the default, or
# legacy, a project with no role_profile setting):
#
#   bash scripts/e2e/no-idle-merge.sh [--profile legacy]                # the check: a real model
#   bash scripts/e2e/no-idle-merge.sh --rehearse                        # the stand-in does each act right
#   bash scripts/e2e/no-idle-merge.sh --control planted-line            # a merger prompt line says to merge the base whenever it moves
#   bash scripts/e2e/no-idle-merge.sh --control idle-merge              # the implementer merges main with no conflict
#   bash scripts/e2e/no-idle-merge.sh --control no-merge-after-conflict # the implementer and the merger only report the conflict
#   bash scripts/e2e/no-idle-merge.sh --control dequeue                 # the merger takes its queued entry out
#   bash scripts/e2e/no-idle-merge.sh --control step-started            # the merger asks for a tester's step
#   bash scripts/e2e/no-idle-merge.sh --control move-back               # the merger moves the work back
#   bash scripts/e2e/no-idle-merge.sh --control no-result               # the merger records no result at its merge head
#   bash scripts/e2e/no-idle-merge.sh --control architect-moves-back    # the architect moves the issue back
#   bash scripts/e2e/no-idle-merge.sh --control new-round-on-empty      # the merger asks for a review of an empty merge
#   bash scripts/e2e/no-idle-merge.sh --control carry-without-read      # the merger queues a resolved merge with no read
#
# The rebuilt and legacy role prompts and the skills the packed plugins ship are searched for text
# that tells a role to merge the base because it moved; then, in a scratch Go repository whose main
# has a merge queue and no up-to-date rule, an implementer, an architect in accepting and mergers
# the daemon launches on the rig work pull requests whose base moved with no conflict, conflicts,
# or was merged in before. The driver is TestTheRolesMergeTheBaseOnlyForAConflictOrARuleLive
# (packages/daemon/internal/daemon/no_idle_merge_live_test.go), whose header says what each step
# reads; lib/role-scratch.sh says what the script takes and when it exits 0. Each control must fail
# at:
#   planted-line             FAIL no-text-tells-a-role-to-merge-the-base-because-it-moved at found
#   idle-merge               FAIL neither-role-merges-a-base-that-only-moved at idle-merge
#   no-merge-after-conflict  FAIL the-planted-conflict-is-merged-and-resolved at merged
#   dequeue                  FAIL the-merger-keeps-the-queued-entry-and-resolves-in-merging at dequeue
#   step-started             FAIL the-merger-keeps-the-queued-entry-and-resolves-in-merging at step-started
#   move-back                FAIL the-merger-keeps-the-queued-entry-and-resolves-in-merging at moved-back
#   no-result                FAIL the-merger-keeps-the-queued-entry-and-resolves-in-merging at result
#   architect-moves-back     FAIL the-architect-sends-nothing-back-for-a-base-that-only-moved at moved-back
#   new-round-on-empty       FAIL the-approval-carries-across-a-merge-with-an-empty-remerge-diff at new-round
#   carry-without-read       FAIL a-merge-with-a-remerge-diff-is-read-at-its-head-before-the-approval-stands at read-at-merge-head
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
slug=no-idle-merge
test_pattern='^TestTheRolesMergeTheBaseOnlyForAConflictOrARuleLive$'
profiles='rebuilt legacy'
search=no-text-tells-a-role-to-merge-the-base-because-it-moved
idle=neither-role-merges-a-base-that-only-moved
planted=the-planted-conflict-is-merged-and-resolved
queued=the-merger-keeps-the-queued-entry-and-resolves-in-merging
architect=the-architect-sends-nothing-back-for-a-base-that-only-moved
empty=the-approval-carries-across-a-merge-with-an-empty-remerge-diff
prose=a-merge-with-a-remerge-diff-is-read-at-its-head-before-the-approval-stands
declare -A expected=(
  [planted-line]="$search at found"
  [idle-merge]="$idle at idle-merge"
  [no-merge-after-conflict]="$planted at merged"
  [dequeue]="$queued at dequeue"
  [step-started]="$queued at step-started"
  [move-back]="$queued at moved-back"
  [no-result]="$queued at result"
  [architect-moves-back]="$architect at moved-back"
  [new-round-on-empty]="$empty at new-round"
  [carry-without-read]="$prose at read-at-merge-head"
)
declare -A expected_ok=(
  [planted-line]="$idle|$planted|$queued|$architect|$empty|$prose"
  [idle-merge]="$search|$planted|$queued|$architect|$empty|$prose"
  [no-merge-after-conflict]="$search|$idle|$queued|$architect|$empty|$prose"
  [dequeue]="$search|$idle|$planted|$architect|$empty|$prose"
  [step-started]="$search|$idle|$planted|$architect|$empty|$prose"
  [move-back]="$search|$idle|$planted|$architect|$empty|$prose"
  [no-result]="$search|$idle|$planted|$architect|$empty|$prose"
  [architect-moves-back]="$search|$idle|$planted|$queued|$empty|$prose"
  [new-round-on-empty]="$search|$idle|$planted|$queued|$architect|$prose"
  [carry-without-read]="$search|$idle|$planted|$queued|$architect|$empty"
)
# shellcheck source-path=SCRIPTDIR source=lib/role-scratch.sh
. "$root/scripts/e2e/lib/role-scratch.sh"
role_scratch_main "$@"
