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
  if [ "$agent" = legion-split ]; then
    legion_restart_parts "$pair" "$work" ||
      { echo "harness-acp-clients: $client-$agent: the restart of the driver and the executor failed" >&2 && return 1; }
  fi
}

agent_pids() {
  local name
  for name in $(run_names "$1"); do cut -d' ' -f1 "$pair/pids/$name.agent"; done | jq -sc .
}

agent_restart_json() {
  local name gone=true old new
  for name in $(run_names run1); do ! alive "$pair/pids/$name.agent" || gone=false; done
  old=$(agent_pids run1) && new=$(agent_pids s6) || return 1
  jq -nc --argjson o "$old" --argjson n "$new" --argjson g "$gone" '{layout: "direct-process", old: $o, old_exited: $g, new: $n,
    restarted: ($g and ($o | length) > 0 and ($n | length) > 0 and (($n - $o) | length) == ($n | length))}'
}

s9_steps() {
  step_begin s9
  launch_ready s9 '' "$(client_launch "$agent_cmd" "$work")"
  wait_session 120 || true
  submit "Write the kit draft file with your shell tool."
  turn "$turn_timeout"
  submit "Start a kit draft that breaks off."
  turn 120
  step_end
  quit_step s9-quit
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
