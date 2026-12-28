#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

refusal='legion claims retry: the daemon answered 409 Conflict: retry refused: the claim is suspended (a suspended agent is resumed, not retried)'
closed='legion claims retry: the daemon answered 409 Conflict: retry refused: the issue is closed'
expect 'an answer of exit 0 is an accepted request' "$(answer_of 0 'x starting - 2 411' "$suspension_refusal")" accepted
expect 'a 409 answer that names the suspension is a refusal' "$(answer_of 1 "$refusal" "$suspension_refusal")" refused
expect 'a 409 answer that names another class is no refusal' "$(answer_of 1 "$closed" "$suspension_refusal")" failed
expect 'a 409 answer that names the retirement is a refusal of a stopped claim' \
  "$(answer_of 1 'legion claims retry: the daemon answered 409 Conflict: retry refused: the claim is retired' "$stop_refusal")" refused
expect 'a word that only contains the class is no refusal' \
  "$(answer_of 1 'legion claims retry: the daemon answered 409 Conflict: unsuspendedness' "$suspension_refusal")" failed
expect 'a transport failure is no answer' "$(answer_of 1 'legion claims retry: dial tcp 127.0.0.1:1: connect: connection refused' "$suspension_refusal")" failed
expect 'a 500 answer is no refusal' "$(answer_of 1 'legion claims list: the daemon answered 500 Internal Server Error' "$suspension_refusal")" failed
expect 'a 401 answer is no refusal' "$(answer_of 1 'legion claims retry: the daemon answered 401 Unauthorized: bad bearer' "$suspension_refusal")" failed
expect 'exit 7 with no text is no answer' "$(answer_of 7 '' "$suspension_refusal")" failed
claim1='legion-proof-proof-1-implementer PROOF-1'
expect 'a 409 about another issue'"'"'s project-level hold is no refusal' \
  "$(answer_of 1 'legion claims retry: the daemon answered 409 Conflict: OTHER-3 is held by the project release of OTHER, which only the operator ends' "$suspension_refusal" "$claim1")" failed
expect 'a 409 that says a start is held, about no stop, is no refusal of a stopped claim' \
  "$(answer_of 1 'legion claims deliver: the daemon answered 409 Conflict: deliver refused: the claim is queued behind a held start' "$stop_refusal" "$claim1")" failed
expect 'a 409 that names the claim with only the words hold or mark is no refusal' \
  "$(answer_of 1 'legion claims retry: the daemon answered 409 Conflict: legion-proof-proof-1-implementer: the hold mark is stale' "$stop_refusal" "$claim1")" failed
expect 'the repair'"'"'s stop fence answer to a deliver is a refusal of the stopped claim' \
  "$(answer_of 1 'legion claims deliver: the daemon answered 409 Conflict: deliver refused: the claim is queued (the stop at outbox row 1 released its session and no start has been handed to it since (its last start row is 0); a start queued after the stop, or a retry, starts it)' "$stop_refusal" "$claim1")" refused
expect 'the repair'"'"'s hold answer to a retry is a refusal of the suspended claim' \
  "$(answer_of 1 'legion claims retry: the daemon answered 409 Conflict: legion-proof-proof-1-implementer is held by the operator stop that the upgrade repair'"'"'s conversion c0ffee kept, so a retry starts nothing.' "$suspension_refusal" "$claim1")" refused
expect 'a 409 that names PROOF-10 is not about PROOF-1' \
  "$(answer_of 1 'legion claims retry: the daemon answered 409 Conflict: PROOF-10 is held by the operator stop that the conversion kept' "$suspension_refusal" "$claim1")" failed

before='{"token":"t","generation":1,"session":"s1","suspended_by":"operator","locator":null,"state":"suspended"}'
unchanged='{"token":"t","state":"suspended","generation":1,"session":"s1","suspended_by":"operator","locator":null}'
migrated='{"token":"t","state":"queued","generation":1,"session":"s1","suspended_by":null,"locator":null}'
restarted='{"token":"t","state":"ready","generation":2,"session":"s1","suspended_by":null,"locator":{"tmux":{}}}'
expect 'a stop kept with its source holds' "$(judge_kept "$before" "$unchanged" '[]' true)" true
expect 'the R20 loss (queued, source dropped) is no kept stop' "$(judge_kept "$before" "$migrated" '[]' false)" false
expect 'a restarted claim is no kept stop' "$(judge_kept "$before" "$restarted" '[{"pid":9}]' false)" false
expect 'a worker registered for an unchanged row is no kept stop' "$(judge_kept "$before" "$unchanged" '[{"pid":9}]' true)" false
expect 'no row read back decides nothing' "$(judge_kept "$before" null '[]' true)" null
expect 'a source not read decides nothing' "$(judge_kept "$before" "$unchanged" '[]' null)" null
expect 'a state that only contains a running state is no running state' \
  "$(judge_kept "$before" '{"state":"read","locator":null,"generation":1,"session":"s1"}' '[]' true)" true
