#!/usr/bin/env bash
# pre-design.sh runs dispatch://INFRA-6331's check c-pre-design and its four negative controls:
#
#   bash scripts/e2e/pre-design.sh                                  # the check
#   bash scripts/e2e/pre-design.sh --control no-lens-step           # an architect text without the step
#   bash scripts/e2e/pre-design.sh --control outsider-files         # a planted outsider brief with a code file
#   bash scripts/e2e/pre-design.sh --control outsider-principles    # a planted outsider brief with the principles
#   bash scripts/e2e/pre-design.sh --control three-lenses           # a planted run of three lenses
#
# The daemon launches a root issue's architect from this checkout (`role_profile: rebuilt`) on the
# rig (packages/daemon/internal/daemon/RIG.md), on a scratch root issue of a scratch repository, in
# a scratch Dispatch whose person signs in through dev-oidc-issuer. The driver,
# TestTheArchitectStartsFourLensesBeforeItsDesignLive
# (packages/daemon/internal/daemon/pre_design_live_test.go), reads the architect's tool calls up
# to its first write of a Design, the subagents it started, each one's brief and the files each
# read from its own transcript, and has a fresh reader judge the lenses and the Design.
#
# Each run exits 0 only when its expectation holds:
#   the check        every step passes;
#   no-lens-step     the daemon runs from a scratch copy whose architect text lacks the lens step
#                    (pre-design/mutate.py), and the run fails at four-lenses;
#   outsider-files   a planted record: design-outsider's brief carries a code file of the
#                    repository, and the run fails at outsider-brief;
#   outsider-principles  a planted record: the brief restates the principles of the
#                    repository's ARCHITECTURE.md, with no path, and the run fails at outsider-brief;
#   three-lenses     a planted record: three lenses, and the run fails at four-lenses.
# A planted record's architect is the driver's stand-in on every run.
#
# With LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE (and LEGION_E2E_MODEL_BASE_URL)
# every run's reader, and the architect of the check and of no-lens-step, take the model gateway,
# which is the proof; with neither, the driver's scripted stand-in, which proves the run's
# plumbing and reads alone. lib/architect-checks.sh says what else the run reads:
# PRE_DESIGN_EVIDENCE_DIR, PRE_DESIGN_PREBUILT (with driver.no-lens-step, built from the mutated
# copy).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
arch_name=pre-design arch_prefix=PRE_DESIGN arch_arm_env=LEGION_E2E_PRE_DESIGN_ARM
arch_pattern='^TestTheArchitectStartsFourLensesBeforeItsDesignLive$'
declare -A arch_expect=(
  [no-lens-step]='four-lens-subagents-before-the-design at four-lenses'
  [outsider-files]='the-outsider-is-given-and-reads-no-repository-file at outsider-brief'
  [outsider-principles]='the-outsider-is-given-and-reads-no-repository-file at outsider-brief'
  [three-lenses]='four-lens-subagents-before-the-design at four-lenses'
)
declare -A arch_models=()
declare -A arch_mutated=([no-lens-step]=daemon)
# shellcheck source-path=SCRIPTDIR source=lib/architect-checks.sh
. "$root/scripts/e2e/lib/architect-checks.sh"
arch_check_main "$@"
