# shellcheck shell=bash

kit_score() {
  jq -f <(cat "$KIT_LIB/score-defs.jq" "$KIT_LIB/score-legion.jq" "$KIT_LIB/score.jq") "$1"
}

definition_json() {
  [ "$harness" = true ] || { echo null && return 0; }
  local path=$KIT_DEFINITIONS/$KIT_DEFAULT_AGENT.md digest
  digest=$(sha256sum "$path" | cut -d' ' -f1)
  jq -nc --arg dir "$KIT_DEFINITIONS" --arg agent "$KIT_DEFAULT_AGENT" --arg path "$path" --arg digest "sha256:$digest" \
    '{dir: $dir, agent: $agent, path: $path, digest: $digest}'
}

write_evidence() {
  local steps=() s
  while read -r s; do steps+=("$pair/steps/$s.json"); done <"$pair/steps/order"
  touch "$pair/agent.stderr" "$pair/session-list.jsonl" "$pair/definition-state.jsonl"
  jq -n --arg client "$client" --arg version "$(client_version)" --arg kind "$(client_kind)" --arg agent "$agent" \
    --argjson holds "$holds_turn" --arg work "$work" --arg n1 "$n1" --arg n2 "$n2" --arg n3 "$n3" \
    --arg p2 "$p2" --arg p6 "$p6" --arg again "again-$KIT_NONCE" --argjson restart "$(restart_json)" --arg probe "$probe_id" --arg history "$history_session" --argjson definition "$(definition_json)" \
    --rawfile stderr "$pair/agent.stderr" --slurpfile catalog "$pair/session-list.jsonl" \
    --slurpfile definition_state "$pair/definition-state.jsonl" --slurpfile steps <(cat "${steps[@]}") \
    '{client: $client, client_version: $version, client_kind: $kind, agent: $agent, holds_turn: $holds,
      workdir: $work, nonces: {run1: $n1, s5a: $n2, s5b: $n3}, prompts: {s2: $p2, s6_continue: $p6}, tokens: {again: $again},
      restart: $restart, catalog: $catalog, catalog_probe: $probe,
      history_session: $history, definition: $definition, definition_state: $definition_state,
      agent_stderr: ($stderr | .[-8192:]), steps: ($steps | map({(.step): .}) | add)}' >"$pair/evidence.json"
}

definition_gate() {
  [ "$harness" = true ] || return 0
  jq -e 'all(.[]; .item != "C18" or .result == "PASS")' "$pair/rows.json" >/dev/null && return 0
  echo "harness-acp-clients: $client-$agent: the client's session does not run $KIT_DEFINITIONS/$KIT_DEFAULT_AGENT.md (C18): $(jq -c '.[] | select(.item == "C18") | .observed' "$pair/rows.json")" >&2
  return 1
}

restart_json() {
  if [ -s "$pair/restart.json" ]; then cat "$pair/restart.json"; else echo null; fi
}

report_live_input() {
  jq -r '.[] | select(.item == "C19" and .result == "FAIL")
    | "harness-acp-clients: \(.client) \(.client_version) with \(.agent): C19 FAIL: it showed \(.observed.shown | tojson); the updates per call were \(.observed.calls | tojson)"' "$1" >&2
}
