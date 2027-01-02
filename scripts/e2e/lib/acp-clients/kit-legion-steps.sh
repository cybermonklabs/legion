# shellcheck shell=bash

definition_check() {
  local id
  id=$(session_id)
  [ -n "$id" ] || return 0
  legion_definition_state "$pair" "$id" ||
    echo "harness-acp-clients: $client-$agent: _dev.theorem.legion/state failed; see $pair/definition-state.stderr" >&2
}

legion_catalog() {
  [ -n "$sid" ] || { echo "harness-acp-clients: no session to list or reopen" >&2 && return 1; }
  case $client in
    nori | acp-tui)
      probe_id=$(legion_catalog_probe "$pair" "$work") ||
        { probe_id='' && echo "harness-acp-clients: $client-$agent: the catalog probe failed; see $pair/catalog-probe.stderr" >&2; } ;;
  esac
  legion_list "$pair" "$work" ||
    echo "harness-acp-clients: $client-$agent: session/list failed; see $pair/session-list.stderr" >&2
  [ "$agent" != legion-split ] || { legion_stop_parts "$pair" && legion_start_parts "$pair" "$work"; }
}

catalog_step() {
  local deadline
  [ -n "$probe_id" ] && has client_launch_catalog || return 0
  step_begin s6-catalog
  launch s6-catalog '' "$(client_launch_catalog "$agent_cmd" "$work")"
  deadline=$((SECONDS + 20))
  until records peek | jq -se --arg id "$probe_id" 'any(.[]; .dir == "a2c" and any(.frame.result.sessions[]?; .sessionId == $id))' >/dev/null; do
    { client_exited || [ "$SECONDS" -ge "$deadline" ]; } && break
    sleep 0.3
  done
  wait_pane 'Catalog-only terminal probe' 5 || true
  step_end
  tmx kill-session -t kit 2>/dev/null || true
}

s7_step() {
  local t0
  [ -n "${ACP_KIT_HISTORYFIXTURE:-}" ] || return 0
  [ -n "$(client_launch "$agent_cmd" "$work" "$sid")" ] || return 0
  "$ACP_KIT_HISTORYFIXTURE" --dsn-file "$pair/agent-home/dsn" --owner "$KIT_ACTOR" --agent "$KIT_DEFAULT_AGENT" \
    --executor-id kit --dir "$work" --mib 200 >"$pair/history-session-id" 2>"$pair/historyfixture.log" ||
    { cat "$pair/historyfixture.log" >&2 && return 1; }
  history_session=$(head -n 1 "$pair/history-session-id")
  [ -n "$history_session" ] || { echo "harness-acp-clients: historyfixture printed no session id" >&2 && return 1; }
  step_begin s7
  t0=$EPOCHREALTIME
  if reopen_saved s7 "$history_session"; then
    note elapsed_s "$(awk -v a="$t0" -v b="$EPOCHREALTIME" 'BEGIN { printf "%.3f", b - a }')"
    step_end
    quit_step s7-end
  else
    step_end
  fi
}
