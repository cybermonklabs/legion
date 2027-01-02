# shellcheck shell=bash

legion_request() {
  local pair=$1 command
  shift
  command=$(printf '%q ' "$ACP_KIT_HARNESS_LEGION" gateway --stdio --stdio-actor "$KIT_ACTOR" \
    --postgres-dsn-file "$pair/agent-home/dsn" --agent "$KIT_DEFAULT_AGENT" --executor-id kit \
    --models-file "$LEGION_KIT_DIR/models.yaml" --agents-dir "$KIT_DEFINITIONS")
  if [ -n "${LEGION_KIT_REQUEST_SECONDS:-}" ]; then
    timeout -k 1s "$LEGION_KIT_REQUEST_SECONDS" "$ACP_KIT_HARNESS_LEGION" client --agent "$command" "$@"
    return $?
  fi
  "$ACP_KIT_HARNESS_LEGION" client --agent "$command" "$@"
}

legion_catalog_probe() {
  local pair=$1 work=$2 request
  request=$(jq -nc --arg cwd "$work" '{cwd: $cwd, mcpServers: []}') || return 1
  LEGION_KIT_REQUEST_SECONDS=60 legion_request "$pair" "session/new $request" \
    '_dev.theorem.legion/submit {"sessionId":"$1.sessionId","prompt":[{"type":"text","text":"Catalog-only terminal probe"}],"wake":false}' \
    >"$pair/catalog-probe.jsonl" 2>"$pair/catalog-probe.stderr" || return 1
  jq -ser 'first(.[] | .result.sessionId // empty)' "$pair/catalog-probe.jsonl"
}

legion_list() {
  local pair=$1 work=$2 request
  request=$(jq -nc --arg cwd "$work" '{cwd: $cwd}') || return 1
  LEGION_KIT_REQUEST_SECONDS=60 legion_request "$pair" "session/list $request" \
    >"$pair/session-list.jsonl" 2>"$pair/session-list.stderr"
}

legion_definition_state() {
  local pair=$1 sid=$2 request
  request=$(jq -nc --arg id "$sid" '{sessionId: $id}') || return 1
  LEGION_KIT_REQUEST_SECONDS=60 legion_request "$pair" "_dev.theorem.legion/state $request" \
    >"$pair/definition-state.jsonl" 2>"$pair/definition-state.stderr"
}

legion_wait_recovered() {
  local pair=$1 sid=$2 call=$3 planned=$4 result=$5 state head remaining request
  local deadline=$((SECONDS + 30))
  request=$(jq -nc --arg id "$sid" '{sessionId: $id}') || return 1
  while [ "$SECONDS" -lt "$deadline" ]; do
    remaining=$((deadline - SECONDS))
    [ "$remaining" -gt 0 ] || return 1
    LEGION_KIT_REQUEST_SECONDS=$remaining legion_request "$pair" "_dev.theorem.legion/state $request" \
      >"$pair/recovered-state-probe.jsonl" 2>"$pair/recovered-state.stderr" || return 1
    state=$(jq -sce --arg id "$sid" '[.[] | .result | select(.sessionId == $id and
        (.openTurn | type) == "number" and (.openCalls | type) == "array" and (.headSeq | type) == "number")]
      | if length == 1 then .[0] else error("missing or ambiguous recovered session state") end' \
      "$pair/recovered-state-probe.jsonl") || return 1
    cp -- "$pair/recovered-state-probe.jsonl" "$pair/recovered-state.jsonl" || return 1
    printf '%s\n' "$state" >>"$pair/recovery-states.jsonl" || return 1
    if jq -e --argjson result "$result" '.headSeq >= $result and .openTurn == 0 and .openCalls == []' <<<"$state" >/dev/null; then
      head=$(jq -er .headSeq <<<"$state") || return 1
      remaining=$((deadline - SECONDS))
      [ "$remaining" -gt 0 ] || return 1
      request=$(jq -nc --arg id "$sid" --argjson from "$planned" --argjson to "$head" '{sessionId:$id, from:$from, to:$to}') || return 1
      LEGION_KIT_REQUEST_SECONDS=$remaining legion_request "$pair" "_dev.theorem.legion/history $request" \
        >"$pair/recovered-history.jsonl" 2>"$pair/recovered-history.stderr" || return 1
      legion_recovered_outcome "$call" "$planned" "$result" "$pair/recovered-history.jsonl"
      return $?
    fi
    sleep 0.5
  done
  return 1
}

legion_recovered_outcome() {
  jq -sce --arg call "$1" --argjson planned "$2" --argjson result "$3" '
    [.[] | .result.events[]?] as $events
    | [$events[] | select(.kind == "tool_planned" and .seq == $planned and .body.call_id == $call and .body.turn > 0)] as $plans
    | [$events[] | select(.kind == "tool_result" and .seq == $result and .body.call_id == $call)] as $results
    | [$events[] | select(.kind == "turn_ended" and .seq > $result and .body.turn == $plans[0].body.turn)] as $ends
    | if ($plans|length) == 1 and ($results|length) == 1 and ($ends|length) == 1
      then {turn:$plans[0].body.turn, tool_result_seq:$result, turn_end_seq:$ends[0].seq}
      else error("no correlated terminal outcome for the interrupted turn") end' "$4"
}
