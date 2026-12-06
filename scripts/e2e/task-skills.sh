#!/usr/bin/env bash
# c-task-skills: the daemon's planner names a repository testing skill and a deployment review
# skill, then its implementer, tester and reviewer load fitting skills before acting. Repeat
# without named skills. --rehearse proves the plumbing with scripted model tool calls.
# --control planner-no-naming, tester-no-loading and unnamed-no-discovery run real models with
# the corresponding instruction removed from scratch copies of their composed prompts: the
# planner's plan names neither skill (names-a-skill), and the tester and the unnamed implementer
# read no skill they need (read).
# Inputs, evidence and prebuilt binaries: lib/role-scratch.sh.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
slug=task-skills
test_pattern='^TestTheTaskNamesSkillsAndEachWorkerLoadsThemBeforeActingLive$'
gateway_controls='planner-no-naming tester-no-loading unnamed-no-discovery'
declare -A expected=(
  [planner-no-naming]='the-plan-names-each-fitting-skill-for-its-step at names-a-skill'
  [tester-no-loading]='named-tester-loads-skills-before-acting at read'
  [unnamed-no-discovery]='unnamed-implementer-loads-skills-before-acting at read'
)
declare -A expected_ok=(
  [tester-no-loading]='the-plan-names-each-fitting-skill-for-its-step'
  [unnamed-no-discovery]='the-plan-names-each-fitting-skill-for-its-step'
)
# shellcheck source-path=SCRIPTDIR source=lib/role-scratch.sh
. "$root/scripts/e2e/lib/role-scratch.sh"
role_scratch_main "$@"
