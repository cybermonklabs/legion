#!/usr/bin/env bash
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
