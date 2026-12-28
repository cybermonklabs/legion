#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

held_obs() {
  jq -cn --argjson a "$1" --argjson reg "$2" --argjson kept "$3" '{after: $a, standins: $reg, stopKept: $kept}'
}
expect 'a marked stop still retired at boot holds not-started-at-boot' "$(judge_stop_held "$marked" "$(held_obs "$marked" '[]' true)")" true
expect 'a plain queued claim with no stop record fails not-started-at-boot' "$(judge_stop_held "$marked" "$(held_obs "$quiet" '[]' false)")" false
expect 'a claim queued under an open stop hold holds not-started-at-boot' "$(judge_stop_held "$marked" "$(held_obs "$quiet" '[]' true)")" true
expect 'a claim the boot started fails not-started-at-boot' "$(judge_stop_held "$marked" "$(held_obs "$ran_older" '[{"pid":1}]' true)")" false
expect 'a stop record not read decides nothing at boot' "$(judge_stop_held "$marked" "$(held_obs "$marked" '[]' null)")" null
expect 'a claim kept by its stop fence with no worker and no launch holds not-started-at-boot' \
  "$(judge_stop_held "$run6_before" "$(held_obs "$fenced" '[]' "$(judge_stop_record "$fenced" 0)")")" true
expect 'a converted claim whose fence row is missing fails not-started-at-boot' \
  "$(judge_stop_held "$run6_before" "$(held_obs "$(jq -c '.stopped_start_row = 0' <<<"$fenced")" '[]' "$(judge_stop_record "$(jq -c '.stopped_start_row = 0' <<<"$fenced")" 0)")")" false
launched='{"state":"ready","generation":2,"session":"a820fc9aa95f05d1","locator":{"tmux":{}},"last_start_row":0,"stopped_start_row":1,"outbox_position":1}'
expect 'a boot that launched the fenced claim from the stale start fails not-started-at-boot' \
  "$(judge_stop_held "$run6_before" "$(held_obs "$launched" '[{"pid":1}]' "$(judge_stop_record "$launched" 0)")")" false
handed=$(jq -c '.last_start_row = 2 | .outbox_position = 2' <<<"$fenced")
expect 'a boot that handed the claim a start past its fence fails not-started-at-boot' \
  "$(judge_stop_held "$run6_before" "$(held_obs "$handed" '[]' "$(judge_stop_record "$handed" 0)")")" false
expect 'a refused deliver with nothing owed holds' "$(judge_no_new_work refused 0 true)" true
expect 'a deliver that never reached the daemon decides nothing' "$(judge_no_new_work "$(answer_of 7 '' "$stop_refusal")" 0 true)" null
expect 'an accepted deliver fails' "$(judge_no_new_work accepted 0 true)" false
expect 'an owed task fails whatever the answer' "$(judge_no_new_work failed 1 true)" false
expect 'a refusal by a daemon gone afterwards decides nothing' "$(judge_no_new_work refused 0 false)" null
expect 'an owed count that is no number decides nothing' "$(judge_no_new_work refused x true)" null

judges_wrong