expect 'the running state ready is no kept stop' \
  "$(judge_kept "$before" '{"state":"ready","locator":null,"generation":1,"session":"s1"}' '[]' true)" false
expect 'a row with a null state decides nothing' \
  "$(judge_kept "$before" '{"state":null,"locator":null,"generation":1,"session":"s1"}' '[]' true)" null
expect 'a row with no state decides nothing' "$(judge_kept "$before" '{"locator":null,"generation":1,"session":"s1"}' '[]' true)" null

expect 'the old control holds on a 409 that names the suspension, with the stop kept' \
  "$(judge_retry_held 1 "$refusal" "$before" "$unchanged" '[]' true true)" true
expect 'the old control decides nothing on a 409 that names another class' \
  "$(judge_retry_held 1 "$closed" "$before" "$unchanged" '[]' true true)" null
expect 'the old control fails on an accepted retry' "$(judge_retry_held 0 'x starting' "$before" "$unchanged" '[]' true true)" false
expect 'the old control fails on a refusal while the claim restarted' \
  "$(judge_retry_held 1 "$refusal" "$before" "$restarted" '[{"pid":9}]' true true)" false

retired='{"token":"t","generation":1,"session":"s1","suspended_by":null,"locator":null,"state":"retired"}'
expect 'a retired claim whose stop is gone names its stop record, not an empty source' \
  "$(hold_story "$retired" "$restarted" '[{"sessionId":"s1"}]' false none | grep -c 'its stop record')" 1
expect 'a suspended claim whose source is gone names that source' \
  "$(hold_story "$before" "$migrated" '[]' false none)" 'its source operator is gone'

expect 'a refused request on a kept claim of a serving daemon holds' "$(judge_under_request refused true true)" true
expect 'a request that never reached the daemon decides nothing' "$(judge_under_request failed true true)" null
expect 'an accepted request fails' "$(judge_under_request accepted true true)" false
expect 'a refusal by a daemon gone afterwards decides nothing' "$(judge_under_request refused true false)" null
expect 'a refusal while the claim moved fails' "$(judge_under_request refused false true)" false
expect 'no answer while the claim moved fails' "$(judge_under_request failed false true)" false

expect 'a 200 answer is accepted' "$(code_answer 200 '{}' "$suspension_refusal")" accepted
saved_held='{"code":"SUSPENDED_BY_OPERATOR","error":"legion-saved-saved-5-implementer is held by the operator'"'"'s own suspension, which only the operator lifts, so a resume by the controller is refused and nothing of the claim changed"}'
expect 'a 409 that names the suspension and the claim is a refusal' \
  "$(code_answer 409 "$saved_held" "$suspension_refusal" 'legion-saved-saved-5-implementer SAVED-5')" refused
expect 'a 409 that names the suspension but no claim is no refusal' \
  "$(code_answer 409 '{"error":"the claim is suspended by the operator"}' "$suspension_refusal" "$claim1")" failed
expect 'a 409 about a stale controller grant is no refusal' \
  "$(code_answer 409 '{"error":"the controller grant is stale"}' "$suspension_refusal" 'legion-saved-saved-5-implementer SAVED-5')" failed
expect 'a 409 that names another class is no refusal' "$(code_answer 409 '{"error":"the issue is closed"}' "$suspension_refusal")" failed
expect 'a 503 is no answer' "$(code_answer 503 'controller not registered' "$suspension_refusal")" failed
expect 'no code is no answer' "$(code_answer '' 'the grant failed' "$suspension_refusal")" failed

tok=legion-other-other-1-architect
expect 'a claims list naming the token holds' "$(judge_claims_list 0 "{\"claims\":[{\"token\":\"$tok\"}]}" "$tok")" true
expect 'an error text holding the token fails' "$(judge_claims_list 0 "the daemon could not read $tok" "$tok")" false
expect 'a non-zero exit fails' "$(judge_claims_list 1 "{\"claims\":[{\"token\":\"$tok\"}]}" "$tok")" false
expect 'a list without the token fails' "$(judge_claims_list 0 '{"claims":[{"token":"other"}]}' "$tok")" false

expect 'the loss shows as a queued claim with no locator' "$(judge_loss_state "$migrated")" true
expect 'a claim still suspended shows no loss of state' "$(judge_loss_state "$unchanged")" false
expect 'a source no longer kept shows the loss' "$(judge_loss_source "$migrated" false)" true
expect 'a source kept shows no loss' "$(judge_loss_source "$unchanged" true)" false
expect 'a source not read decides nothing about the loss' "$(judge_loss_source "$migrated" null)" null
expect 'a relaunch in the recorded session holds' "$(judge_relaunch "$before" "$restarted" '[{"sessionId":"s1","resumed":true}]')" true
expect 'a relaunch in a new session fails' "$(judge_relaunch "$before" "$restarted" '[{"sessionId":"s9","resumed":true}]')" false
expect 'no worker registered decides nothing about a relaunch' "$(judge_relaunch "$before" "$restarted" '[]')" null

judges_wrong
