#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

fence_said='legion claims deliver: the daemon answered 409 Conflict: deliver refused: the claim is queued (the stop at outbox row 1 released its session and no start has been handed to it since (its last start row is 0); a start queued after the stop, or a retry, starts it)'
fence_obs() {
  jq -cn --arg said "$1" --argjson a "$2" --argjson kept "$(judge_stop_record "$2" 0)" \
    '{answer: "refused", said: $said, owed: 0, serving: true, after: $a, standins: [], stopKept: $kept, openHolds: "0"}'
}
expect 'a deliver refused with a 409 that names the fence row of a fenced claim holds stop-kept-after-deliver' \
  "$(judge_deliver_kept "$run6_before" "$(fence_obs "$fence_said" "$fenced")")" true
expect 'a fenced claim whose 409 names another outbox row decides nothing' \
  "$(judge_deliver_kept "$run6_before" "$(fence_obs 'legion claims deliver: the daemon answered 409 Conflict: deliver refused: the claim is queued (the stop at outbox row 12 released its session)' "$fenced")")" null
expect 'a fenced claim whose 409 names no outbox row decides nothing' \
  "$(judge_deliver_kept "$run6_before" "$(fence_obs 'legion claims deliver: the daemon answered 409 Conflict: deliver refused: the claim is stopped' "$fenced")")" null
expect 'a converted claim whose fence row is missing fails stop-kept-after-deliver' \
  "$(judge_deliver_kept "$run6_before" "$(fence_obs "$fence_said" "$(jq -c '.stopped_start_row = 0' <<<"$fenced")")")" false
expect 'a retired claim with its mark needs no fence row in its 409' \
  "$(judge_deliver_kept "$marked" "$(fence_obs 'legion claims deliver: the daemon answered 409 Conflict: deliver refused: the claim is retired (the claim is retired)' "$(jq -c '. + {state: "retired", stopped_start_row: 1}' <<<"$marked")")")" true

judges_wrong
