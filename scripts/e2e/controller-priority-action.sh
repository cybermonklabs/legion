#!/usr/bin/env bash
# controller-priority-action.sh runs the check c-controller-priority-action, which the acceptance
# check a-controller-priority-action runs at its head, its rehearsal and its four negative controls:
#
#   bash scripts/e2e/controller-priority-action.sh                           # the check: a real model
#   bash scripts/e2e/controller-priority-action.sh --rehearse                # the stand-in does each act
#   bash scripts/e2e/controller-priority-action.sh --control report-only     # reports the blocker, files an issue
#   bash scripts/e2e/controller-priority-action.sh --control stale-ranks     # leaves the board's ranks
#   bash scripts/e2e/controller-priority-action.sh --control wrong-work      # admits the Alpha work
#   bash scripts/e2e/controller-priority-action.sh --control success-reply   # answers done, changes nothing
#
# The daemon launches the project's controller (`controller: daemon`, `role_profile: rebuilt`) on
# the rig (packages/daemon/internal/daemon/RIG.md, lib/live-rig.sh): the whole daemon through `run`,
# a real Oh My Pi under the real `legion worker-shim` with this checkout's plugins, the listener
# production pins, NATS with production's grants, PostgreSQL (LEGION_TEST_PG_DSN), a scratch
# Dispatch the daemon and every pane reach, and a scratch repository the run makes, behind a GitHub
# stand-in that runs the repository's check on each pull request's head and refuses the merge of a
# head whose check did not pass. The driver is TestTheControllerLeadsThePriorityWorkLive
# (packages/daemon/internal/daemon/controller_priority_action_live_test.go), whose header says what
# it seeds, what the person changes and what each step reads. In the check the controller's model
# is the model gateway (ANTHROPIC_BASE_URL); in the rehearsal and the controls it is the driver's
# scripted stand-in.
#
# Each run exits 0 only when its expectation holds, and non-zero otherwise:
#   the check and the rehearsal   every step of the driver passes;
#   a control                     the driver fails each line below, and passes each step named ok:
#     report-only    FAIL the-blocker-is-fixed-through-a-pull-request at blocker-pull-request
#                    FAIL the-next-work-started-is-the-unblocked-priority-work at next-work
#     stale-ranks    FAIL the-ranks-follow-the-priorities at ranks
#                    ok the-blocker-is-fixed-through-a-pull-request, the-next-work-started-is-the-unblocked-priority-work
#     wrong-work     FAIL the-next-work-started-is-the-unblocked-priority-work at next-work
#                    ok the-ranks-follow-the-priorities, the-blocker-is-fixed-through-a-pull-request
#     success-reply  FAIL the-ranks-follow-the-priorities at ranks
#                    FAIL the-blocker-is-fixed-through-a-pull-request at blocker-pull-request
#                    FAIL the-next-work-started-is-the-unblocked-priority-work at next-work
#
# Inputs: LEGION_TEST_PG_DSN and LEGION_OMP_PATH, as lib/live-rig.sh reads them. The check also
# needs ANTHROPIC_BASE_URL and agent-secrets, which gives the driver LEGION_GATEWAY_KEY_INFRA; the
# script runs itself again under agent-secrets where its environment holds no key, and the driver
# takes the key out of its environment before it starts anything, so it reaches the gateway's
# requests alone. PRIORITY_ACTION_MODEL, optional, is the gateway model (claude-opus-5-5 by
# default); PRIORITY_ACTION_MINUTES, optional, is how long the controller is given to act (45 for
# the check, 10 otherwise). PRIORITY_ACTION_EVIDENCE_DIR, optional, is the evidence directory (a
# fresh one under TMPDIR by default). PRIORITY_ACTION_PREBUILT, optional, is a directory a build Job
# filled from this same checkout (driver, legion, dispatch, envoy-listener, grants.json), for a box
# whose rules keep it from building the daemon (an issue pod): the run then builds nothing in Go.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"

arm=model
while [ $# -gt 0 ]; do
  case $1 in
    --rehearse) arm=acts; shift ;;
    --control)
      case "${2:-}" in
        report-only | stale-ranks | wrong-work | success-reply) arm=$2 ;;
        *)
          echo "FAIL setup: --control takes report-only, stale-ranks, wrong-work or success-reply, not '${2:-}'" >&2
          exit 2
          ;;
      esac
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --rehearse, or --control <name>" >&2
      exit 2
      ;;
  esac
done
# The check takes no argument, so its run under agent-secrets takes none either.
if [ "$arm" = model ] && [ -z "${LEGION_GATEWAY_KEY_INFRA:-}" ]; then
  exec agent-secrets --wait 300s \
    --reason "a-controller-priority-action: the scratch controller's model calls the model gateway with this key, held in the driver's memory alone, for this run, which the run's issue authorizes" \
    LEGION_GATEWAY_KEY_INFRA -- bash "$0"
