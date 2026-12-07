#!/usr/bin/env bash
# mode-switch.sh runs dispatch://INFRA-6331's check c-mode-switch and its two negative controls:
#
#   bash scripts/e2e/mode-switch.sh                              # the check
#   bash scripts/e2e/mode-switch.sh --control no-owning-notice   # a workflow without the message
#   bash scripts/e2e/mode-switch.sh --control no-owning-mode     # architect texts without the mode
#
# The daemon (`role_profile: rebuilt`) runs on the rig (packages/daemon/internal/daemon/RIG.md),
# with a scratch Dispatch whose person signs in through dev-oidc-issuer. The driver,
# TestTheArchitectIsToldWhenItOwnsTheWorkLive (packages/daemon/internal/daemon/mode_switch_live_test.go),
# registers one root's spec gate and has the person approve that version, and reads the
# design-approved notice the root's architect receives; has a second root wait on the person and
# the person approve, and reads the resume task that stands for the notice; and reads the composed
# prompt of the child architect the daemon launches under the first root. The architects' acts are
# the driver's script on the stand-in in every run, since every text the check reads is the
# daemon's; a fresh reader judges each text: the model gateway's, the cross-check model, where the
# run names LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE (and
# LEGION_E2E_MODEL_BASE_URL), which the check and each control need, and the stand-in's, which
# proves the plumbing alone, where it names neither.
#
# Each run exits 0 only when its expectation holds:
#   the check          every step passes;
#   no-owning-notice   the daemon runs from a scratch copy whose workflow adds the owning-the-work
#                      message to neither text (mode-switch/mutate.py), and the run fails at
#                      notice-owns-the-work and at resume-owns-the-work;
#   no-owning-mode     the daemon runs from a scratch copy whose architect texts give no
#                      owning-the-work mode, and the run fails at child-switch.
#
# lib/architect-checks.sh says what else the run reads: MODE_SWITCH_EVIDENCE_DIR,
# MODE_SWITCH_PREBUILT (with driver.no-owning-notice and driver.no-owning-mode, each built from its
# mutated copy).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
arch_name=mode-switch arch_prefix=MODE_SWITCH arch_arm_env=LEGION_E2E_MODE_SWITCH_ARM
arch_pattern='^TestTheArchitectIsToldWhenItOwnsTheWorkLive$'
declare -A arch_expect=(
  [no-owning-notice]='the-design-approved-notice-says-the-architect-owns-the-work at notice-owns-the-work|the-resume-task-says-the-architect-owns-the-work at resume-owns-the-work'
  [no-owning-mode]='the-child-architects-prompt-names-its-parents-approving-review-as-its-switch at child-switch'
)
declare -A arch_models=()
declare -A arch_mutated=([no-owning-notice]=daemon [no-owning-mode]=daemon)
# shellcheck source-path=SCRIPTDIR source=lib/architect-checks.sh
. "$root/scripts/e2e/lib/architect-checks.sh"
arch_check_main "$@"
