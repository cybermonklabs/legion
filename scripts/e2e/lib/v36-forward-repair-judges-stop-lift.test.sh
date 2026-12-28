#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

retried='{"state":"ready","generation":2,"session":"a38a66b751e0081f","locator":{"tmux":{}},"last_start_row":0,"stopped_start_row":0,"outbox_position":1}'
retry_of() { judge_newer_start_once accepted "$run6_before" "$1" '[{"pid":1}]' true "${2:-}"; }
expect 'f93a51ad: after the retry runs the claim, both readings at 0 hold newer-start-runs-once' "$(retry_of "$(read_as "$both" 0 "$retried")")" true
expect 'f93a51ad: a convertedStopRow still served after the retry fails, though the column reads 0' "$(retry_of "$(read_as "$both" 1 "$retried")")" false
expect 'f93a51ad: a column still fencing after the retry fails' "$(retry_of "$(read_as "$both" 0 "$(jq -c '.stopped_start_row = 1' <<<"$retried")")")" false
expect 'f93a51ad: a column the asked retry left nonzero fails, as that retry clears it' \
  "$(retry_of "$(read_as "$both" 0 "$(jq -c '.stopped_start_row = 1 | .last_start_row = 5' <<<"$retried")")")" false
expect 'f93a51ad: a start row above the fence may leave the column below the last start row' \
  "$(retry_of "$(read_as "$both" 0 "$(jq -c '.stopped_start_row = 1 | .last_start_row = 5' <<<"$retried")")" \
    '{"start":{"id":5,"write_mark":9},"startPending":false,"positionBefore":1}')" true
expect 'f93a51ad: a start row that ran the claim but left the column fencing fails' \
  "$(retry_of "$(read_as "$both" 0 "$(jq -c '.stopped_start_row = 7 | .last_start_row = 5 | .outbox_position = 7' <<<"$retried")")" \
    '{"start":{"id":5,"write_mark":9},"startPending":false,"positionBefore":1}')" false
expect 'f93a51ad: a convertedStopRow not read after the retry decides nothing' "$(retry_of "$(read_as "$both" null "$retried")")" null

expect 'da4f9a5c: after the retry a column at 0 holds' "$(retry_of "$(read_as "$column_only" null "$retried")")" true
expect 'da4f9a5c: after the retry a column still fencing fails' "$(retry_of "$(read_as "$column_only" null "$(jq -c '.stopped_start_row = 1' <<<"$retried")")")" false

judges_wrong
