#!/usr/bin/env bash
# mode-switch.sh captures the owning-the-work texts from this checkout and from the mutated copy
# of each of its two negative controls:
#
#   bash scripts/e2e/mode-switch.sh                              # this checkout
#   bash scripts/e2e/mode-switch.sh --control no-owning-notice   # a workflow without the message
#   bash scripts/e2e/mode-switch.sh --control no-owning-mode     # architect texts without the mode
#
# The daemon runs on the rig (packages/daemon/internal/daemon/RIG.md),
# with a scratch Dispatch whose person signs in through dev-oidc-issuer. The driver,
# TestTheArchitectIsToldWhenItOwnsTheWorkLive (packages/daemon/internal/daemon/mode_switch_live_test.go),
# has one root's architect give its plan and the person approve that root's spec, and keeps the
# design-approved notice the root's architect receives; has a second root's architect, which gives
# no plan, ask the person a question so the root waits on them, and the person approve its spec,
# and keeps the resume task that stands for the notice; and keeps the composed prompt of the child
# architect the daemon launches under the first root. The architects' acts are the driver's script
# on the stand-in in every run, since every text the run keeps is the daemon's.
# No model reads a kept text: design-approved-notice.txt (and design-approved-notice.json, as the
# listener stored it), resume-task.txt and child-architect-prompt.md in the evidence directory are
# for the person or agent who runs the check to read.
#
# Each run exits 0 once its driver captured every text, and its last line says CAPTURED:
#   the check          this checkout's texts;
#   no-owning-notice   the texts of a scratch copy whose workflow adds the owning-the-work message
#                      to neither the notice nor the resume task (mode-switch/mutate.py);
#   no-owning-mode     the texts of a scratch copy whose architect texts give no owning-the-work
#                      mode.
# Give each run its own MODE_SWITCH_EVIDENCE_DIR under one directory, and the three captures stand
# beside each other, file for file.
#
# lib/architect-checks.sh says what else the run reads: MODE_SWITCH_EVIDENCE_DIR,
# MODE_SWITCH_PREBUILT (with driver.no-owning-notice and driver.no-owning-mode, each built from its
# mutated copy).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
arch_name=mode-switch arch_prefix=MODE_SWITCH arch_arm_env=LEGION_E2E_MODE_SWITCH_ARM
arch_evidence=${MODE_SWITCH_EVIDENCE_DIR:-}
arch_prebuilt=${MODE_SWITCH_PREBUILT:-}
arch_pattern='^TestTheArchitectIsToldWhenItOwnsTheWorkLive$'
declare -A arch_mutated=([no-owning-notice]=daemon [no-owning-mode]=daemon)
# shellcheck source-path=SCRIPTDIR source=lib/architect-checks.sh
. "$root/scripts/e2e/lib/architect-checks.sh"
arch_check_main "$@"
