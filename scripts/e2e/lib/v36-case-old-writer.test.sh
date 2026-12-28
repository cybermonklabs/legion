#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=../v36-forward-repair.sh
. "$lib/../v36-forward-repair.sh"
# shellcheck source-path=SCRIPTDIR source=v36-case-old-writer.sh
. "$lib/v36-case-old-writer.sh"
set +e
wrong=0
expect() {
  if [ "$2" = "$3" ]; then
    printf 'ok    %s\n' "$1"
  else
    printf 'WRONG %s: got %s, want %s\n' "$1" "$2" "$3"
    wrong=$((wrong + 1))
  fi
}

captured='{"cutover":[{"state":"converted","capture":{"20261225235301":"captured"}}],"holds":[{"class":"operator","consumed":false}],"claim":{"state":"queued","locator":null}}'
expect 'captured holds on one converted row with an unconsumed operator hold of the claim' "$(judge_ow_captured "$captured")" true
expect 'captured fails on a store the bare candidate migrated, with no cutover row' \
  "$(judge_ow_captured '{"cutover":[],"holds":[],"claim":{"state":"queued","locator":null}}')" false
expect 'captured fails on a conversion that lost the late suspension' \
  "$(judge_ow_captured "$(jq -c '.holds = []' <<<"$captured")")" false
expect 'captured fails when the hold was consumed' \
  "$(judge_ow_captured "$(jq -c '.holds[0].consumed = true' <<<"$captured")")" false
expect 'captured fails on a controller hold where the operator stopped the claim' \
  "$(judge_ow_captured "$(jq -c '.holds[0].class = "controller"' <<<"$captured")")" false
expect 'captured fails on a native row, which captured nothing' \
  "$(judge_ow_captured "$(jq -c '.cutover[0].state = "native"' <<<"$captured")")" false
expect 'captured fails when the held claim was started' \
  "$(judge_ow_captured "$(jq -c '.claim.locator = {"kind":"tmux"}' <<<"$captured")")" false
expect 'captured decides nothing when the cutover was unread' "$(judge_ow_captured "$(jq -c '.cutover = null' <<<"$captured")")" null
expect 'captured decides nothing when the claim is gone' "$(judge_ow_captured "$(jq -c '.claim = null' <<<"$captured")")" null

open='{"cutover":[],"holds":[],"claim":{"state":"ready","locator":{"kind":"tmux"}}}'
expect 'control-not-captured holds on the old store while the barrier holds' "$(judge_ow_control "$open")" true
expect 'control-not-captured fails on a capture committed past the open write' "$(judge_ow_control "$captured")" false
expect 'control-not-captured decides nothing when the store was unread' "$(judge_ow_control '{"cutover":null,"holds":[],"claim":null}')" null

fence='[{"pid":41,"xactStart":"t0"}]'
two='[{"pid":77,"xactStart":"t1","relation":"leader","mode":"AccessExclusiveLock"},{"pid":77,"xactStart":"t2","relation":"leader","mode":"AccessExclusiveLock"}]'
claims='[{"pid":78,"xactStart":"t1","relation":"claims","mode":"RowExclusiveLock"}]'
expect 'held-at-fence holds when the conversion waited on leader in two transactions and neither served nor exited' \
  "$(judge_ow_fence "$(jq -cn --argjson f "$fence" --argjson a "$two" '{writeAtFence: $f, attempts: $a, servedWhileHeld: false, exitedWhileHeld: false}')")" true
expect 'held-at-fence fails when the binary served while the old write was open' \
  "$(judge_ow_fence "$(jq -cn --argjson f "$fence" --argjson a '[]' '{writeAtFence: $f, attempts: $a, servedWhileHeld: true, exitedWhileHeld: false}')")" false
expect 'held-at-fence fails when the binary exited while the old write was open' \
  "$(judge_ow_fence "$(jq -cn --argjson f "$fence" --argjson a "$two" '{writeAtFence: $f, attempts: $a, servedWhileHeld: false, exitedWhileHeld: true}')")" false
