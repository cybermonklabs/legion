#!/usr/bin/env bash
# one-provider.sh captures what dispatch://INFRA-6331's check c-one-provider searches, from this
# checkout and from the mutated copy of each of its two negative controls, and reads the default
# model roles Legion ships:
#
#   bash scripts/e2e/one-provider.sh                                  # this checkout
#   bash scripts/e2e/one-provider.sh --control prompt-family-rule     # a prompt line that requires another family
#   bash scripts/e2e/one-provider.sh --control code-family-refusal    # a code path that refuses the author's family
#
# The driver, TestOneProviderSearchAndDefaultRolesLive
# (packages/daemon/internal/daemon/one_provider_live_test.go, whose header says what each step
# reads), runs on the rig, which packs and installs pi-legion as a launch does. It searches the
# composed role prompts, the skills and agent definitions pi-legion ships and the daemon's code for
# a rule that requires a review by another model family: a regex names each line that speaks of a
# family, a provider or a cross-check, which the run keeps (audit-text-lines.json, and
# audit-code-lines.json with each line's context) and no model reads. It also reads the default
# model roles Legion ships (deploy/kubernetes/operator-route/overlay.yml, and the role each rebuilt
# agent names) and holds each cross-check role to another vendor family than the roles that write.
#
# Each run exits 0 once its driver passed every step, and its last line says CAPTURED:
#   the check            this checkout's lines;
#   prompt-family-rule   the lines of a scratch copy with a line planted in the reviewer's prompt
#                        that requires another family (scripts/e2e/scratch-world/mutate.mjs);
#   code-family-refusal  the lines of a scratch copy with a reachable path in RefusesRound that
#                        refuses a review by the author's family.
# Give each run its own ONE_PROVIDER_EVIDENCE_DIR under one directory, and the three captures stand
# beside each other, file for file.
#
# Inputs: LEGION_TEST_PG_DSN and LEGION_OMP_PATH, as lib/live-rig.sh reads them; jq, which
# pi-legion's skill partition is read with. ONE_PROVIDER_EVIDENCE_DIR, optional, is the evidence
# directory. ONE_PROVIDER_PREBUILT (or LIVE_RIG_PREBUILT), optional, names a build Job's directory
# of driver, legion, dispatch, envoy-listener, grants.json, driver-prompt-family-rule and
# driver-code-family-refusal (lib/scratch-world.sh).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/scratch-world.sh
. "$root/scripts/e2e/lib/scratch-world.sh"

sw_name=one-provider
sw_var=ONE_PROVIDER
sw_pattern='^TestOneProviderSearchAndDefaultRolesLive$'
sw_daemon='prompt-family-rule code-family-refusal'
scratch_world_main "$@"
