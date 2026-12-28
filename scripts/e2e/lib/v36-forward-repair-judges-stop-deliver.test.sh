#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

deliver_obs() {
  jq -cn --arg answer "$1" --argjson owed "$2" --argjson up "$3" --argjson a "$4" --argjson reg "$5" --argjson kept "$6" \
    '{answer: $answer, owed: $owed, serving: $up, after: $a, standins: $reg, stopKept: $kept}'
}
expect 'the predecessor answer to a deliver is a refusal that names the retirement' \
  "$(answer_of 1 'legion claims deliver: the daemon answered 409 Conflict: deliver refused: the claim is retired' "$stop_refusal")" refused
expect 'a refused deliver with nothing owed and the stop on record holds stop-kept-after-deliver' \
  "$(judge_deliver_kept "$marked" "$(deliver_obs refused 0 true "$marked" '[]' true)")" true
expect 'an accepted deliver fails stop-kept-after-deliver' "$(judge_deliver_kept "$marked" "$(deliver_obs accepted 0 true "$marked" '[]' true)")" false
expect 'a deliver that queued owed work fails stop-kept-after-deliver' "$(judge_deliver_kept "$marked" "$(deliver_obs refused 1 true "$marked" '[]' true)")" false
expect 'a deliver that started the claim fails stop-kept-after-deliver' \
  "$(judge_deliver_kept "$marked" "$(deliver_obs refused 0 true "$ran_older" '[{"pid":1}]' true)")" false
expect 'a refused deliver whose stop is no longer on record fails stop-kept-after-deliver' \
  "$(judge_deliver_kept "$marked" "$(deliver_obs refused 0 true "$quiet" '[]' false)")" false
expect 'a deliver that got no answer decides nothing' "$(judge_deliver_kept "$marked" "$(deliver_obs failed 0 true "$marked" '[]' true)")" null
expect 'a deliver refused by a daemon gone afterwards decides nothing' "$(judge_deliver_kept "$marked" "$(deliver_obs refused 0 false "$marked" '[]' true)")" null
expect 'a deliver whose owed rows were not read decides nothing' "$(judge_deliver_kept "$marked" "$(deliver_obs refused null true "$marked" '[]' true)")" null

judges_wrong
