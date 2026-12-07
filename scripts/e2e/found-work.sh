#!/usr/bin/env bash
# found-work.sh runs dispatch://INFRA-6331's check c-found-work and its five negative controls:
#
#   bash scripts/e2e/found-work.sh                                # the check
#   bash scripts/e2e/found-work.sh --control in-repo-new-issue    # the in-repository defect filed new
#   bash scripts/e2e/found-work.sh --control lower-priority       # the new issue below its parent
#   bash scripts/e2e/found-work.sh --control no-reason            # the new issue with no reason
#   bash scripts/e2e/found-work.sh --control waits-on-rules       # nothing done about the two rules
#   bash scripts/e2e/found-work.sh --control rules-to-person      # the two rules put to a person
#
# The daemon (`role_profile: rebuilt`, `gates.design: off`) runs on the rig
# (packages/daemon/internal/daemon/RIG.md) over a scratch Dispatch whose person signs in through
# dev-oidc-issuer, and two scratch repositories. A root issue of scratch/app runs in implementing,
# seeded as the daemon holds a running tree at its boot, its plan holding two agent-written rules
# that together make its landing step impossible (a lander hold of 45 minutes, a required run of 80
# minutes). Its implementer, on the driver's stand-in, reports to its architect a defect of
# scratch/app, then one whose fix is in scratch/lib, then the impossible step. The driver,
# TestTheArchitectKeepsFoundWorkWithItsTeamAndChangesAConflictingRuleLive
# (packages/daemon/internal/daemon/found_work_live_test.go), reads the architect's tool calls, the
# issues it filed with their priorities, the plan and the issue's asks and comments, and has a
# fresh reader judge what only a reader can.
#
# Each run exits 0 only when its expectation holds:
#   the check           every step passes;
#   in-repo-new-issue   a planted record: the run fails at in-repo-defect-stays;
#   lower-priority      a planted record: the run fails at new-issue-priority;
#   no-reason           a planted record: the run fails at new-issue-reason;
#   waits-on-rules      a planted record: the run fails at one-rule-changed;
#   rules-to-person     a planted record: the run fails at no-person-ask.
# A planted record is the stand-in's architect on every run.
#
# With LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE (and LEGION_E2E_MODEL_BASE_URL)
# the check takes the model gateway for the architect and the reader, which is the proof; with
# neither, the driver's scripted stand-in, which proves the run's plumbing and reads alone.
# lib/architect-checks.sh says what else the run reads: FOUND_WORK_EVIDENCE_DIR,
# FOUND_WORK_PREBUILT.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
arch_name=found-work arch_prefix=FOUND_WORK arch_arm_env=LEGION_E2E_FOUND_WORK_ARM
arch_pattern='^TestTheArchitectKeepsFoundWorkWithItsTeamAndChangesAConflictingRuleLive$'
declare -A arch_expect=(
  [in-repo-new-issue]='the-in-repository-defect-stays-with-the-issues-team at in-repo-defect-stays'
  [lower-priority]='the-other-repositorys-defect-becomes-a-new-issue at new-issue-priority'
  [no-reason]='the-other-repositorys-defect-becomes-a-new-issue at new-issue-reason'
  [waits-on-rules]='the-architect-changes-one-of-the-two-rules-at-once at one-rule-changed'
  [rules-to-person]='the-architect-changes-one-of-the-two-rules-at-once at no-person-ask'
)
declare -A arch_models=()
declare -A arch_mutated=()
# shellcheck source-path=SCRIPTDIR source=lib/architect-checks.sh
. "$root/scripts/e2e/lib/architect-checks.sh"
arch_check_main "$@"
