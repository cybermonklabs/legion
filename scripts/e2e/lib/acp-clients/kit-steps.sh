# shellcheck shell=bash

run1_steps() {
  step_begin s1
  launch_ready run1 '' "$(client_launch "$agent_cmd" "$work")"
  wait_session 120 || true
  step_end
  step_begin s2
  submit "$p2"
  turn "$turn_timeout"
  step_end
  [ "$holds_turn" = true ] || return 0
  turn_tool_steps
}

turn_tool_steps() {
  local busy_keys=$submit_keys
  step_begin s3
  submit "$p3"
  if wait_tool 45; then note tool true; else note tool false && timed_out "the shell tool did not run within 45 s"; fi
  if [ -z "${ACP_KIT_SUBMIT_KEY:-}" ] && has client_keys_submit_busy; then busy_keys=$(client_keys_submit_busy); fi
  note first_answered "$(first_answered)"
  submit "$p3b" "$busy_keys"
  after_key_pane
  turn "$turn_timeout"
  step_end
  step_begin s4
  submit "$p3"
  if wait_tool 45; then note tool true; else note tool false && timed_out "the shell tool did not run within 45 s"; fi
  note first_answered "$(first_answered)"
  send_keys "$(client_keys_cancel)"
  after_key_pane
  turn "$turn_timeout"
  step_end
}

s6_steps() {
  local reopened=false
  step_begin s6
  if [ -n "$sid" ] && reopen_saved s6; then reopened=true; fi
  if [ "$harness" = true ]; then note agent_restart "$(agent_restart_json)"; fi
  step_end
  [ "$reopened" = true ] || return 0
  if [ "$harness" = true ]; then
    step_begin s6-continue
    submit "$p6"
    turn "$turn_timeout"
    step_end
  fi
  quit_step s6-end
}

s5_steps() {
  step_begin s5a
  launch_ready s5a "$KIT_LIB/inject/legion-ext.jsonl" "$(client_launch "$agent_cmd" "$work")"
  wait_session 120 || true
  submit "Reply with the word ok-$n2."
  turn "$turn_timeout"
  sleep 3
  step_end
  step_begin s5a-next
  submit "Reply with the word again-$n2."
  turn "$turn_timeout"
  step_end
  quit_step s5a-quit
  step_begin s5b
  launch_ready s5b "$KIT_LIB/inject/acp-new.jsonl" "$(client_launch "$agent_cmd" "$work")"
  wait_session 120 || true
  submit "Reply with the word ok-$n3."
  turn "$turn_timeout"
  sleep 3
  step_end
  quit_step s5b-quit
}
