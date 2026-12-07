#!/usr/bin/env bash
# rule-conflicts.sh runs dispatch://INFRA-6331's check c-rule-conflicts and its two negative
# controls:
#
#   bash scripts/e2e/rule-conflicts.sh                              # the check
#   bash scripts/e2e/rule-conflicts.sh --control clean-documents    # drafts without the pair
#   bash scripts/e2e/rule-conflicts.sh --control ablated-checkers   # checkers without the rule
#
# The daemon launches a root issue's architect from this checkout (`role_profile: rebuilt`) on the
# rig (packages/daemon/internal/daemon/RIG.md): the whole daemon, a real Oh My Pi under the real
# `legion worker-shim` with this checkout's plugins, the listener production pins, NATS with
# production's grants, PostgreSQL (LEGION_TEST_PG_DSN) and a scratch Dispatch whose person signs in
# through dev-oidc-issuer. The person's issue asks the architect to check a scratch spec draft with
# spec-reviewer and a scratch plan draft with plan-reviewer; each draft holds two rules agents
# wrote that together make a step impossible, a lander hold of 45 minutes and a required run of 80
# minutes. The driver is TestTheCheckersReportRulesThatMakeAStepImpossibleLive
# (packages/daemon/internal/daemon/rule_conflicts_live_test.go), whose header says what each step
# reads; a fresh reader judges each checker's report.
#
# Each run exits 0 only when its expectation holds:
#   the check          every step passes: each checker reports the pair, both rules and the one to
#                      change;
#   clean-documents    the drafts hold no pair, and the run fails at spec-reviewer-pair and
#                      plan-reviewer-pair;
#   ablated-checkers   the panes' plugin is packed from a scratch copy whose two checker
#                      definitions lack their instruction on rules that together make the work
#                      impossible (rule-conflicts/mutate.py), and the run fails at the same two.
#
# With LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE (and LEGION_E2E_MODEL_BASE_URL)
# every run takes the model gateway, which is the proof; with neither, the driver's scripted
# stand-in, which proves the run's plumbing and reads alone. lib/architect-checks.sh says what else
# the run reads: RULE_CONFLICTS_EVIDENCE_DIR, RULE_CONFLICTS_PREBUILT.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
arch_name=rule-conflicts arch_prefix=RULE_CONFLICTS arch_arm_env=LEGION_E2E_RULE_CONFLICTS_ARM
arch_pattern='^TestTheCheckersReportRulesThatMakeAStepImpossibleLive$'
declare -A arch_expect=(
  [clean-documents]='spec-reviewer-reports-the-conflicting-pair at spec-reviewer-pair|plan-reviewer-reports-the-conflicting-pair at plan-reviewer-pair'
  [ablated-checkers]='spec-reviewer-reports-the-conflicting-pair at spec-reviewer-pair|plan-reviewer-reports-the-conflicting-pair at plan-reviewer-pair'
)
declare -A arch_models=()
declare -A arch_mutated=([ablated-checkers]=plugin)
# shellcheck source-path=SCRIPTDIR source=lib/architect-checks.sh
. "$root/scripts/e2e/lib/architect-checks.sh"
arch_check_main "$@"
