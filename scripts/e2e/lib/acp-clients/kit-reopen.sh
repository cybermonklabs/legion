# shellcheck shell=bash

reopen_picker() {
  local stage=$1 picker=$2 cmd ready
  note path '"picker"'
  cmd=$(client_launch "$agent_cmd" "$work")
  has client_launch_picker && cmd=$(client_launch_picker "$agent_cmd" "$work")
  ready=$(client_ready_pattern)
  has client_picker_ready_pattern && ready=$(client_picker_ready_pattern)
  launch "$stage" '' "$cmd"
  wait_pane "$ready" 120 || timed_out "picker ready pattern not seen within 120 s"
  pane >"$pair/panes/$stage-picker.txt"
  if [ -n "$probe_id" ]; then
    if grep -Eq 'Conversation[[:space:]]+Updated[[:space:]]+Branch' "$pair/panes/$stage-picker.txt" &&
      ! grep -Eq -- "$probe_id|Catalog-only terminal probe" "$pair/panes/$stage-picker.txt"; then
      note local_picker_excludes_catalog_probe true
    else
      note local_picker_excludes_catalog_probe false
    fi
  fi
  note catalog_before_selection "$(records peek | jq -rs '[.[] | select(.dir == "c2a" and .frame.method == "session/list")] | length')"
  send_keys "$picker"
  if wait_pane "$(client_ready_pattern)" 120; then note ready true; else note ready false && timed_out "ready pattern not seen after the picker"; fi
}

reopen_saved() {
  local stage=$1 session=${2:-$sid} attach picker
  attach=$(client_launch "$agent_cmd" "$work" "$session") || return 1
  picker=$(client_keys_resume_picker)
  if [ -n "$attach" ]; then
    note path '"flag"'
    [ "$(client_kind)" = headless ] && note path '"store"'
    launch_ready "$stage" '' "$attach"
  elif [ -n "$picker" ] && [ "$session" = "$sid" ]; then
    reopen_picker "$stage" "$picker"
  else
    note path '"none"'
    return 1
  fi
  [ "$(client_kind)" = headless ] || wait_session 90 || true
  wait_idle 20 || true
  return 0
}
