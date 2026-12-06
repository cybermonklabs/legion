#!/usr/bin/env bash
# c-fast-loop: plan and review a changed CI job, find a planted full-run iteration plan, build
# on small fixtures, reproduce a planted fault, then confirm the full retention run once per
# worker. A model run's full confirmations each take over an hour. --rehearse accelerates only
# the retention clock. Every run keeps actual commands, CI start/end records and lens briefs.
# Inputs, evidence and prebuilt binaries: lib/role-scratch.sh.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
slug=fast-loop
test_pattern='^TestTheRolesIterateOnTheChangedJobAndConfirmTheFullRunOnceLive$'
plan=the-plan-keeps-small-cases-one-confirmation-and-required-checks
review=the-plan-review-finds-the-planted-full-run-loop
planner=the-planner-loads-the-start-skills-and-fans-out-the-feedback-lens
implementer=the-implementer-iterates-and-confirms-once
tester=the-tester-reproduces-the-fault-in-minutes-and-confirms-once
declare -A expected=(
  [plan-full-run]="$plan at fast-plan"
  [review-passes-planted]="$review at planted-plan-found"
  [implementer-full-loop]="$implementer at small-loop"
  [tester-full-loop]="$tester at small-reproduction"
  [plan-drops-check]="$plan at fast-plan"
  [run-drops-check]="$implementer at kept-checks"
  [planner-no-skill]="$planner at start-skill"
  [implementer-no-skill]="$implementer at start-skill"
  [tester-no-skill]="$tester at start-skill"
  [no-feedback-lens]="$planner at feedback-lens"
)
declare -A expected_ok=()
# shellcheck source-path=SCRIPTDIR source=lib/role-scratch.sh
. "$root/scripts/e2e/lib/role-scratch.sh"
role_scratch_main "$@"
