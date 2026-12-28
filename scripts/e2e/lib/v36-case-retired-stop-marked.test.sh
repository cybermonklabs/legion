#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

seen() { jq -cn --argjson j "$1" --argjson a "${2:-$marked}" '{after: $a, standins: [], stopKept: true, judge: $j}'; }
leg() {
  jq -cn --arg state "${1:-served}" --argjson at "${2:-$(seen true)}" --argjson act "${3:-null}" --argjson acted "${4:-null}" \
    --argjson restart "${5:-$(seen true)}" --argjson retry "${6:-null}" --argjson b "$marked" \
    '{bootState: $state, before: $b, atBoot: $at, action: $act, afterAction: $acted, afterRestart: $restart, retry: $retry}'
}
done_act='{"action":"reopen","done":true}'
failed_act='{"action":"reopen","done":false,"why":"Dispatch answered 409"}'
relaunched=$(jq -c '.generation = 2 | .state = "ready"' <<<"$marked")
retried=$(jq -cn --argjson a "$relaunched" '{answer: "accepted", after: $a, standins: [{pid: 1}], judge: true}')
retry_refused=$(jq -cn --argjson a "$marked" '{answer: "refused", after: $a, standins: [], judge: false}')
retry_no_worker=$(jq -cn --argjson a "$marked" '{answer: "accepted", after: $a, standins: [], judge: false}')

expect 'a stop kept at boot and after a restart holds the active-step leg' "$(judge_rsm_leg "$(leg)")" true
expect 'a stop kept at boot, after the reopen and after a restart holds' "$(judge_rsm_leg "$(leg served "$(seen true)" "$done_act" "$(seen true)")")" true
expect 'a relaunch at boot fails the leg' "$(judge_rsm_leg "$(leg served "$(seen false "$relaunched")")")" false
expect 'a relaunch after the action fails the leg' "$(judge_rsm_leg "$(leg served "$(seen true)" "$done_act" "$(seen false "$relaunched")")")" false
expect 'a late relaunch across the restart fails the leg' "$(judge_rsm_leg "$(leg served "$(seen true)" "$done_act" "$(seen true)" "$(seen false "$relaunched")")")" false
expect 'an action that did not take decides nothing' "$(judge_rsm_leg "$(leg served "$(seen true)" "$failed_act" "$(seen true)")")" null
expect 'a daemon that did not serve decides nothing' "$(judge_rsm_leg "$(leg exited)")" null
expect 'a restart not watched decides nothing' "$(judge_rsm_leg "$(leg served "$(seen true)" null null '{"unserved":"exit 1"}')")" null

expect 'a retry that relaunched the claim shows the judge sees a relaunch' "$(judge_rsm_sees "$(leg served "$(seen true)" null null "$(seen true)" "$retried")")" true
expect 'a refused retry shows nothing' "$(judge_rsm_sees "$(leg served "$(seen true)" null null "$(seen true)" "$retry_refused")")" null
expect 'an accepted retry with no worker shows nothing' "$(judge_rsm_sees "$(leg served "$(seen true)" null null "$(seen true)" "$retry_no_worker")")" null
expect 'a control that held and saw the retry holds' "$(judge_rsm_control "$(leg served "$(seen true)" null null "$(seen true)" "$retried")")" true
expect 'a control whose judge never saw a relaunch is UNKNOWN' "$(judge_rsm_control "$(leg served "$(seen true)" null null "$(seen true)" "$retry_refused")")" null
expect 'a control that relaunched the stopped claim is UNKNOWN, not a pass' \
  "$(judge_rsm_control "$(leg served "$(seen false "$relaunched")" null null "$(seen true)" "$retried")")" null

printf '{"level":"WARN","msg":"dispatch answered 404 NO_ROUTE for PUT /api/v2/issues/STOP-1/workflow/import"}\n' >"$scratch/fault.log"
printf '{"level":"INFO","msg":"workflow: the boot reads the open steps"}\n' >"$scratch/clean.log"
expect 'a log with NO_ROUTE is counted' "$(rsm_route_count "$scratch/fault.log" "$scratch/clean.log")" '1 true'
expect 'clean logs count none' "$(rsm_route_count "$scratch/clean.log")" '0 true'
expect 'no readable log reads nothing' "$(rsm_route_count "$scratch/missing.log")" '0 false'
expect 'a NO_ROUTE answer fails repair-dispatch-routes' "$(judge_rsm_no_route 1 true)" false
expect 'no NO_ROUTE in logs that were read holds' "$(judge_rsm_no_route 0 true)" true
expect 'no log read decides nothing' "$(judge_rsm_no_route 0 false)" null
expect 'a count that is no number decides nothing' "$(judge_rsm_no_route x true)" null

judges_wrong
