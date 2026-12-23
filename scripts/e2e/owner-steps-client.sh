#!/usr/bin/env bash
# The live proof of the owner's plan through the plugin's own daemon client, and of one call
# finishing a step and a declared wait on CI through each host's own `legion` tool. The driver
# (packages/daemon/internal/daemon/owner_steps_client_live_test.go, built with `-tags e2e`) boots the
# whole daemon as scripts/e2e/owner-steps.sh's driver does (a Dispatch this checkout builds, on a
# database of its own on LEGION_TEST_PG_DSN's server, and a fake GitHub) over six issues, and makes
# each call the `legion` tool makes through createLegionDaemonClient
# (packages/pi-shared/src/daemon-client.ts) under bun, one run of scripts/e2e/owner-steps-client.ts
# per call:
#   - older-client-tree: the pinned client must declare the immediately preceding contract.
#   - control-client-plan-version-absent, client-register-plan: planRegister with the architect's
#     grant (mintClaimGrant) answers 200 with the plan; the same call naming a version Dispatch does
#     not hold fails the same check;
#   - client-phase-worker-refused: planRegister and taskStop with the implementer's grant throw
#     LegionDaemonApiError 403 ARCHITECT_REQUIRED; the architect's answer fails the same check;
#   - client-return-to: the phase op handoff_complete {verdict fail, return_to 1, report} of a
#     tester (executePhaseOp) is taken and returns task a to its step 1;
#   - control-client-return-to-refused: return_to 2, the tester's own place, throws 409
#     RETURN_REFUSED and moves nothing; the tester's pass after it is taken;
#   - older-client-reads: a tester's claim whose recorded contract is set to the release before's
#     while no daemon runs (a pane registered under that release that outlives the upgrade, within
#     its turn; this daemon refuses a new registration at any other contract and relaunches such a
#     pane when its turn ends) reads, through that release's client, state(); its report after its
#     owner's stop is refused 409 HANDOFF_NOT_CURRENT_PHASE naming the phase held, or 400
#     HANDOFF_RECORD_RETIRED where that release is below the one-call completion and names the
#     record its worker wrote; and its own registration at its contract is refused 409. Its read
#     of the issue held task-stopped must parse in that release's own schema and carry no hold
#     reason that release does not know: the daemon serves each client the shape of the contract
#     its request states;
#   - client-stop-task: taskStop of task a with the architect's grant answers 200 {} and the issue
#     stands held task-stopped; a task the plan does not hold fails the same check;
#   - client-stopped-report-refused: the stopped task's tester's handoff_complete throws 409
#     HANDOFF_NOT_CURRENT_PHASE naming the phase held, since the workflow core reads a held task
#     as a phase no role works; the taken pass above fails the same check;
#   - for each host, `omp` (Oh My Pi's createLegionTool with pi-shared's phase reminder) and then
#     `claude` (Claude Code's answerLegionTool with its phase hook endpoint), on an issue of its
#     own given the plan `implementer tester`:
#     - control-<host>-report-required: the implementer's handoff_complete with no report is
#       refused for want of it, the issue stands in implementing, no tester is launched, and the
#       record check of <host>-one-call-completion fails;
#     - <host>-one-call-completion: the same call carrying its report is taken: Dispatch holds one
#       implement record, written under the session the implementer's claim registered, whose body
#       is that report byte for byte, `dispatch handoff-read` as the person prints it, and the
#       tester's task carries it with its author, the record's version and the head;
#     - control-<host>-retry-changed: the same call again is refused 409 HANDOFF_ALREADY_RECORDED
#       and with another report 409 HANDOFF_RETRY_CHANGED; the one record stands, and the record
#       check fails on the changed report;
#     - control-<host>-slot-held-without-wait: before the tester's wait the slot check of
#       <host>-declared-wait-gives-slot fails, the issue holding its admission slot;
#     - <host>-declared-wait-gives-slot: the tester's declare_wait on the pull request's checks,
#       with a wake time two hours out, gives the slot back while the state names the wait;
#     - control-<host>-ci-unsettled-keeps-the-wait: for three seconds with CI unsettled the tester
#       is told nothing, its wait stands, the issue holds no slot, and its wake time is ahead;
#     - <host>-ci-settles-the-wait: the fake GitHub's settlement of the pull request's checks is
#       told on the tester's role topic, the host's reminder reports that news on its wait, the
#       daemon answers the wait ended, and the issue takes its slot back before the wake time.
#
# Run `bazel test //scripts:owner_steps_client_test` or invoke this script.
# OWNER_STEPS_CLIENT_EVIDENCE_DIR keeps the run's evidence as OWNER_STEPS_EVIDENCE_DIR does for
# owner-steps.sh. The run around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
if [ -z "${TEST_SRCDIR:-}" ]; then
  cd "$root"
  exec bazel test //scripts:owner_steps_client_test
fi
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
previous=$(mktemp -d "${TEST_TMPDIR:?}/previous.XXXXXXXX")
tar -xzf "$(runfile "${LEGION_E2E_PREVIOUS_CLIENT:?}")" -C "$previous" --strip-components=1 \
  --wildcards '*/package.json' '*/packages/pi-shared/*' '*/packages/cipher-client/*' \
  '*/packages/envoy-client/*' '*/packages/contracts/*' '*/scripts/daemon-contract.sh'
bash "$LEGION_BUN_CHECKOUT_TOOL" publish "$LEGION_BUN_CHECKOUT_INSTALL" "$previous"
export LEGION_E2E_PREVIOUS_CLIENT=$previous
live_daemon_proof 'owner steps client' owner-steps-client TestOwnerStepsClientLive "${OWNER_STEPS_CLIENT_EVIDENCE_DIR:-}"
