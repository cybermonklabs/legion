#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"
# shellcheck source-path=SCRIPTDIR source=v36-case-old-clients.sh
. "$lib/v36-case-old-clients.sh"

old=6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865
new=f93a51ade6a556c9ec9b8a8b4f154ef80e296bff
services="{\"commit\":\"$new\",\"binaries\":{\"envoy-dispatch\":\"a\",\"listener\":\"b\"}}"
expect 'services of the rollout commit beside the old daemon hold' "$(judge_rollout_world "$services" "{\"commit\":\"$old\"}" "$old" "$new")" true
expect 'services built from the old commit fail' \
  "$(judge_rollout_world "{\"commit\":\"$old\",\"binaries\":{\"envoy-dispatch\":\"a\",\"listener\":\"b\"}}" "{\"commit\":\"$old\"}" "$old" "$new")" false
expect 'a daemon of the rollout commit fails' "$(judge_rollout_world "$services" "{\"commit\":\"$new\"}" "$old" "$new")" false
expect 'a world with no listener binary fails' \
  "$(judge_rollout_world "{\"commit\":\"$new\",\"binaries\":{\"envoy-dispatch\":\"a\"}}" "{\"commit\":\"$old\"}" "$old" "$new")" false
expect 'no build record decides nothing' "$(judge_rollout_world null "{\"commit\":\"$old\"}" "$old" "$new")" null

report='{"summary":"s","head":"c0ffee","changes":["CHANGES.md"]}'
latest=$(jq -cn --arg b "$report" '{id: "h1", phase: "implement", version: 1, author: {kind: "session", id: "legion-daemon:OLDC"}, step_session: "ses_impl", body: $b}')
one='[{"id":"h1","phase":"implement","version":1}]'
expect 'the daemon'"'"'s record of the report holds' "$(judge_old_report 200 '' 200 "$latest" "$report" ses_impl legion-daemon:OLDC "$one" '"h1"')" true
expect 'the read before the report finds no record: the control fails' \
  "$(judge_old_report 200 '' 404 '{"code":"HANDOFF_NOT_FOUND"}' "$report" ses_impl legion-daemon:OLDC '[]' null)" false
expect 'a record by another author fails' \
  "$(judge_old_report 200 '' 200 "$(jq -c '.author.id = "ses_impl"' <<<"$latest")" "$report" ses_impl legion-daemon:OLDC "$one" '"h1"')" false
expect 'a record that dropped step_session fails' \
  "$(judge_old_report 200 '' 200 "$(jq -c 'del(.step_session)' <<<"$latest")" "$report" ses_impl legion-daemon:OLDC "$one" '"h1"')" false
expect 'a record holding another body fails' \
  "$(judge_old_report 200 '' 200 "$(jq -c '.body = "{}"' <<<"$latest")" "$report" ses_impl legion-daemon:OLDC "$one" '"h1"')" false
expect 'two implement records fail' \
  "$(judge_old_report 200 '' 200 "$latest" "$report" ses_impl legion-daemon:OLDC '[{"phase":"implement"},{"phase":"implement"}]' '"h1"')" false
expect 'a record that is not the one the daemon logged fails' \
  "$(judge_old_report 200 '' 200 "$latest" "$report" ses_impl legion-daemon:OLDC "$one" '"h9"')" false
expect 'a 200 completion with no record, though the daemon logged one, fails' \
  "$(judge_old_report 200 '' 404 '{}' "$report" ses_impl legion-daemon:OLDC '[]' '"h1"')" false
expect 'a 200 completion that recorded no handoff decides nothing' \
  "$(judge_old_report 200 '' 404 '{}' "$report" ses_impl legion-daemon:OLDC '[]' '""')" null
expect 'Dispatch refusing the daemon'"'"'s write fails' \
  "$(judge_old_report 502 DISPATCH_WRITE_FAILED 404 '{}' "$report" ses_impl legion-daemon:OLDC '[]' null)" false
expect 'a refusal before any Dispatch write decides nothing' \
  "$(judge_old_report 409 HANDOFF_NO_PULL_REQUEST 404 '{}' "$report" ses_impl legion-daemon:OLDC '[]' null)" null
expect 'no answer from the daemon decides nothing' "$(judge_old_report 000 '' 200 "$latest" "$report" ses_impl legion-daemon:OLDC "$one" null)" null
expect 'an unread Dispatch decides nothing' "$(judge_old_report 200 '' 500 null "$report" ses_impl legion-daemon:OLDC "$one" null)" null
expect 'an unread handoff list decides nothing' "$(judge_old_report 200 '' 200 "$latest" "$report" ses_impl legion-daemon:OLDC null '"h1"')" null

reg='{"status":200,"response":{"delivery":{"mode":"consumer"}}}'
entry='{"session_id":"ses_impl","plugin":"@sjawhar/pi-envoy","plugin_version":"16.12.1","delivery":"consumer"}'
expect 'a consumer registration, listed, holding the role and delivered to, holds' \
  "$(judge_old_client "$reg" "$entry" ses_impl true ses_impl 16.12.1)" true
expect 'the refused control is no old client' \
  "$(judge_old_client '{"status":409,"response":{"reason":"not_requested"}}' null '' false ctl 14.0.2)" false
expect 'a registration answered on the core path fails' \
  "$(judge_old_client '{"status":200,"response":{"delivery":{"mode":"core"}}}' "$entry" ses_impl true ses_impl 16.12.1)" false
expect 'a listing of another plugin version fails' \
  "$(judge_old_client "$reg" "$(jq -c '.plugin_version = "16.12.2"' <<<"$entry")" ses_impl true ses_impl 16.12.1)" false
expect 'a session not listed fails' "$(judge_old_client "$reg" null ses_impl true ses_impl 16.12.1)" false
expect 'a role held by another session fails' "$(judge_old_client "$reg" "$entry" ses_other true ses_impl 16.12.1)" false
expect 'a message that never arrived fails' "$(judge_old_client "$reg" "$entry" ses_impl false ses_impl 16.12.1)" false
expect 'no registration seen decides nothing' "$(judge_old_client null "$entry" ses_impl true ses_impl 16.12.1)" null
expect 'an unread session list decides nothing' "$(judge_old_client "$reg" '"unread"' ses_impl true ses_impl 16.12.1)" null
expect 'an unread delivery decides nothing' "$(judge_old_client "$reg" "$entry" ses_impl null ses_impl 16.12.1)" null

expect 'a 409 not_requested, unlisted, is the refusal' "$(judge_refused 409 '{"reason":"not_requested"}' null)" true
expect 'an accepted control fails' "$(judge_refused 200 '{}' null)" false
expect 'a refused control still listed fails' "$(judge_refused 409 '{"reason":"not_requested"}' "$entry")" false
expect 'a refusal for another reason decides nothing' "$(judge_refused 409 '{"reason":"consumer_error"}' null)" null
expect 'no answer decides nothing' "$(judge_refused 000 null null)" null
expect 'an unread session list decides nothing about the control' "$(judge_refused 409 '{"reason":"not_requested"}' '"unread"')" null

expect 'a held control passes the judge on' "$(oc_gate true false)" false
expect 'a control that did not hold leaves the judge undecided' "$(oc_gate null true)" null
expect 'a failed control leaves the judge undecided' "$(oc_gate false true)" null

judges_wrong
