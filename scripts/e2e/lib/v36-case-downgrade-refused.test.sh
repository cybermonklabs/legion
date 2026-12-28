#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=../v36-forward-repair.sh
. "$lib/../v36-forward-repair.sh"
# shellcheck source-path=SCRIPTDIR source=v36-case-downgrade-refused.sh
. "$lib/v36-case-downgrade-refused.sh"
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

read_open='{"dumpSha":"aa","versions":[{"version":1}],"epochs":[{"project":"PROOF","epoch":3}],"pauses":[{"by":"operator","holdsController":true,"ended":false}]}'
refused='{"listed":"listed","exit":2,"report":{"status":"refused","findings":[{"migration":20261225235302,"condition":"an open pause holds the controller, which 6ca8f1c4 runs under every pause","rows":1}]}}'
done_='{"listed":"listed","exit":0,"report":{"status":"downgraded","findings":[]}}'
paused=$(jq -cn --argjson b "$read_open" --argjson r "$refused" '{before: $b, result: $r, after: $b}')
control=$(jq -cn --argjson b "$read_open" --argjson r "$done_" '{before: ($b | .pauses = []), result: $r, after: $b}')

expect 'control-downgrades holds when the store with no pause reads downgraded' "$(judge_dg_control "$control")" true
expect 'control-downgrades fails when the store with no pause is refused' \
  "$(judge_dg_control "$(jq -c --argjson r "$refused" '.result = $r' <<<"$control")")" false
expect 'control-downgrades fails on a binary with no downgrade' "$(judge_dg_control '{"result":{"listed":"absent"}}')" false
expect 'control-downgrades decides nothing on an unread answer' \
  "$(judge_dg_control '{"result":{"listed":"listed","exit":3,"report":null}}')" null

expect 'downgrade-refuses holds on exit 2 naming the open pause, with the control downgraded' "$(judge_dg_refuses "$paused" "$control")" true
expect 'downgrade-refuses fails when the downgrade ran over the open pause' \
  "$(judge_dg_refuses "$(jq -c --argjson r "$done_" '.result = $r' <<<"$paused")" "$control")" false
expect 'downgrade-refuses fails on a refusal that does not name the pause' \
  "$(judge_dg_refuses "$(jq -c '.result.report.findings[0].condition = "a fenced start is still owed"' <<<"$paused")" "$control")" false
expect 'downgrade-refuses fails on a binary with no downgrade' \
  "$(judge_dg_refuses "$(jq -c '.result = {listed: "absent"}' <<<"$paused")" "$control")" false
expect 'downgrade-refuses decides nothing when no open pause holds the controller' \
  "$(judge_dg_refuses "$(jq -c '.before.pauses[0].holdsController = false' <<<"$paused")" "$control")" null
expect 'downgrade-refuses decides nothing when the control was refused too' \
  "$(judge_dg_refuses "$paused" "$(jq -c --argjson r "$refused" '.result = $r' <<<"$control")")" null

expect 'downgrade-writes-nothing holds when dump, version rows and epochs read as before' "$(judge_dg_unchanged "$paused")" true
expect 'downgrade-writes-nothing fails on a changed dump' "$(judge_dg_unchanged "$(jq -c '.after.dumpSha = "bb"' <<<"$paused")")" false
expect 'downgrade-writes-nothing fails on a moved epoch' "$(judge_dg_unchanged "$(jq -c '.after.epochs[0].epoch = 4' <<<"$paused")")" false
expect 'downgrade-writes-nothing fails on a removed version row' "$(judge_dg_unchanged "$(jq -c '.after.versions = []' <<<"$paused")")" false
expect 'downgrade-writes-nothing decides nothing when a dump failed' "$(judge_dg_unchanged "$(jq -c '.after.dumpSha = null' <<<"$paused")")" null

printf '%s wrong\n' "$wrong"
[ "$wrong" = 0 ]
