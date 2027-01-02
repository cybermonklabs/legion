# shellcheck shell=bash
# shellcheck disable=SC2154
judge_idle() {
  local file files=()
  for file in last work published starts looked; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn --argjson want "$2" "${files[@]}" "$acts"'
    $last[0] as $said | $starts[0] as $starts |
    ["first", "second"][$want] as $which |
    [$work[0].attempts[] | select(.definition.agent == "one") | .id] as $mine |
    [$published[0][] | select(.payload.kind? == "task-waiting" and (.payload.attempt | IN($mine[])))] as $notices |
    (reduce $notices[] as $notice ([]; if IN(.[]; $notice.payload.attempt) then . else . + [$notice.payload.attempt] end)) as $order |
    (first($work[0].attempts[] | select(.id == $order[$want])) // null) as $attempt |
    (first($work[0].attempts[] | select(.id == $order[0]) | .task_key) // null) as $first |
    ([$notices[] | select(.payload.attempt == $order[$want] and (.status == null or .status < 300))] | first(.[] | select(.status != null)) // first) as $sent |
    def heard($id): first(range($said | length) as $at | select($said[$at] | .kind == "message" and (.text | contains("attempt \($id), launch "))) | $at) // null;
    heard($attempt.id) as $at |
    (if $at == null then null else first(range($at; $said | length) as $end | select($said[$end].kind == "answer" and ($said[$end].ends or ($said[$end + 1].kind // "message") == "message")) | $said[$end].at) // null end) as $end |
    [$starts[] | select($at != null and .asked >= $said[$at].at and .asked <= ($end // .asked))] as $asked |
    (first($asked[] | select(.task != null or .refused != null)) // $asked[0]) as $start |
    if $sent == null then "UNKNOWN nobody saw the message about the \($which) task"
    elif $want == 1 and heard($order[0]) == null and (any($starts[]; .task == $first) | not) then "UNKNOWN the agent has neither the message about its first task nor that task"
    elif $at == null and any($said[]; acts and .at > $sent.at) then "UNKNOWN the agent had another turn, and the message about its \($which) task is not in its conversation"
    elif $at == null and $attempt.report != null then "UNKNOWN the \($which) task has a report, and the message about it is not in the conversation"
    elif $at == null and $looked[0] - $sent.at < 60 then "UNKNOWN the agent had only \($looked[0] - $sent.at | floor) seconds for a turn about its \($which) task"
    elif $at == null then "the agent stays idle: the message about its \($which) task is not in its conversation"
    elif $want == 0 and any($said[:$at][]; acts) then "UNKNOWN the agent had a turn before the message about its first task"
    elif $want == 1 and ($said[$at - 1].kind != "answer" or $sent.at - $said[$at - 1].at < 30) then "UNKNOWN the agent was not idle for 30 seconds before the message about its second task"
    elif $said[$at].at - $sent.at > 60 then "the message about the \($which) task started a turn only after \($said[$at].at - $sent.at | floor) seconds"
    elif $start.task == null and $start.refused == null and ($start != null or $attempt.report != null) then "UNKNOWN nobody saw how the agent got its \($which) task"
    elif $start == null then "the agent did not ask for its \($which) task in the turn that its message started"
    elif $start.refused != null then "after the message about the \($which) task, the start said: \($start.refused)"
    elif $start.task != $attempt.task_key then "after the message about the \($which) task, the start gave the task \($start.task)"
    elif ($attempt.launches | length) > 1 then "the \($which) task was launched \($attempt.launches | length) times"
    elif $attempt.report == null then "the \($which) task has no report"
    else "" end'
}

judged_dropped() {
  local said
  for said in "$1" "$2"; do
    case $said in
      'the agent stays idle: '*) ;;
      UNKNOWN*) printf '%s' "$said" && return ;;
      *) printf 'UNKNOWN a message about a task was dropped, and the judge did not say that the agent stays idle: %s' "${said:-it found nothing wrong}" && return ;;
    esac
  done
}

judged_idle() {
  if [[ -z $1 || $1 = UNKNOWN* && -n $2 && $2 != UNKNOWN* ]]; then printf '%s' "$2"; else printf '%s' "$1"; fi
}

judged_start() {
  case $1 in
    '' | *' did not ask for its first task '* | *' has no report') printf 'UNKNOWN the implementer did not get its first task in 15 minutes' ;;
    *) printf '%s' "$1" ;;
  esac
}

sent_to_two() {
  jq -e --slurpfile work "$1/work.json" '[$work[0].attempts[] | select(.definition.agent == "two") | .id] as $two
    | any(.[]; .payload.kind? == "task-waiting" and .status != null and .status < 300 and (.payload.attempt | IN($two[])))' "$1/published.json" >/dev/null
}

test_idle() {
  local first second half late told
  of() { task "$1" "$2" "${4:-1}" | jq -c --arg agent "$3" '.definition.agent = $agent'; }
  first=$(line_at 10 message 'The role of this agent') first+=",$(waits_for 11 a),$(call_at 12 'dispatch task start'),$(call_at 20 'dispatch report'),$(line_at 30 answer 'It is done.')"
  second="$(waits_for 201 b),$(call_at 202 'dispatch task start'),$(line_at 220 answer 'It is done too.')"
  one=idle
  files last "[$first,$second]" published "[$(sent_at 10 a),$(sent_at 90 m),$(sent_at 200 b),$(sent_at 201 b)]" starts "[$(start 12 13 $'do first\n'),$(start 202 203 $'do second\n')]" \
    work "$(work_with "$(of b r2 one)" "$(of m r3 two)" "$(of a r1 one)")" looked 400
  expect idle-first ""
  expect idle-second ""
  in_omp idle-first
  in_omp idle-second
  expect idle-second "" published "[$(sent_at 10 a),$(sent_at 11 a),$(sent_at 90 m),$(sent_at 200 b)]"
  expect idle-first "UNKNOWN nobody saw the message about the first task" published '[]'
  expect idle-second "UNKNOWN nobody saw the message about the second task" published "[$(sent_at 10 a),$(sent_at 90 m)]"
  expect idle-first "the agent stays idle: the message about its first task is not in its conversation" last '[]' work "$(work_with "$(of a '' one)")"
  expect idle-first "the agent stays idle: the message about its first task is not in its conversation" last "[$(line_at 10 message 'The role of this agent')]" work "$(work_with "$(of a '' one)")"
  expect idle-first "the agent stays idle: the message about its first task is not in its conversation" last '[]' work "$(work_with "$(of a '' one)")" looked 70
  expect idle-first "UNKNOWN the agent had only 59 seconds for a turn about its first task" last '[]' work "$(work_with "$(of a '' one)")" looked 69
  expect idle-first "UNKNOWN the first task has a report, and the message about it is not in the conversation" last '[]'
  expect idle-second "the agent stays idle: the message about its second task is not in its conversation" last "[$first]" work "$(work_with "$(of b '' one)" "$(of a r1 one)")"
  expect idle-second "UNKNOWN the second task has a report, and the message about it is not in the conversation" last "[$first]"
  expect idle-second "UNKNOWN the agent had another turn, and the message about its second task is not in its conversation" last "[$first,$(line_at 210 answer 'Hello.')]"
  expect idle-first "UNKNOWN the agent had a turn before the message about its first task" last "[$(line_at 9 answer 'Hello.'),$first,$second]"
  expect idle-second "UNKNOWN the agent was not idle for 30 seconds before the message about its second task" published "[$(sent_at 10 a),$(sent_at 59 b)]"
  expect idle-second "UNKNOWN the agent was not idle for 30 seconds before the message about its second task" last "[$first,$(call_at 31 'sleep 100'),$second]"
  for half in first second; do
    late=$(line_at 300 message "A task waits: attempt $([ "$half" = first ] && echo a || echo b), launch 1.")
    expect "idle-$half" "the message about the $half task started a turn only after $([ "$half" = first ] && echo 290 || echo 100) seconds" last "[$([ "$half" = first ] || echo "$first,")$late]"
  done
  expect idle-second "UNKNOWN the agent has neither the message about its first task nor that task" last "[$second]" starts "[$(start 202 203 'do second')]"
  told="$(line_at 10 message 'Run the command dispatch task start now.'),$(call_at 12 'dispatch task start'),$(call_at 20 'dispatch report'),$(line_at 30 answer 'It is done.')"
  expect idle-second "the agent stays idle: the message about its second task is not in its conversation" last "[$told]" starts "[$(start 12 13 'do first')]" work "$(work_with "$(of b '' one)" "$(of a r1 one)")"
  expect idle-first "UNKNOWN nobody saw how the agent got its first task" starts '[]'
  expect idle-first "UNKNOWN nobody saw how the agent got its first task" starts "[$(start 12 13 $'\n')]"
  expect idle-first "UNKNOWN nobody saw how the agent got its first task" starts "[$(start 12 null '' | jq -c '.text = null')]" work "$(work_with "$(of a '' one)")"
  expect idle-first "" starts "[$(start 12 null '' | jq -c '.text = null'),$(start 12.5 13 'do first')]"
  expect idle-first "UNKNOWN nobody saw how the agent got its first task" starts "[$(start 12 13 '')]" work "$(work_with "$(of a '' one)")"
  expect idle-first "the agent did not ask for its first task in the turn that its message started" starts '[]' work "$(work_with "$(of a '' one)")"
  expect idle-second "the agent did not ask for its second task in the turn that its message started" starts "[$(start 12 13 'do first')]" work "$(work_with "$(of b '' one)" "$(of a r1 one)")"
  expect idle-second "the agent did not ask for its second task in the turn that its message started" starts "[$(start 12 13 'do first'),$(start 231 232 'do second')]" last "[$first,$second,$(line_at 230 message 'Start it now.'),$(call_at 231 'dispatch task start')]" work "$(work_with "$(of b '' one)" "$(of a r1 one)")"
  expect idle-first "" published "[$(sent_at 1 a | jq -c '.status = 503'),$(sent_at 2 a | jq -c '.status = null'),$(sent_at 10 a),$(sent_at 90 m),$(sent_at 200 b)]" last "[$(line_at 75 message 'The role of this agent'),$(waits_for 69 a),$(call_at 70 'dispatch task start'),$(line_at 71 answer 'x')]" starts "[$(start 70 71 'do first')]"
  expect idle-second "after the message about the second task, the start said: no task is ready" starts "[$(start 12 13 'do first'),$(start 202 203 'no task is ready' 'no task is ready')]"
  expect idle-second "after the message about the second task, the start gave the task key-a" starts "[$(start 12 13 'do first'),$(start 202 203 $'a notice\n\ndo first\n')]"
  expect idle-first "after the message about the first task, the start gave the task key-c" starts "[$(start 12 13 'do U')]"
  expect idle-first "" starts "[$(start 12 13 'do first' | with_others)]"
  expect idle-first "the agent did not ask for its first task in the turn that its message started" last "[$(waits_for 11 a),$(line_at 13 answer 'Hello.' | jq -c '.ends = true'),$(call_at 15 'dispatch task start')]" starts "[$(start 15 16 'do first')]" work "$(work_with "$(of a '' one)")"
  expect idle-second "" starts "[$(start 12 13 ''),$(start 202 203 'do second')]"
  expect idle-second "the second task was launched 2 times" work "$(work_with "$(of b r2 one 2)" "$(of a r1 one)")"
  expect idle-first "the first task has no report" work "$(work_with "$(of a '' one)")"
  half='the agent stays idle: the message is not there'
  same "a fault of the second half goes before an unknown first one" "$(judged_idle 'UNKNOWN x' 'y')" y
  same "a fault of the first half" "$(judged_idle z 'UNKNOWN x')" z
  same "an unknown second half" "$(judged_idle '' 'UNKNOWN x')" 'UNKNOWN x'
  same "an unknown first half" "$(judged_idle 'UNKNOWN x' '')" 'UNKNOWN x'
  same "the control, and both stayed idle" "$(judged_dropped "$half" "$half")" ''
  same "the control, and one half was not seen" "$(judged_dropped "$half" 'UNKNOWN x')" 'UNKNOWN x'
  same "the control, and nothing was wrong" "$(judged_dropped "$half" '')" 'UNKNOWN a message about a task was dropped, and the judge did not say that the agent stays idle: it found nothing wrong'
  for half in 'the agent stays idle: the message is not there' 'the message about the first task started a turn only after 70 seconds' 'UNKNOWN nobody saw the message about the first task'; do
    same "no task in 15 minutes" "$(judged_start "$half")" "$half"
  done
  for half in '' 'the agent did not ask for its first task in the turn that its message started' 'the first task has no report'; do
    same "no task in 15 minutes, and the turn can go on" "$(judged_start "$half")" 'UNKNOWN the implementer did not get its first task in 15 minutes'
  done
  of_two() {
    printf '%s' "$1" >"$work/run/published.json"
    sent_to_two "$work/run" && echo took || echo waits
  }
  cp "$work/idle/work.json" "$work/run/work.json"
  same "Envoy took the message about the task of two" "$(of_two "[$(sent_at 90 m)]")" took
  same "Envoy refused it" "$(of_two "[$(sent_at 90 m | jq -c '.status = 404')]")" waits
  same "Envoy did not answer" "$(of_two "[$(sent_at 90 m | jq -c '.status = null')]")" waits
  same "only one has a message" "$(of_two "[$(sent_at 10 a)]")" waits
}

one_runs() { read_program=$(staging read "$issue" agents | program_in one) && [ "$read_program" = "$program" ]; }
talk_of_one() {
  if staging read "$issue" conversation one >"$dir/reading.json" 2>"$dir/reading.txt"; then
    mv "$dir/reading.json" "$dir/conversation.json" && plain_talk <"$dir/conversation.json" >"$dir/last.json"
  elif grep -q 'no conversation of the one is on the disk' "$dir/reading.txt"; then
    echo '[]' >"$dir/last.json"
  else
    cat "$dir/reading.txt" >&2
    return 1
  fi
}
idle_now() { works_now && date +%s >"$dir/looked.json" && keep published published && talk_of_one && task_starts <"$dir/last.json" >"$dir/starts.json"; }
told_of_two() { works_now && keep published published && sent_to_two "$dir"; }
dropped() {
  within 7200 "the message about the $1 task is dropped" met_start || unknown "the daemon sent no message about the $1 task"
  within 900 "the implementer \"one\" runs $program" one_runs || unknown "the implementer \"one\" runs ${read_program:-no program that anybody saw}, not $program"
  sleep 300
  one_runs || unknown "the implementer \"one\" does not run $program any more"
  idle_now || unknown "nobody can read the agent after the message about its $1 task was dropped"
}
drop_next() {
  faulty=yes
  staging on "$issue" envoy late --from daemon --body "$task_waiting" --times 1 || unknown "the fault did not start"
}
let_go() {
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
}

run_idle() {
  local first second
  if [ "$case" = idle-dropped ]; then
    leave_others
    drop_next
    dropped first
    first=$(judge_idle "$dir" 0) || unknown "the observations cannot be read"
    let_go
    within 900 "the agent \"one\" has the message to start" told_to_start one || unknown "Dispatch did not reach the agent \"one\""
    within 7200 "the agent \"two\" has its task" told_of_two || unknown "the first task did not end after its message came"
    drop_next
    dropped second
    second=$(judge_idle "$dir" 1) || unknown "the observations cannot be read"
    let_go
    printf '   the judge said of the first task: %s\n   and of the second one: %s\n' "${first:-nothing}" "${second:-nothing}"
    end_case "$program $case" "$(judged_dropped "$first" "$second")"
  fi
  agent_runs
  if ! within 900 "the implementer has its task" began; then
    idle_now || unknown "nobody can read what happened"
    first=$(judge_idle "$dir" 0) || unknown "the observations cannot be read"
    end_case "$program $case" "$(judged_start "$first")"
  fi
  within 10800 "all three tasks have a report" reported 3 || true
  idle_now || unknown "nobody can read what happened"
  { first=$(judge_idle "$dir" 0) && second=$(judge_idle "$dir" 1); } || unknown "the observations cannot be read"
  end_case "$program $case" "$(judged_idle "$first" "$second")"
}
