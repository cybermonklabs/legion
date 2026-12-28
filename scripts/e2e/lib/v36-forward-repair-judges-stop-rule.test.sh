#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

expect 'a marked stop reads marked' "$(judge_stop_marked "$marked")" true
expect 'a retirement with mark 0 proves no stop' "$(judge_stop_marked "$unmarked")" false
expect 'no row decides nothing about the mark' "$(judge_stop_marked null)" null
expect 'the stop-rule control holds on a marked stop kept at boot whose newer start ran once' "$(judge_stop_control true true true)" true
expect 'the stop-rule control decides nothing on an unmarked retirement, whatever it observed' "$(judge_stop_control false true true)" null
expect 'the stop-rule control decides nothing when the old daemon started the claim at boot' "$(judge_stop_control true false true)" null
expect 'the stop-rule control decides nothing when the newer start was not seen' "$(judge_stop_control true true true null)" null
expect 'the stop-rule control holds when the stop is kept at boot and under a deliver, and the newer start ran once' "$(judge_stop_control true true true true)" true
expect 'the stop-rule control decides nothing when the old daemon took the deliver or lost the stop under it' "$(judge_stop_control true true false true)" null
expect 'the stop-rule control decides nothing when only the last of its parts was not seen' "$(judge_stop_control true true true true null)" null
expect 'a retired claim with its mark is a stop on record' "$(judge_stop_record '{"state":"retired","retired":true,"retired_at_write_mark":7}' 0)" true
expect 'a queued claim that reads retired = true with a mark has no stop on record' \
  "$(judge_stop_record '{"state":"queued","retired":true,"retired_at_write_mark":7}' 0)" false
expect 'a stop fence the conversion carried is a stop on record' "$(judge_stop_record "$fenced" 0)" true
expect 'a converted claim whose fence row is missing has no stop on record' "$(judge_stop_record "$(jq -c '.stopped_start_row = 0' <<<"$fenced")" 0)" false
expect 'a fence a start was handed past has no stop on record' "$(judge_stop_record "$(jq -c '.last_start_row = 2 | .outbox_position = 2' <<<"$fenced")" 0)" false
expect 'a fence the outbox ids were not carried past has no stop on record' "$(judge_stop_record "$(jq -c '.stopped_start_row = 5' <<<"$fenced")" 0)" false
expect 'the fence form reads fenced' "$(judge_stop_fenced "$fenced")" true
expect 'no row decides nothing about the fence' "$(judge_stop_fenced null)" null
expect 'a plain queued claim with no open hold has no stop on record' "$(judge_stop_record "$quiet" 0)" false
expect 'a retirement with mark 0 and no open hold has no stop on record' "$(judge_stop_record '{"retired":true,"retired_at_write_mark":0}' 0)" false
expect 'a claim queued under an open stop hold has its stop on record' "$(judge_stop_record "$quiet" 1)" true
expect 'no claim row decides nothing about the stop record' "$(judge_stop_record null 0)" null
expect 'an unread hold count decides nothing about the stop record' "$(judge_stop_record "$quiet" '')" null

judges_wrong
