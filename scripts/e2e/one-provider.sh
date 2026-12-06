#!/usr/bin/env bash
# one-provider.sh runs dispatch://INFRA-6331's check c-one-provider and its three negative controls:
#
#   bash scripts/e2e/one-provider.sh                                  # the check
#   bash scripts/e2e/one-provider.sh --control prompt-family-rule     # a prompt line that requires another family
#   bash scripts/e2e/one-provider.sh --control code-family-refusal    # a code path that refuses the author's family
#   bash scripts/e2e/one-provider.sh --control family-wait            # a run that waits for another family
#
# The driver, TestOneProviderTreeWaitsForNoOtherFamilyLive
# (packages/daemon/internal/daemon/one_provider_live_test.go, whose header says what each step
# reads), searches the composed role prompts, the skills and agent definitions pi-legion ships and
# the daemon's code at the head for a rule that requires a review by another model family, a regex
# naming the lines and a fresh reader judging them; reads the default model roles Legion ships
# (deploy/kubernetes/operator-route/overlay.yml, and the role each rebuilt agent names) for the
# cross-check roles and the roles that write; and runs a scratch project on the rig with every model
# role set to the one model of one provider: an architect takes a spec through its review to its
# approval request, and a reviewer reviews a pull request whose acceptance its architect then makes.
#
# Each run exits 0 only when its expectation holds:
#   the check            every step passes: on the model gateway where the run names a key, its real
#                        run; on the stand-in otherwise, its rehearsal, which proves the plumbing
#                        alone, its reader scripted;
#   a control            the driver fails at its line:
#     prompt-family-rule   FAIL no-prompt-skill-or-agent-requires-another-family at prompt-family-rule
#     code-family-refusal  FAIL no-code-path-refuses-the-authors-family at code-family-refusal
#     family-wait          FAIL no-role-waits-for-another-family at no-family-wait
# Each control takes the gateway's fresh reader, since a scripted reader could only echo a verdict,
# and runs every pane on the stand-in: the run refuses a control with no gateway key (exit 2).
# prompt-family-rule and code-family-refusal run a driver built from a scratch copy carrying the plant
# (scripts/e2e/scratch-world/mutate.mjs) and end once the search has read; family-wait's spec
# architect (the stand-in's) reports a blocker for want of a reviewer of another family and waits.
#
# Inputs: LEGION_TEST_PG_DSN and LEGION_OMP_PATH, as lib/live-rig.sh reads them; jq, which pi-legion's
# skill partition is read with; the gateway's LEGION_E2E_MODEL_KEY_COMMAND (an Oh My Pi `!command`
# that prints the key) or LEGION_E2E_MODEL_KEY_FILE, LEGION_E2E_MODEL_BASE_URL and, optionally,
# LEGION_E2E_MODEL, for the check's real run and for each control. ONE_PROVIDER_EVIDENCE_DIR,
# optional, is the evidence directory. ONE_PROVIDER_PREBUILT (or LIVE_RIG_PREBUILT), optional, names
# a build Job's directory of driver, legion, dispatch, envoy-listener, grants.json,
# driver-prompt-family-rule and driver-code-family-refusal (lib/scratch-world.sh).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/scratch-world.sh
. "$root/scripts/e2e/lib/scratch-world.sh"

sw_name=one-provider
sw_var=ONE_PROVIDER
sw_pattern='^TestOneProviderTreeWaitsForNoOtherFamilyLive$'
declare -A sw_arms=(
  [prompt-family-rule]='FAIL no-prompt-skill-or-agent-requires-another-family at prompt-family-rule'
  [code-family-refusal]='FAIL no-code-path-refuses-the-authors-family at code-family-refusal'
  [family-wait]='FAIL no-role-waits-for-another-family at no-family-wait'
)
sw_daemon='prompt-family-rule code-family-refusal'
sw_reader='prompt-family-rule code-family-refusal family-wait'
scratch_world_main "$@"
