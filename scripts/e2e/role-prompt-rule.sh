#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
arm=check
while [ $# -gt 0 ]; do
  case $1 in
    --control)
      case "${2:-}" in
        unran-composition) arm=$2 ;;
        *)
          echo "FAIL setup: --control takes unran-composition, not '${2:-}'" >&2
          exit 2
          ;;
      esac
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --control <name>" >&2
      exit 2
      ;;
  esac
done
if [ -z "${LEGION_OMP_PATH:-}" ]; then
  echo "FAIL setup: LEGION_OMP_PATH is required: it names the Oh My Pi every pane of this proof runs (an absolute executable path). This proof launches real agents and guesses no build." >&2
  exit 1
fi
if [ ! -x "$LEGION_OMP_PATH" ]; then
  echo "FAIL setup: LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file" >&2
  exit 1
fi
if [ "$arm" = check ]; then
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  live_daemon_proof 'role prompt rule' role-prompt-rule \
    TestEveryRoleIsLaunchedWithTheRulesItsOwnPromptCarriesLive \
    "${ROLE_PROMPT_RULE_EVIDENCE_DIR:-}"
  exit 0
fi

control_evidence=${ROLE_PROMPT_RULE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/role-prompt-rule-$arm-evidence.XXXXXXXX")}
mkdir -p "$control_evidence"
kit=$(mktemp -d "${TMPDIR:-/tmp}/role-prompt-rule-$arm.XXXXXXXX")
trap 'rm -rf "$kit"' EXIT
say() { echo "role-prompt-rule[$arm]: $*" | tee -a "$control_evidence/control.log"; }
copy=$kit/copy
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
controller_rig_scratch_copy "$copy"
(cd "$copy" && bun install --frozen-lockfile) >>"$control_evidence/control.log" 2>&1
composer=$copy/packages/daemon/internal/prompts/prompts.go
mark='// the negative control: a sub-owner composition no process runs'
sed -i "s#^\(var subOwnerRoles = \[\]claim\.Role{.*claim\.RoleReviewer\)}\$#\1, claim.RoleMerger} $mark#" "$composer"
if [ "$(grep -cF "$mark" "$composer")" != 1 ]; then
  say "FAIL: the mutation did not apply: $composer holds no one subOwnerRoles line ending in claim.RoleReviewer to extend"
  exit 1
fi
say "the scratch copy's composer gives the sub-owner of a merger's task: $(grep -F "$mark" "$composer")"
driver=pass
(
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  root=$copy
  # A driver built before the mutation cannot see the extra composition.
  unset LEGION_E2E_DRIVER
  LEGION_E2E_CHECKOUT_ROOT=$copy live_daemon_proof "role prompt rule $arm" "role-prompt-rule-$arm" \
    TestEveryRoleIsLaunchedWithTheRulesItsOwnPromptCarriesLive "$control_evidence"
) || driver=fail
grep -E '^(ok|FAIL) step[0-9]' "$control_evidence/proof.log" | tee -a "$control_evidence/control.log" || true
if [ "$driver" = pass ]; then
  say "FAIL: the driver passed over a composer that gives a composition no process ran"
  exit 1
fi
if ! grep -qF 'FAIL step9-every-composition-prints-its-composed-size at composition-ran (' "$control_evidence/proof.log"; then
  say "FAIL: the driver failed somewhere other than step 9's composition-ran; see $control_evidence/proof.log"
  exit 1
fi
if ! grep -qF "the composer composes the sub-owner of a merger's task, and no process of this proof ran that composition" "$control_evidence/proof.log"; then
  say "FAIL: step 9 failed at composition-ran without naming the sub-owner of a merger's task; see $control_evidence/proof.log"
  exit 1
fi
say "PASS ($arm); evidence $control_evidence"