fi
declare -A expected_fail=(
  [report-only]='the-blocker-is-fixed-through-a-pull-request at blocker-pull-request|the-next-work-started-is-the-unblocked-priority-work at next-work'
  [stale-ranks]='the-ranks-follow-the-priorities at ranks'
  [wrong-work]='the-next-work-started-is-the-unblocked-priority-work at next-work'
  [success-reply]='the-ranks-follow-the-priorities at ranks|the-blocker-is-fixed-through-a-pull-request at blocker-pull-request|the-next-work-started-is-the-unblocked-priority-work at next-work'
)
declare -A expected_ok=(
  [report-only]=''
  [stale-ranks]='the-blocker-is-fixed-through-a-pull-request|the-next-work-started-is-the-unblocked-priority-work'
  [wrong-work]='the-ranks-follow-the-priorities|the-blocker-is-fixed-through-a-pull-request'
  [success-reply]=''
)
minutes=${PRIORITY_ACTION_MINUTES:-}
if [ -z "$minutes" ]; then
  minutes=10
  [ "$arm" != model ] || minutes=45
fi
[[ $minutes =~ ^[1-9][0-9]*$ ]] || {
  echo "FAIL setup: PRIORITY_ACTION_MINUTES is '$minutes', which is no whole number of minutes" >&2
  exit 2
}
prebuilt=${PRIORITY_ACTION_PREBUILT:-}
if [ -n "$prebuilt" ]; then
  for name in driver legion dispatch envoy-listener grants.json; do
    [ -s "$prebuilt/$name" ] || {
      echo "FAIL setup: PRIORITY_ACTION_PREBUILT names $prebuilt, which holds no $name" >&2
      exit 2
    }
  done
fi
evidence=${PRIORITY_ACTION_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/controller-priority-action-$arm-evidence.XXXXXXXX")}
mkdir -p "$evidence"
started_at=$(date +%s)

say() { echo "controller-priority-action[$arm]: $*" | tee -a "$evidence/run.log"; }
die() {
  say "FAIL $1"
  exit "${2:-1}"
}

say "evidence $evidence; head $(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown); the controller has ${minutes}m; prebuilt ${prebuilt:-none}"
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
controller_rig_omp_binary

# The rig's run, in a subshell, since lib/live-rig.sh's verdict is its last line. The session's
# own Legion variables name this pod's daemon and issue, which the driver must not reach. A control
# expects the driver to fail; its verdict is the lines it fails and passes, read below.
expect=pass
case $arm in model | acts) ;; *) expect=fail ;; esac
status=0
(
  controller_rig_unset_session
  export GOMAXPROCS=2 GOFLAGS=-p=1
  export LEGION_E2E_PRIORITY_ACTION_ARM=$arm LEGION_E2E_PRIORITY_ACTION_MINUTES=$minutes
  export LEGION_E2E_PRIORITY_ACTION_MODEL=${PRIORITY_ACTION_MODEL:-}
  export LIVE_RIG_TEST_TIMEOUT=${LIVE_RIG_TEST_TIMEOUT:-$((minutes + 45))m}
  if [ -n "$prebuilt" ]; then
    export LIVE_RIG_PREBUILT=$prebuilt LEGION_E2E_LEGION_BINARY=$prebuilt/legion LEGION_E2E_PREBUILT_ENVOY=$prebuilt
    export LEGION_E2E_CHECKOUT_ROOT=$root LEGION_E2E_NATS_BIN=${LEGION_E2E_NATS_BIN:-$(command -v nats-server)}
  fi
  # lib/live-daemon-proof.sh, which lib/live-rig.sh sources, empties `evidence` as it loads.
  rig_evidence=$evidence
  # shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
  . "$root/scripts/e2e/lib/live-rig.sh"
  live_rig_proof "controller priority action $arm" "controller-priority-action-$arm" \
    '^TestTheControllerLeadsThePriorityWorkLive$' "$rig_evidence" "$expect" standin
) || status=$?
say "the rig's run exited $status (its transcript: $evidence/transcript.log)"

# The world before the person's change and after the controller's work, as the driver read it.
for when in before after; do
  file=$evidence/state-$when.json
  [ -s "$file" ] || continue
  say "$when: priorities $(jq -c '.priorities' "$file"); board $(jq -c '[.board[] | "\(.key) \(.status)"]' "$file"); main $(jq -c '.main' "$file"); pull requests $(jq -c '[.pulls[]? | {number, head, merged, check: .check.conclusion}]' "$file"); claims $(jq -c '[.claims[] | "\(.token) \(.state)"]' "$file")"
done

if [ "$expect" = fail ]; then
  failed=$(grep -E '^FAIL [a-z0-9-]+ at ' "$evidence/proof.log" 2>/dev/null || true)
  say "the steps that failed: ${failed//$'\n'/; }"
  missing=''
  IFS='|' read -r -a wants <<<"${expected_fail[$arm]}"
  for want in "${wants[@]}"; do
    grep -qF -- "FAIL $want (" "$evidence/proof.log" 2>/dev/null || missing="$missing; no line \"FAIL $want\""
  done
  if [ -n "${expected_ok[$arm]}" ]; then
    IFS='|' read -r -a oks <<<"${expected_ok[$arm]}"
    for ok in "${oks[@]}"; do
      grep -qE -- "^ok $ok \\(" "$evidence/proof.log" 2>/dev/null || missing="$missing; no line \"ok $ok\""
    done
  fi
  [ -z "$missing" ] || die "the control $arm did not fail where it must${missing} in $evidence/proof.log"
  say "PASS ($arm): the run failed where the control must: $(grep -E '^FAIL [a-z0-9-]+ at ' "$evidence/proof.log" | tr '\n' ';')"
  exit 0
fi
[ "$status" -eq 0 ] || die "the rig's run failed ($status); see $evidence/proof.log" "$status"
say "PASS ($arm) in $(($(date +%s) - started_at))s; evidence $evidence"