expect 'held-at-fence decides nothing on one wait, which is not yet a retry' \
  "$(judge_ow_fence "$(jq -cn --argjson f "$fence" --argjson a "$two" '{writeAtFence: $f, attempts: $a[0:1], servedWhileHeld: false, exitedWhileHeld: false}')")" null
expect 'held-at-fence decides nothing on two waits on leader in a mode other than access exclusive' \
  "$(judge_ow_fence "$(jq -cn --argjson f "$fence" --argjson a "$two" '{writeAtFence: $f, attempts: ($a | map(.mode = "ExclusiveLock")), servedWhileHeld: false, exitedWhileHeld: false}')")" null
expect 'held-at-fence fails when the conversion waited on claims and never on leader, as a binary with no fence does' \
  "$(judge_ow_fence "$(jq -cn --argjson f "$fence" --argjson a "$claims" '{writeAtFence: $f, attempts: $a, servedWhileHeld: false, exitedWhileHeld: false}')")" false
expect 'held-at-fence decides nothing on a wait on claims beside one wait on leader' \
  "$(judge_ow_fence "$(jq -cn --argjson f "$fence" --argjson a "$two" --argjson c "$claims" '{writeAtFence: $f, attempts: ($a[0:1] + $c), servedWhileHeld: false, exitedWhileHeld: false}')")" null
expect 'held-at-fence decides nothing when the boot waited on nothing it can name' \
  "$(judge_ow_fence "$(jq -cn --argjson f "$fence" '{writeAtFence: $f, attempts: [], servedWhileHeld: false, exitedWhileHeld: false}')")" null
expect 'held-at-fence decides nothing when no old write reached the fence' \
  "$(judge_ow_fence "$(jq -cn --argjson a "$two" '{writeAtFence: [], attempts: $a, servedWhileHeld: true, exitedWhileHeld: false}')")" null

late='{"exit":0,"said":"legion-proof-proof-1-implementer suspended - 1 411"}'
expect 'the late write passes the capture verdict through when the old daemon answered suspended' "$(judge_ow_late_captured "$late" false)" false
expect 'the late write passes a held capture through' "$(judge_ow_late_captured "$late" true)" true
expect 'the capture decides nothing when the old daemon did not answer' \
  "$(judge_ow_late_captured '{"exit":1,"said":"connection refused"}' false)" null
expect 'the capture decides nothing when the old daemon answered something other than suspended' \
  "$(judge_ow_late_captured '{"exit":0,"said":"legion-proof-proof-1-implementer ready"}' false)" null

broken='{"exit":1,"said":"legion claims suspend: the daemon answered 500 Internal Server Error: suspend legion-proof-proof-1-implementer: put claim legion-proof-proof-1-implementer: ERROR: column \"stopped_at\" of relation \"claims\" does not exist (SQLSTATE 42703) "}'
expect 'write-not-broken fails when the old write ran on a dropped column (the bare candidate, r3-red)' "$(judge_ow_write_kept "$broken")" false
expect 'write-not-broken fails on a cut answer that still names the dropped column' \
  "$(judge_ow_write_kept '{"exit":1,"said":"put claim x: ERROR: column \"stopped_at\" of relation \"claims\" does not exist"}')" false
expect 'write-not-broken fails on a dropped relation' "$(judge_ow_write_kept '{"exit":1,"said":"ERROR: relation \"claim_steps\" does not exist (SQLSTATE 42P01)"}')" false
expect 'write-not-broken holds when the old write committed' "$(judge_ow_write_kept "$late")" true
expect 'write-not-broken decides nothing on a lost connection (EOF)' \
  "$(judge_ow_write_kept '{"exit":1,"said":"legion claims suspend: POST http://127.0.0.1:50475/legion/v1/operator/claims/x/suspend: EOF "}')" null
expect 'write-not-broken decides nothing on a claim that does not exist, which is no schema change' \
  "$(judge_ow_write_kept '{"exit":1,"said":"404: claim legion-proof-proof-1-x does not exist"}')" null
expect 'write-not-broken decides nothing when the write was not read' "$(judge_ow_write_kept null)" null

printf '%s wrong\n' "$wrong"
[ "$wrong" = 0 ]
