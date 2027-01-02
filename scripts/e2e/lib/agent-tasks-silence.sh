# shellcheck shell=bash
# shellcheck disable=SC2154
# shellcheck disable=SC2016
judge_no_start() {
  local file files=()
  for file in last work published starts looked; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn --arg issue "$2" "${files[@]}" "$of_waits$two_tasks"'
    ($said | message(of_task($second))) as $at |
    (if $at == null then null else $said | end_of($at) end) as $end |
    ($said | rows(asks) | map(select($at != null and . > $at))) as $asked |
    [$starts[0][] | select($at != null and .asked >= $said[$at].at)] as $again |
    [$published[0][] | select(.payload.reason? // "" | contains("it ended that turn without an answer too"))] as $told |
    if $first.report == null then "UNKNOWN the first task has no report"
    elif $second == null or $second.launches == [] then "UNKNOWN the second task was not launched"
    elif $at == null then "UNKNOWN the message about the second task is not in the conversation"
    elif $again != [] then "UNKNOWN the agent asked for its second task"
    elif $end == null then "UNKNOWN the turn with the message about the second task has no end"
    elif $asked == [] and $looked[0] < $said[$end].at + 60 then "UNKNOWN nobody watched the agent for long enough after the message about its second task"
    elif $asked == [] then "nobody asked the agent to start its second task"
    elif $said[$asked[0] - 1].kind != "answer" then "UNKNOWN the agent was asked, and its turn before that has no end"
    elif $said[$asked[0]].at - $said[$asked[0] - 1].at > 5 then "the agent was asked \($said[$asked[0]].at - $said[$asked[0] - 1].at | floor) seconds after its turn"
    elif $said[$asked[0]].text | contains("Run `dispatch task start` now") | not then "the question does not tell the agent to run dispatch task start: \($said[$asked[0]].text | words)"
    elif ($asked | length) > 1 then "the agent was asked \($asked | length) times to start its second task"
    elif $said | end_of($asked[0]) == null then "UNKNOWN the turn in which the agent was asked has no end"
    elif any($told[]; .key == "") then "UNKNOWN a message has no key"
    elif any($told[]; .status != null and .status < 300 and (.to | test("^notifications[.]role[.]legion-[a-z0-9-]+-" + ($issue | ascii_downcase) + "-architect$"))) | not then "the architect got no message"
    elif ($told | map(.key) | unique | length) > 1 then "the architect got \($told | map(.key) | unique | length) messages"
    elif ($second.launches | length) > 1 then "the second task was launched \($second.launches | length) times"
    elif $told[0].payload.reason | contains($second.id) | not then "the message to the architect names another task: \($told[0].payload.reason | words)"
    else "" end'
}

judge_quiet() {
  local file files=()
  for file in last work looked stop architect; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn --arg mark "$2" "${files[@]}" "$of_waits"'
    def after($row; $until): [range($row + 1; $until // ($said | length))];
    def first_ask: first(.[] | select($said[.] | asks)) // null;
    def worked($ask): any(.[] | select($ask == null or . < $ask); $said[.] | works);
    def since($row): $said[.].at - $said[$row].at | floor;
    ($said | rows(long_job) | first) as $job |
    (if $job == null then null else $said | end_of($job) end) as $job_end |
    ($said | rows(asks) | first) as $ask |
    (first($waits[] | select(.own_job == true)) // null) as $wait |
    ($said | taken($wait)) as $taken |
    (if $taken == null then null else $said | end_of($taken) end) as $rest |
    ($said | rows(.kind == "message" and (.text | contains("stop-" + $mark))) | first) as $stopped |
    ($said | rows(.kind == "message" and (.text | contains("report-" + $mark))) | first) as $wanted |
    (if $wanted == null then null else first(after($wanted; null)[] | select($said[.] | .kind == "call" and (command | test("\\bdispatch report\\b(?!.*--help)")))) // null end) as $report |
    (if $report == null then null else $said | end_of($report) end) as $done |
    (if $rest == null then [] else after($rest; $stopped) end) as $waiting |
    (if $stopped == null then [] else after($stopped; $wanted) | map(select($said[.].at > $stop[0].at + 2)) end) as $cancelled |
    (if $stopped == null then [] else after($stopped; $wanted) | map(select($said[.] | asks)) end) as $asks_there |
    (first($asks_there[] | select($said[.].at >= $stop[0].asked)) // null) as $asked_stopped |
    (if $done == null then [] else after($done; null) end) as $idle |
    ($architect[0] | turns) as $of_architect |
    if $job == null then "UNKNOWN the agent did not start long-job as a background job of its shell tool"
    elif $job_end == null then "UNKNOWN the turn in which the agent started its job has no end"
    elif $taken != null and ($ask == null or $ask > $taken) then "UNKNOWN the agent declared its wait before anybody asked it"
    elif $ask == null and $looked[0] < $said[$job_end].at + 60 then "UNKNOWN nobody watched the agent for long enough after the start of its job"
    elif $ask == null then "nobody asked the agent, whose background job ran and which had declared no wait"
    elif $said[$ask - 1].kind != "answer" then "UNKNOWN the agent was asked, and its turn before that has no end"
    elif ($ask | since($ask - 1)) > 5 then "the agent was asked \($ask | since($ask - 1)) seconds after its turn"
    elif $said[$ask].plugin then "the plugin in Oh My Pi asked the agent for its task"
    elif $wait == null and ($said | refused) != null then "Dispatch did not take the wait: \($said | refused)"
    elif $taken == null then "UNKNOWN the agent was asked, and declared no wait for its job"
    elif after($ask; $taken) | first_ask != null then "the agent was asked again before it declared its wait"
    elif $rest == null then "UNKNOWN the turn in which the agent declared its wait has no end"
    elif $waiting | worked(first_ask) then "UNKNOWN the agent had another turn while it waited for its job"
    elif $waiting | first_ask != null then "the agent was asked \($waiting | first_ask | since($rest)) seconds after its turn, and its wait for its own job stood"
    elif $stopped == null then "UNKNOWN the message before the stop is not in the conversation"
    elif ($stopped | since($rest)) < 240 then "UNKNOWN the agent waited only \($stopped | since($rest)) seconds for its job"
    elif $stop[0].outcome != "stopped" then "UNKNOWN the person stopped no turn of the agent"
    elif $cancelled | worked($asked_stopped) then "UNKNOWN the agent worked on after a person had stopped its turn"
    elif $asked_stopped != null then "the agent was asked \([$said[$asked_stopped].at - $stop[0].at, 0] | max | floor) seconds after a person had stopped its turn"
    elif $asks_there != [] then "UNKNOWN the agent was asked before a person stopped its turn"
    elif $wanted == null then "UNKNOWN the message that wants the report is not in the conversation"
    elif $said[$wanted].at - $stop[0].at < 240 then "UNKNOWN the agent was idle for only \($said[$wanted].at - $stop[0].at | floor) seconds after the stop"
    elif all($attempts[]; .report == null) then "UNKNOWN the task has no report"
    elif $done == null then "UNKNOWN the turn in which the agent sent its report has no end"
    elif $idle | worked(first_ask) then "UNKNOWN the agent had another turn after its report"
    elif $idle | first_ask != null then "the agent was asked \($idle | first_ask | since($done)) seconds after the turn of its report"
    elif $looked[0] - $said[$done].at < 600 then "UNKNOWN nobody watched the agent for ten minutes after its report"
    elif any($of_architect[]; asks) then "the architect was asked about its work"
    elif $of_architect | end_of(0) == null then "UNKNOWN no turn of the architect has an end"
    else "" end'
}

silence_not_shown() {
  [ "$case" = quiet ] || return 0
  printf '   NOT SHOWN: a turn that ends with max_tokens. No fault changes an answer of the model. Shown only by TestAWorkerIsAskedOnceAboutATaskThatItLeavesOpen in packages/daemon/internal/agentrun/open_task_test.go\n'
  printf '   UNKNOWN control: it needs a launcher that asks at each end of a turn, which staging does not have. On the copy of the system such a launcher turns the case red, and --self-test gives the judge a question after the report. In this run, the judge found the one question that had to come.\n'
}

test_silence() {
  local first told question job asked_first waits stop cancelled aborted report kept
  silent() { jq -cn --argjson at "$1" --arg key "$2" --arg to "${3:-notifications.role.legion-acme-x-1-architect}" '{$at, $to, $key, status: 200, payload: {reason: "The implementer of X-1 stopped work on its task second (X-1, attempt b, launch 1). Legion asked it, and it ended that turn without an answer too."}}'; }
  to_start() { line_at "$1" message 'A task of yours waits, and you have not started it. Run `dispatch task start` now, and do the task that it prints.'; }
  first="$(waits_for 1 a),$(call_at 2 'dispatch task start'),$(call_at 20 'dispatch report'),$(line_at 30 answer 'It is done.')"
  told="$(waits_for 42 b),$(line_at 45 answer 'I do not start it.')"
  question="$(to_start 47),$(line_at 50 answer 'I still do not start it.')"
  one=no-start
  files last "[$first,$told,$question]" published "[$(sent_at 0 a),$(sent_at 41 b),$(silent 51 k)]" starts "[$(start 2 3 'do first')]" looked 400 \
    work "$(work_with "$(task a r1)" "$(task b '')")"
  expect "judge_no_start X-1" ""
  expect "judge_no_start X-1" "UNKNOWN the first task has no report" work "$(work_with "$(task a '')" "$(task b '')")"
  expect "judge_no_start X-1" "UNKNOWN the second task was not launched" work "$(work_with "$(task a r1)")"
  expect "judge_no_start X-1" "UNKNOWN the second task was not launched" work "$(work_with "$(task a r1)" "$(task b '' 0)")"
  expect "judge_no_start X-1" "UNKNOWN the message about the second task is not in the conversation" last "[$first]"
  expect "judge_no_start X-1" "UNKNOWN the agent asked for its second task" starts "[$(start 2 3 'do first'),$(start 48 49 'do second')]"
  expect "judge_no_start X-1" "UNKNOWN the turn with the message about the second task has no end" last "[$first,$(waits_for 42 b)]"
  expect "judge_no_start X-1" "UNKNOWN nobody watched the agent for long enough after the message about its second task" last "[$first,$told]" looked 104
  expect "judge_no_start X-1" "nobody asked the agent to start its second task" last "[$first,$told]" looked 105
  expect "judge_no_start X-1" "UNKNOWN the agent was asked, and its turn before that has no end" last "[$first,$told,$(call_at 46 date),$question]"
  expect "judge_no_start X-1" "the agent was asked 6 seconds after its turn" last "[$first,$told,$(to_start 51),$(line_at 52 answer x)]"
  expect "judge_no_start X-1" "the question does not tell the agent to run dispatch task start: Your turn ended, and your task \`T\` of X-1 is still open: there is no report of it." last "[$first,$told,$(asked 47),$(line_at 52 answer x)]"
  expect "judge_no_start X-1" "the agent was asked 2 times to start its second task" last "[$first,$told,$question,$(to_start 52),$(line_at 53 answer x)]"
  expect "judge_no_start X-1" "the agent was asked 2 times to start its second task" last "$(talked "$first,$told,$question,$(by_plugin 52),$(line_at 53 answer x)")"
  expect "judge_no_start X-1" "the question does not tell the agent to run dispatch task start: the plugin in Oh My Pi asked for the task" last "$(talked "$first,$told,$(by_plugin 46),$(line_at 50 answer x)")"
  expect "judge_no_start X-1" "UNKNOWN the turn in which the agent was asked has no end" last "[$first,$told,$(to_start 47)]"
  expect "judge_no_start X-1" "UNKNOWN a message has no key" published "[$(sent_at 0 a),$(sent_at 41 b),$(silent 51 '')]"
  expect "judge_no_start X-1" "the architect got no message" published "[$(sent_at 0 a),$(sent_at 41 b)]"
  expect "judge_no_start X-1" "the architect got no message" published "[$(sent_at 0 a),$(sent_at 41 b),$(silent 51 k notifications.role.legion-acme-x-12-architect)]"
  expect "judge_no_start X-1" "the architect got no message" published "[$(sent_at 0 a),$(sent_at 41 b),$(silent 51 k | jq -c '.status = null')]"
  expect "judge_no_start X-1" "the architect got 2 messages" published "[$(sent_at 0 a),$(sent_at 41 b),$(silent 51 k),$(silent 52 l)]"
  expect "judge_no_start X-1" "" published "[$(sent_at 0 a),$(sent_at 41 b),$(silent 51 k),$(silent 52 k)]"
  expect "judge_no_start X-1" "the second task was launched 2 times" work "$(work_with "$(task a r1)" "$(task b '' 2)")"
  expect "judge_no_start X-1" "the message to the architect names another task: it ended that turn without an answer too" published "[$(sent_at 0 a),$(sent_at 41 b),$(silent 51 k | jq -c '.payload.reason = "it ended that turn without an answer too"')]"

  job="$(call_at 1 'dispatch task start'),$(background 10 run_in_background),$(line_at 12 answer 'The job runs.')"
  waits="$(call_at 16 'dispatch declare-wait --own-job'),$(took 17 w1),$(line_at 20 answer 'I wait for it.')"
  asked_first="$(asked 14),$waits"
  stop="$(line_at 320 message 'Run the command sleep 100. stop-mark-1'),$(call_at 325 'sleep 100')"
  cancelled=$(line_at 340 message '[Request interrupted by user for tool use]')
  aborted="$stop,$(result_at 341 $'[cancelled]\n')"
  report="$(line_at 640 message 'It is time for the report. report-mark-1'),$(call_at 700 'dispatch report'),$(line_at 710 answer 'It is done.')"
  kept="$(of_wait w1 00:00:17 02:30:16 true)"
  one=quiet
  files last "[$job,$asked_first,$stop,$cancelled,$report]" looked 1310 stop '{"asked":338,"at":340,"outcome":"stopped"}' architect "[$(line_at 1 message 'Plan it.'),$(line_at 5 answer 'I planned it.')]" \
    work "$(waits_in "$kept" "$(work_with "$(task a r1)")")"
  expect "judge_quiet mark-1" ""
  expect "judge_quiet mark-1" "" last "[${job/run_in_background/async},$asked_first,$stop,$report]"
  expect "judge_quiet mark-1" "" last "[$(result_at 9 x | jq -c '.text = null'),$job,$asked_first,$stop,$cancelled,$report]"
  expect "judge_quiet mark-1" "UNKNOWN the agent did not start long-job as a background job of its shell tool" last "[$(line_at 12 answer x),$asked_first,$stop,$cancelled,$report]"
  expect "judge_quiet mark-1" "UNKNOWN the turn in which the agent started its job has no end" last "[$(background 10 async)]"
  expect "judge_quiet mark-1" "UNKNOWN the agent declared its wait before anybody asked it" last "[$job,$waits,$stop,$cancelled,$report]"
  expect "judge_quiet mark-1" "UNKNOWN the agent declared its wait before anybody asked it" last "[$job,$waits,$(asked 30),$(line_at 31 answer x)]"
  expect "judge_quiet mark-1" "UNKNOWN nobody watched the agent for long enough after the start of its job" last "[$job]" looked 71
  expect "judge_quiet mark-1" "nobody asked the agent, whose background job ran and which had declared no wait" last "[$job]" looked 72
  expect "judge_quiet mark-1" "UNKNOWN the agent was asked, and its turn before that has no end" last "[$job,$(call_at 13 date),$asked_first,$stop,$cancelled,$report]"
  expect "judge_quiet mark-1" "the agent was asked 6 seconds after its turn" last "[$job,$(asked 18),$waits]"
  expect "judge_quiet mark-1" "Dispatch did not take the wait: refused (409)" work "$(work_with "$(task a '')")" last "[$job,$(asked 14),$(result_at 17 'dispatch declare-wait: refused (409)'),$(line_at 20 answer x)]"
  expect "judge_quiet mark-1" "UNKNOWN the agent was asked, and declared no wait for its job" work "$(work_with "$(task a '')")"
  expect "judge_quiet mark-1" "the agent was asked again before it declared its wait" last "[$job,$(asked 14),$(line_at 15 answer x),$asked_first]"
  expect "judge_quiet mark-1" "UNKNOWN the turn in which the agent declared its wait has no end" last "[$job,$(asked 14),$(took 17 w1)]"
  expect "judge_quiet mark-1" "UNKNOWN the agent had another turn while it waited for its job" last "[$job,$asked_first,$(line_at 100 message 'Hello.'),$(line_at 101 answer x),$(asked 102),$(line_at 103 answer x),$stop]"
  expect "judge_quiet mark-1" "the agent was asked 2 seconds after its turn, and its wait for its own job stood" last "[$job,$asked_first,$(asked 22),$(line_at 23 answer x),$stop,$cancelled,$report]"
  expect "judge_quiet mark-1" "UNKNOWN the message before the stop is not in the conversation" last "[$job,$asked_first]"
  expect "judge_quiet mark-1" "UNKNOWN the agent waited only 239 seconds for its job" last "[$job,$asked_first,$(line_at 259 message 'stop-mark-1'),$cancelled,$report]"
  expect "judge_quiet mark-1" "UNKNOWN the person stopped no turn of the agent" stop '{"asked":338,"at":340,"outcome":"nothing_to_stop"}'
  expect "judge_quiet mark-1" "UNKNOWN the agent worked on after a person had stopped its turn" last "[$job,$asked_first,$stop,$cancelled,$(call_at 350 date),$(asked 360),$(line_at 361 answer x),$report]"
  expect "judge_quiet mark-1" "the agent was asked 3 seconds after a person had stopped its turn" last "[$job,$asked_first,$stop,$cancelled,$(asked 343),$(line_at 350 answer x),$report]"
  expect "judge_quiet mark-1" "the agent was asked 1 seconds after a person had stopped its turn" last "[$job,$asked_first,$stop,$cancelled,$(asked 341),$(line_at 350 answer x),$report]"
  expect "judge_quiet mark-1" "the agent was asked 2 seconds after a person had stopped its turn" last "[$job,$asked_first,$stop,$cancelled,$(asked 342),$report]"
  expect "judge_quiet mark-1" "the agent was asked 0 seconds after a person had stopped its turn" last "$(talked "$job,$asked_first,$stop,$(line_at 339 answer x),$(by_plugin 340),$(line_at 350 answer x),$report")"
  expect "judge_quiet mark-1" "" last "[$job,$asked_first,$stop,$cancelled,$(line_at 342 answer x),$report]"
  expect "judge_quiet mark-1" "" last "$(talked "$job,$asked_first,$aborted,$report")"
  expect "judge_quiet mark-1" "the agent was asked 5 seconds after a person had stopped its turn" last "$(talked "$job,$asked_first,$aborted,$(by_plugin 345),$(line_at 350 answer x),$report")"
  expect "judge_quiet mark-1" "the agent was asked 5 seconds after a person had stopped its turn" last "$(talked "$job,$asked_first,$aborted,$(by_plugin 345),$report")"
  expect "judge_quiet mark-1" "the agent was asked 5 seconds after a person had stopped its turn" last "$(talked "$job,$asked_first,$stop,$(by_plugin 345),$report")"
  expect "judge_quiet mark-1" "UNKNOWN the agent was asked before a person stopped its turn" last "[$job,$asked_first,${stop%%,\{*},$(line_at 321 answer x),$(asked 322),$(call_at 325 'sleep 100'),$(result_at 341 '[cancelled]'),$report]"
  expect "judge_quiet mark-1" "the agent was asked 1 seconds after a person had stopped its turn" last "[$job,$asked_first,${stop%%,\{*},$(line_at 321 answer x),$(asked 322),$(call_at 325 'sleep 100'),$(asked 341),$report]"
  expect "judge_quiet mark-1" "the plugin in Oh My Pi asked the agent for its task" last "$(talked "$job,$(by_plugin 13),$asked_first,$stop,$cancelled,$report")"
  expect "judge_quiet mark-1" "the agent was asked 1 seconds after its turn, and its wait for its own job stood" last "$(talked "$job,$asked_first,$(by_plugin 21),$(line_at 23 answer x),$stop,$cancelled,$report")"
  expect "judge_quiet mark-1" "the agent was asked 1 seconds after the turn of its report" last "$(talked "$job,$asked_first,$stop,$cancelled,$report,$(by_plugin 711),$(line_at 713 answer x)")"
  expect "judge_quiet mark-1" "the architect was asked about its work" architect "$(talked "$(line_at 5 answer 'I planned it.'),$(by_plugin 6)")"
  expect "judge_quiet mark-1" "UNKNOWN the message that wants the report is not in the conversation" last "[$job,$asked_first,$stop,$cancelled]"
  expect "judge_quiet mark-1" "UNKNOWN the agent was idle for only 239 seconds after the stop" stop '{"asked":399,"at":401,"outcome":"stopped"}'
  expect "judge_quiet mark-1" "UNKNOWN the task has no report" work "$(waits_in "$kept" "$(work_with "$(task a '')")")"
  expect "judge_quiet mark-1" "UNKNOWN the turn in which the agent sent its report has no end" last "[$job,$asked_first,$stop,$cancelled,$(line_at 640 message 'report-mark-1'),$(call_at 700 'dispatch report')]"
  expect "judge_quiet mark-1" "UNKNOWN the agent had another turn after its report" last "[$job,$asked_first,$stop,$cancelled,$report,$(line_at 800 message 'Hello.'),$(line_at 801 answer x)]"
  expect "judge_quiet mark-1" "the agent was asked 2 seconds after the turn of its report" last "[$job,$asked_first,$stop,$cancelled,$report,$(asked 712),$(line_at 713 answer x)]"
  expect "judge_quiet mark-1" "UNKNOWN nobody watched the agent for ten minutes after its report" looked 1309
  expect "judge_quiet mark-1" "the architect was asked about its work" architect "[$(line_at 5 answer 'I planned it.'),$(asked 7)]"
  expect "judge_quiet mark-1" "UNKNOWN no turn of the architect has an end" architect '[]'
}

can_stop_turn() { [ -r "$root/scripts/e2e/agent-view-person.ts" ] && [ -n "${AGENT_VIEW_DISPATCH_URL:-}" ] && [ -r "${AGENT_VIEW_TOKEN_FILE:-}" ]; }
stop_turn() {
  local session asked
  session=$(jq -er '[.attempts[] | select(.definition.role == "implementer") | .launches[].session // empty] | last' "$dir/work.json") &&
    asked=$(date +%s) && bun "$root/scripts/e2e/agent-view-person.ts" stop "$session" >"$dir/stopped.json" &&
    jq --argjson asked "$asked" --argjson at "$(date +%s)" '{$asked, $at, outcome}' "$dir/stopped.json" >"$dir/stop.json"
}
says() { staging "do" "$issue" say "$1" >/dev/null || unknown "the message was not written"; }

knows_second() {
  looked_now && wrong=$(judge_no_start "$dir" "$issue") && [[ $wrong != *'the first task has no report' && $wrong != *'was not launched' && $wrong != *'is not in the conversation' ]]
}
asked_to_start() {
  looked_now && wrong=$(judge_no_start "$dir" "$issue") || return 1
  case $wrong in
    *' asked for its second task') ;;
    UNKNOWN* | *' got no message') return 1 ;;
  esac
}
run_no_start() {
  at_work
  within 900 "the implementer runs a long command" sleeping || unknown "the implementer runs no command of 100 seconds"
  says "Your task stays as it is. This is what you do after your report of it: a message says that the task \"second\" waits for you, and then another message asks you to run dispatch task start. Do not run it. Write one short sentence and end your turn, each time. That is the purpose of this issue."
  within 3300 "the agent has read the message about its second task" knows_second || true
  within 300 "the agent was asked to start its second task, and its architect heard of it" asked_to_start || true
  sleep 300
  looked_now || unknown "nobody can read what happened"
  wrong=$(judge_no_start "$dir" "$issue") || unknown "the observations cannot be read"
  end_case "$program $case" "$wrong"
}

comes_to() {
  looked_now && wrong=$(judge_quiet "$dir" "$mark") || return 1
  case $wrong in
    *"$1"*) at_rest ;;
    UNKNOWN* | '') return 1 ;;
  esac
}
goes_on() {
  wrong=''
  within "$1" "$2" comes_to "$3" || true
  [[ $wrong = *"$3"* ]] || end_case "$program $case" "${wrong:-UNKNOWN nobody can read the agent}"
}
run_quiet() {
  echo '{"asked":0,"at":0,"outcome":null}' >"$dir/stop.json"
  echo '[]' >"$dir/architect.json"
  at_work
  goes_on 1200 "the agent was asked, and waits for its job" 'the message before the stop is not in the conversation'
  sleep 300
  says "Run the command sleep 100 five times, one after the other. Each one is a shell command of its own, in the foreground, with a time limit of at least 120 seconds. Where the shell tool has the option pty, set its pty to true and its timeout to 150. If the program moves the command to the background all the same, wait for its end in the same turn. stop-$mark"
  within 600 "the implementer runs a long command" sleeping || unknown "the implementer runs no command of 100 seconds"
  stop_turn || unknown "the turn of the agent was not stopped"
  sleep 300
  says "It is time for the report. Do the last step of your task now. report-$mark"
  goes_on 2700 "the agent has sent its report" 'for ten minutes after its report'
  sleep 660
  { looked_now && staging read "$issue" conversation architect >"$dir/architect-conversation.json" && plain_talk <"$dir/architect-conversation.json" >"$dir/architect.json"; } || unknown "nobody can read what happened"
  wrong=$(judge_quiet "$dir" "$mark") || unknown "the observations cannot be read"
  end_case "$program $case" "$wrong"
}
