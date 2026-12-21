#!/usr/bin/env bash
# The driver checks the architect's ordinary question and resume on one root, and the approved
# owner's design completion and release of a child architect on another.
# The evidence directory holds the resume task and the child's composed prompt.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
arch_name=mode-switch arch_prefix=MODE_SWITCH arch_arm_env=LEGION_E2E_MODE_SWITCH_ARM
arch_evidence=${MODE_SWITCH_EVIDENCE_DIR:-}
arch_prebuilt=${MODE_SWITCH_PREBUILT:-}
arch_pattern='^TestTheArchitectIsToldWhenItOwnsTheWorkLive$'
declare -A arch_mutated=()
# shellcheck source-path=SCRIPTDIR source=lib/architect-checks.sh
. "$root/scripts/e2e/lib/architect-checks.sh"
arch_check_main "$@"
