# shellcheck shell=bash

s8_steps() {
  step_begin s8-start
  if ! reopen_saved s8-start; then
    step_end
    return 0
  fi
  step_end
  s8_crash
  step_begin s8
  if ! reopen_saved s8; then
    step_end
    return 0
  fi
  s8_result
  wait_idle 8 || true
  step_end
  s8_continue
  quit_step s8-end
}

s8_crash() {
  local pane_pid group
  step_begin s8-crash
  submit "$p3 Recovery check."
  if wait_tool 45 running; then note tool true; else note tool false && timed_out "the recovery tool did not start within 45 s"; fi
  call=$(records peek | jq -rs 'first(.[] | select(.dir == "a2c" and .frame.params.update.status == "in_progress") | .frame.params.update.toolCallId) // empty')
  planned=$(records peek | jq -rs --arg id "$call" 'first(.[] | select(.dir == "a2c"
    and .frame.params.update.sessionUpdate == "tool_call" and .frame.params.update.toolCallId == $id)
    | .frame.params._meta["dev.theorem.legion/seq"]) // empty')
  pane_pid=$(tmx display-message -p -t kit '#{pane_pid}') || return 1
  group=$(ps -o pgid= -p "$pane_pid" | tr -d ' ') || return 1
  if [ -n "$call" ] && [ -n "$planned" ] && [ "$group" = "$pane_pid" ] && kill -KILL -- "-$group"; then
    note killed true
    note call "$(jq -nc --arg id "$call" '$id')"
  fi
  step_end
}

s8_result() {
  local deadline=$((SECONDS + 75))
  result_seq=''
  while [ "$SECONDS" -lt "$deadline" ]; do
    result_seq=$(records peek | jq -rs --arg call "$call" --arg sid "$sid" 'first(.[] | select(.dir == "a2c"
       and .frame.params.sessionId == $sid and .frame.params.update.toolCallId == $call
       and (.frame.params.update.status | IN("completed", "failed")))
       | .frame.params._meta["dev.theorem.legion/seq"]) // empty')
    [ -z "$result_seq" ] || break
    client_exited && break
    sleep 0.5
  done
}

s8_continue() {
  local terminal
  step_begin s8-continue
  if [ -n "$planned" ] && [ -n "$result_seq" ] &&
    terminal=$(legion_wait_recovered "$pair" "$sid" "$call" "$planned" "$result_seq"); then
    note prior_turn_settled true
    note terminal_outcome "$terminal"
    submit "Continue this session and reply."
    turn 20
  else
    note prior_turn_settled false
    timed_out "no readable and settled interrupted turn with a correlated outcome"
  fi
  step_end
}
