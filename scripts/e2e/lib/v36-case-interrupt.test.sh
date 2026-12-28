#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=../v36-forward-repair.sh
. "$lib/../v36-forward-repair.sh"
# shellcheck source-path=SCRIPTDIR source=v36-case-interrupt.sh
. "$lib/v36-case-interrupt.sh"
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

state='{"versions":[1,2,3],"fingerprint":"abc","claims":[{"token":"impl","state":"suspended","suspended_by":"operator","generation":1,"session":"s1","locator":false}],"leaders":[{"project":"PROOF","epoch":4}],"cutoverTable":false}'
arm=$(jq -cn --argjson s "$state" '{point: {kind: "locks", landed: true}, before: $s, after: $s, oldServed: true,
  oldWrite: {token: "arch", exit: 0, said: "arch suspended"},
  retry: {serving: true, capture: {cutover: ["converted"], holds: [{token: "arch", class: "operator"}, {token: "impl", class: "operator"}]}}}')
control=$(jq -c '.point = {kind: "none", landed: null}' <<<"$arm")

expect 'nothing-survives holds when versions, schema, claims and epochs read as before' "$(judge_in_nothing "$arm")" true
expect 'nothing-survives fails on a version row a migration committed before the kill' \
  "$(judge_in_nothing "$(jq -c '.after.versions += [4]' <<<"$arm")")" false
expect 'nothing-survives fails on a changed schema' "$(judge_in_nothing "$(jq -c '.after.fingerprint = "def"' <<<"$arm")")" false
expect 'nothing-survives fails on a claim the lossy migration rewrote' \
  "$(judge_in_nothing "$(jq -c '.after.claims[0].state = "queued" | .after.claims[0].suspended_by = null' <<<"$arm")")" false
expect 'nothing-survives fails on a moved epoch' "$(judge_in_nothing "$(jq -c '.after.leaders[0].epoch = 5' <<<"$arm")")" false
expect 'nothing-survives fails on a committed cutover table' "$(judge_in_nothing "$(jq -c '.after.cutoverTable = true' <<<"$arm")")" false
expect 'nothing-survives decides nothing when the kill did not land' \
  "$(judge_in_nothing "$(jq -c '.point.landed = false | .after.versions += [4]' <<<"$arm")")" null
expect 'nothing-survives decides nothing on an unread schema' "$(judge_in_nothing "$(jq -c '.after.fingerprint = null' <<<"$arm")")" null

expect 'old-serves holds when the old binary served' "$(judge_in_old_serves "$arm")" true
expect 'old-serves fails when the old binary did not serve' "$(judge_in_old_serves "$(jq -c '.oldServed = false' <<<"$arm")")" false
expect 'old-serves decides nothing when the kill did not land' "$(judge_in_old_serves "$(jq -c '.point.landed = false' <<<"$arm")")" null

expect 'control-converts holds on one converted row with the old write held' "$(judge_in_converts "$control")" true
expect 'control-converts fails on a store with no cutover' \
  "$(judge_in_converts "$(jq -c '.retry.capture = {cutover: [], holds: []}' <<<"$control")")" false
expect 'control-converts fails when the old write is not held' \
  "$(judge_in_converts "$(jq -c '.retry.capture.holds -= [{token: "arch", class: "operator"}]' <<<"$control")")" false
expect 'control-converts fails when the repair did not serve' "$(judge_in_converts "$(jq -c '.retry.serving = false' <<<"$control")")" false
expect 'control-converts decides nothing when the old write failed' \
  "$(judge_in_converts "$(jq -c '.oldWrite.exit = 1' <<<"$control")")" null

expect 'retry-converts holds when the retry holds what the uninterrupted conversion holds' "$(judge_in_retry "$arm" "$control")" true
expect 'retry-converts fails when the retry lost a hold the control keeps' \
  "$(judge_in_retry "$(jq -c '.retry.capture.holds -= [{token: "impl", class: "operator"}]' <<<"$arm")" "$control")" false
expect 'retry-converts fails when the retry kept no old write' \
  "$(judge_in_retry "$(jq -c '.retry.capture.holds = []' <<<"$arm")" "$control")" false
expect 'retry-converts fails when the retry did not convert' \
  "$(judge_in_retry "$(jq -c '.retry.capture.cutover = []' <<<"$arm")" "$control")" false
expect 'retry-converts decides nothing when the control did not convert' \
  "$(judge_in_retry "$arm" "$(jq -c '.retry.capture.cutover = []' <<<"$control")")" null
expect 'retry-converts decides nothing when the kill did not land' \
  "$(judge_in_retry "$(jq -c '.point.landed = false' <<<"$arm")" "$control")" null

printf '%s wrong\n' "$wrong"
[ "$wrong" = 0 ]
