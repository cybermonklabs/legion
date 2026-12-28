#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

expect 'an older start that never ran, read across the window, holds' \
  "$(judge_older_start "$(obs "$marked" "$quiet" false 0 "$older" true "$quiet_window")")" true
expect 'an older start not read across the window decides nothing' "$(judge_older_start "$(obs "$marked" "$quiet" false 0)")" null
expect 'an older start with an unread reading decides nothing' \
  "$(judge_older_start "$(obs "$marked" "$quiet" false 0 "$older" true '[null]')")" null
expect 'an older start that ran once the mark was dropped fails' "$(judge_older_start "$(obs "$marked" "$ran_older" false 1)")" false
expect 'an unmarked retirement does not get the marked verdict' "$(judge_older_start "$(obs "$unmarked" "$ran_older" false 1)")" null
expect 'an unmarked retirement that kept the start does not get the marked verdict either' \
  "$(judge_older_start "$(obs "$unmarked" "$quiet" false 0 "$older" true "$quiet_window")")" null
expect 'a start written after the mark is not the older start' "$(judge_older_start "$(obs "$marked" "$quiet" false 0 "$later" true "$quiet_window")")" null
expect 'an older start still queued decides nothing' "$(judge_older_start "$(obs "$marked" "$quiet" true 0 "$older" true "$quiet_window")")" null
expect 'a launch with no start newer than the stop fails' "$(judge_older_start "$(obs "$marked" "$ran_unstarted" false 1)")" false
expect 'a launch by a start the boot wrote after the stop fails: the driver writes none on this store' \
  "$(judge_older_start "$(obs "$marked" "$ran_newer" false 1)")" false
expect 'a run through the old row with no worker left and the generation unchanged fails' \
  "$(judge_older_start "$(obs "$marked" '{"token":"t","state":"queued","generation":1,"session":"s1","locator":null,"last_start_row":5}' false 0 "$older" true "$quiet_window")")" false
expect 'two launches, the old row first and a later start over it, fail' \
  "$(judge_older_start "$(obs "$marked" '{"token":"t","state":"ready","generation":3,"session":"s1","locator":{},"last_start_row":9}' false 1 "$older" true \
    '[{"row":null,"claim":{"state":"ready","generation":3,"last_start_row":9}}]')")" false
expect 'a reading that saw the old row run fails though the claim stopped again before the end' \
  "$(judge_older_start "$(obs "$marked" "$quiet" false 0 "$older" true \
    '[{"row":null,"claim":{"state":"queued","generation":1,"last_start_row":5}},{"row":null,"claim":{"state":"queued","generation":1,"last_start_row":3}}]')")" false
expect 'an old row a reading saw attempted fails' \
  "$(judge_older_start "$(obs "$marked" "$quiet" false 0 "$older" true '[{"row":{"attempts":1,"leased":false},"claim":{"state":"queued","generation":1,"last_start_row":3}}]')")" false
expect 'an old row a reading saw leased fails' \
  "$(judge_older_start "$(obs "$marked" "$quiet" false 0 "$older" true '[{"row":{"attempts":0,"leased":true},"claim":{"state":"queued","generation":1,"last_start_row":3}}]')")" false

expect 'an ordinary start that delivered once holds' "$(judge_start_once "$(obs "$quiet" "$ran_older" false 1)")" true
expect 'an ordinary start that ran twice fails' "$(judge_start_once "$(obs "$quiet" "$ran_older" false 2)")" false
expect 'an ordinary start dropped without a delivery fails' "$(judge_start_once "$(obs "$quiet" "$quiet" false 0)")" false
expect 'an ordinary start still queued decides nothing' "$(judge_start_once "$(obs "$quiet" "$quiet" true 0)")" null
ordinary_real='{"before":null,"start":{"id":43,"op":"start","kind":"supervise","role":"implementer","token":null,"write_mark":43},"after":{"over":null,"state":"idle","token":"legion-order-order-1-implementer","locator":{"tmux":{"pane":"%2","window":"@2"},"claim":"legion-order-order-1-implementer","runtime":"tmux","incarnation":"15300:209879"},"retired":false,"session":"99b9f632d2c97b39","generation":1,"stopped_at":null,"suspended_by":"","end_kept_task":null,"last_start_row":43,"release_stopped":null,"retired_at_write_mark":0},"startPending":false,"standins":1,"serving":true}'
expect 'the ordinary-start fixture, whose start creates the claim, holds when that start ran it once' "$(judge_start_once "$ordinary_real")" true
expect 'a start that created no claim and is gone fails' "$(judge_start_once "$(jq -c '.after = null' <<<"$ordinary_real")")" false
expect 'a start that created no claim yet and still waits decides nothing' \
  "$(judge_start_once "$(jq -c '.after = null | .startPending = true' <<<"$ordinary_real")")" null
expect 'a created claim that another start ran fails' "$(judge_start_once "$(jq -c '.after.last_start_row = 50' <<<"$ordinary_real")")" false
expect 'a created claim run twice by its start fails' "$(judge_start_once "$(jq -c '.after.generation = 2' <<<"$ordinary_real")")" false
expect 'a created claim no start ran, with its start gone, fails' "$(judge_start_once "$(jq -c '.after.last_start_row = 0' <<<"$ordinary_real")")" false
expect 'a created claim its start ran with no worker registered decides nothing' "$(judge_start_once "$(jq -c '.standins = 0' <<<"$ordinary_real")")" null

expect 'a newer start that ran once holds' "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1}]' true)" true
expect 'a refused newer start fails' "$(judge_newer_start_once refused "$marked" "$marked" '[]' true)" false
expect 'a newer start that ran twice fails' "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1},{"pid":2}]' true)" false
expect 'a newer start two generations on fails' \
  "$(judge_newer_start_once accepted "$marked" '{"generation":3,"state":"ready"}' '[{"pid":1}]' true)" false
expect 'an accepted newer start no worker registered for decides nothing' "$(judge_newer_start_once accepted "$marked" "$quiet" '[]' true)" null
expect 'a newer start on a daemon gone afterwards decides nothing' "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1}]' false)" null
expect 'a newer start row the claim took holds' \
  "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1}]' true '{"start":{"id":9,"write_mark":9},"startPending":false,"positionBefore":8}')" true
expect 'a newer start row gone without running the claim fails' \
  "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1}]' true '{"start":{"id":12,"write_mark":12},"startPending":false,"positionBefore":8}')" false
expect 'a newer start row still queued decides nothing' \
  "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1}]' true '{"start":{"id":9,"write_mark":9},"startPending":true,"positionBefore":8}')" null
expect 'a start row whose write mark is not above the stop'"'"'s is no newer start' \
  "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1}]' true '{"start":{"id":9,"write_mark":6},"startPending":false,"positionBefore":8}')" null
expect 'a start row whose write mark was not read is newer when its id is above the ids handed out before the retry' \
  "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1}]' true '{"start":{"id":9},"startPending":false,"positionBefore":8}')" true
expect 'a start row whose write mark was not read and whose id is not above them decides nothing' \
  "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1}]' true '{"start":{"id":9},"startPending":false,"positionBefore":9}')" null

judges_wrong
