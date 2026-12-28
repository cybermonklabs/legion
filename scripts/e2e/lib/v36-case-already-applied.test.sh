#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=../v36-forward-repair.sh
. "$lib/../v36-forward-repair.sh"
# shellcheck source-path=SCRIPTDIR source=v36-case-already-applied.sh
. "$lib/v36-case-already-applied.sh"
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

versions='[1,20261225235258,20261225235259,20261225235300,20261225235301,20261226063429]'
applied=$(jq -cn --argjson v "$versions" '{schema_version: {versions: $v}, claims_suspended_by_column: false,
  claims: [{token: "impl", state: "queued", locator: null}, {token: "tester", state: "queued", locator: null}, {token: "arch", state: "ready", locator: {}}]}')
stopped='["impl","tester"]'
expect 'applied-by-candidate holds when each stopped claim reads queued with no locator and the four versions are recorded' \
  "$(judge_aa_applied "$applied" "$stopped")" true
expect 'applied-by-candidate decides nothing on a copy that still records claims.suspended_by' \
  "$(judge_aa_applied "$(jq -c '.claims_suspended_by_column = true' <<<"$applied")" "$stopped")" null
expect 'applied-by-candidate decides nothing when a suspension version is missing' \
  "$(judge_aa_applied "$(jq -c '.schema_version.versions -= [20261225235301]' <<<"$applied")" "$stopped")" null
expect 'applied-by-candidate decides nothing when a stopped claim was started' \
  "$(judge_aa_applied "$(jq -c '.claims[0].state = "ready"' <<<"$applied")" "$stopped")" null
expect 'applied-by-candidate decides nothing when proof-1 stopped no claim' "$(judge_aa_applied "$applied" '[]')" null

entries() { jq -cn --arg h "$1" --argjson a "${2:-true}" '[20261225235258,20261225235259,20261225235300,20261225235301] | map({migration: ., applied: $a, history: $h})'; }
report() { jq -cn --argjson e "$1" --arg s "${2:-clean}" --argjson x "${3:-0}" '{listed: "listed", exit: $x, report: {status: $s, findings: [], suspension_versions: $e}}'; }
good=$(report "$(entries unavailable_history)")
expect 'history-precheck holds when the four versions read applied with unavailable_history' "$(judge_aa_precheck "$good")" true
expect 'history-precheck fails on a captured history the copy never had' "$(judge_aa_precheck "$(report "$(entries captured)")")" false
expect 'history-precheck fails when a version reads not applied' "$(judge_aa_precheck "$(report "$(entries not_applied false)")")" false
expect 'history-precheck fails when one suspension version is missing' \
  "$(judge_aa_precheck "$(report "$(entries unavailable_history | jq -c '.[1:]')")")" false
expect 'history-precheck fails on a binary with no precheck' "$(judge_aa_precheck '{"listed":"absent"}')" false
expect 'history-precheck decides nothing on an unknown precheck with no version set' \
  "$(judge_aa_precheck "$(report '[]' unknown 3)")" null
expect 'history-precheck decides nothing when the output is no report' "$(judge_aa_precheck '{"listed":"listed","exit":1,"report":null}')" null
expect 'precheck-clean holds on exit 0 and clean' "$(judge_aa_precheck_clean "$good")" true
expect 'precheck-clean fails on a refusal' "$(judge_aa_precheck_clean "$(report "$(entries unavailable_history)" refused 2)")" false
expect 'precheck-clean decides nothing on a binary with no precheck' "$(judge_aa_precheck_clean '{"listed":"absent"}')" null

native='[{"state":"native","capture":{"20261225235258":"unavailable_history","20261225235259":"unavailable_history","20261225235300":"unavailable_history","20261225235301":"unavailable_history"}}]'
expect 'history-cutover holds on one native row naming each version unavailable_history' "$(judge_aa_cutover "$native")" true
expect 'history-cutover fails on a conversion over erased history' "$(judge_aa_cutover "$(jq -c '.[0].state = "converted"' <<<"$native")")" false
expect 'history-cutover fails on a captured version' "$(judge_aa_cutover "$(jq -c '.[0].capture["20261225235259"] = "captured"' <<<"$native")")" false
expect 'history-cutover fails on a store with no cutover row' "$(judge_aa_cutover '[]')" false
expect 'history-cutover fails on two standing rows' "$(judge_aa_cutover "$(jq -c '. + .' <<<"$native")")" false
expect 'history-cutover decides nothing when unread' "$(judge_aa_cutover null)" null

ambiguous='[{"token":"impl","state":"queued","generation":1,"session":"s1","locator":null}]'
arm() { jq -cn --arg st "$1" --argjson g "$2" --argjson w "$3" --argjson h "$4" --argjson up "${5:-true}" '{serving: $up,
  after: {claims: [{token: "impl", state: $st, generation: $g, session: "s1", locator: null}]},
  standins: [range($w) | {claimToken: "impl", sessionId: "s1"}], holds: [range($h) | {token: "impl", class: "operator"}]}'; }
same=$(arm queued 1 0 0)
expect 'queued-unchanged holds when the repair keeps the claim as the second candidate boot does' "$(judge_aa_queued "$ambiguous" "$same" "$same")" true
expect 'queued-unchanged fails on a hold the repair made from erased state' "$(judge_aa_queued "$ambiguous" "$same" "$(arm queued 1 0 1)")" false
expect 'queued-unchanged fails when the repair suspends the claim' "$(judge_aa_queued "$ambiguous" "$same" "$(arm suspended 1 0 0)")" false
expect 'queued-unchanged fails when the repair starts a claim the candidate leaves queued' "$(judge_aa_queued "$ambiguous" "$same" "$(arm ready 2 1 0)")" false
expect 'queued-unchanged holds when both start the claim alike' "$(judge_aa_queued "$ambiguous" "$(arm ready 2 1 0)" "$(arm ready 2 1 0)")" true
expect 'queued-unchanged fails when the claim is gone' "$(judge_aa_queued "$ambiguous" "$same" '{"serving":true,"after":{"claims":[]},"standins":[],"holds":[]}')" false
expect 'queued-unchanged decides nothing when the control did not serve' "$(judge_aa_queued "$ambiguous" '{"serving":false}' "$same")" null
expect 'queued-unchanged decides nothing when the repair did not serve' "$(judge_aa_queued "$ambiguous" "$same" '{"serving":false}')" null
expect 'queued-unchanged decides nothing with no ambiguous claim' "$(judge_aa_queued '[]' "$same" "$same")" null

printf '%s wrong\n' "$wrong"
[ "$wrong" = 0 ]
