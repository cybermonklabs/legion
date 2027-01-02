# shellcheck shell=bash
# shellcheck disable=SC2154
# shellcheck disable=SC2016
of_waits='
  def time: (capture("^(?<whole>[0-9T:-]+)(?<part>[.][0-9]+)?Z$") // error("not a time: \(.)")) | (.whole + "Z" | fromdateiso8601) + ("0" + (.part // "") | tonumber);
  def works: .kind == "answer" or .kind == "call";
  def turns: map(.text //= "") | [.[] | ., (if .ends then {at, kind: "message", plugin: true, text: "the plugin in Oh My Pi asked for the task"} else empty end)];
  def asks: .kind == "message" and (.plugin or (.text | test("^(Your turn ended, and your task |A task of yours waits, and you have not started it[.])")));
  def from_legion: asks or (.kind == "message" and (.text | test("A task of \\S+ waits for you: |The time of your wait \\S+ came|(^|\n) *(Envoy message )?from: \"?legion-daemon:|^(Your last turn ended and left a task|The program that runs you ended|Your workspace was made anew|Your background )")));
  def by_program: .text | test("^\\s*<(command-|local-command-|system-reminder>|task-notification>)");
  def rows(is): . as $said | [range(length) as $at | select($said[$at] | is) | $at];
  def end_of($from): . as $said | first(range($from; length) as $at | select($said[$at].kind == "answer" and ($said[$at + 1].kind // "message") == "message") | $at) // null;
  def command: .text | fromjson | .command? // "" | tostring;
  def long_job: .kind == "call" and (command | test("^\\s*echo long-job; sleep 10000\\s*$")) and (.text | fromjson | .run_in_background? == true or .async? == true);
  def refused: first(.[] | select(.kind == "result") | .text | capture("(^|\n)dispatch declare-wait: (?<why>refused[^\n]*)").why) // null;
  def taken($wait): if $wait == null then null else . as $said | first(range(length) as $at | select($said[$at] | (.kind == "result" or .kind == "message") and (from_legion | not) and (.text | contains($wait.id))) | $at) // null end;
  def words: gsub("\\s+"; " ") | .[:100];
  ($last[0] | turns) as $said |
  [$work[0].attempts[] | select(.definition.role == "implementer")] as $attempts |
  ([$work[0].people.waits[]?.task_wait | values | select(.attempt | IN($attempts[].id))] | sort_by(.declared_at | time)) as $waits |
'

judge_wait() {
  local file files=()
  for file in last work published looked stop requests ready; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn --arg which "$2" "${files[@]}" "$acts$of_waits"'
    ($which == "first") as $plain |
    $waits[if $plain then 0 else 1 end] as $wait |
    (if $wait == null then 0 else $wait.wake_at | time end) as $wake |
    (if $plain then $wake else $stop[0].asked end) as $from |
    (if $plain then $wake + 60 else $stop[0].up + 120 end) as $by |
    ($said | taken($wait)) as $taken |
    (if $taken == null then null else $said | end_of($taken) end) as $end |
    ($said | rows(.kind == "message" and (.text | contains("The time of your wait \($wait.id) came")))) as $heard |
    (if $end == null then [] else $said[$end + 1:$heard[0]] end) as $between |
    (first($between[] | select((works or (.kind == "message" and (by_program | not))) and .at < $wake)) // null) as $early |
    ($wake - ($early.at // $wake) | ceil) as $before |
    if $wait == null and ($said | refused) != null then "Dispatch did not take the \($which) wait: \($said | refused)"
    elif $wait == null then "UNKNOWN the agent declared no \($which) wait"
    elif $end == null then "UNKNOWN the turn in which the agent declared its \($which) wait has no end"
    elif $said[$end].at > $wake - 60 then "UNKNOWN the agent had ended its turn less than a minute before the end of its \($which) wait"
    elif ($plain | not) and ($stop[0].gone > $wake or $stop[0].asked < $wake) then "UNKNOWN the daemon was not down at the end of the \($which) wait"
    elif ($plain | not) and $stop[0].gone < $wake - 90 then "UNKNOWN the daemon was away for the last \($wake - $stop[0].gone | floor) seconds of the second wait"
    elif $early != null and ($early | from_legion) then "the agent got a message \($before) seconds before the end of its \($which) wait: \($early.text | words)"
    elif $early.kind? == "message" then "UNKNOWN somebody wrote to the agent \($before) seconds before the end of its \($which) wait: \($early.text | words)"
    elif $early != null then "the agent worked \($before) seconds before the end of its \($which) wait"
    elif $plain and ($requests[0].early? // 0) > 0 then "the agent asked the model \($requests[0].early) times before the end of its \($which) wait"
    elif $heard == [] and $looked[0] < $by then "UNKNOWN nobody watched the agent for long enough after its \($which) wait"
    elif $heard == [] and any($between[]; works) then "UNKNOWN the agent had another turn, and it got no message about the end of its \($which) wait"
    elif $heard == [] then "the agent stays idle: it got no message about the end of its \($which) wait"
    elif $said[$heard[0]].at < $from - 2 then "the message about the end of the \($which) wait came \($from - $said[$heard[0]].at | ceil) seconds too early"
    elif $said[$heard[0]].at > $by then "the message about the end of the \($which) wait came \($said[$heard[0]].at - $from | floor) seconds late"
    elif ($heard | length) > 1 then "the agent got \($heard | length) messages about the end of its \($which) wait"
    elif any($said[$heard[0] + 1:][]; acts) | not then "UNKNOWN the model did nothing after the message about the end of the \($which) wait"
    elif $plain and $requests[0] != null and $requests[0].all == 0 then "UNKNOWN nobody saw a request of the agent to the model, also after its \($which) wait"
    elif $plain and ($ready[0] | not) then "UNKNOWN no other task of the agent was ready in its \($which) wait"
    else "" end'
}

judge_killed() {
  local file files=()
  for file in last work published looked kills seen; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn --arg which "$2" "${files[@]}" "$acts$of_waits"'
    ($which == "plain") as $plain |
    $kills[0][if $plain then 0 else 1 end] as $kill |
    (if $plain then $waits[0] else first($waits[] | select(.own_job == true)) // null end) as $wait |
    (if $wait == null then 0 else $wait.wake_at | time end) as $wake |
    ([$attempts[] | .id as $attempt | .launches[] | {attempt: $attempt, launch: .number} | select(IN($kill.known[]?) | not)] | .[0]) as $next |
    ([$published[0][] | select(.payload.kind? == "task-waiting" and {attempt: .payload.attempt, launch: .payload.launch} == $next) | .at] | min) as $told |
    ([$told, $seen[0][if $plain then 0 else 1 end]] | map(values) | min) as $launched |
    ($kill.at // 0) as $at |
    (if $plain then $wake else $at end) as $from |
    ($said | rows($kill != null and .at > $kill.at)) as $later |
    (first($later[] | select($said[.] | works)) // null) as $work_at |
    [$later[] | select($work_at == null or . < $work_at) | $said[.] | select(.kind == "message" and (by_program | not)).text] as $prompts |
    if $wait == null and ($said | refused) != null then "Dispatch did not take the wait: \($said | refused)"
    elif $wait == null then "UNKNOWN the agent declared no wait\(if $plain then "" else " for its own job" end)"
    elif $plain and $wait.own_job then "UNKNOWN the first wait of the agent is one for its own job"
    elif ($plain | not) and (any($said[]; long_job) | not) then "UNKNOWN the agent did not start long-job as a background job of its shell tool"
    elif $wake - $at < (if $plain then 60 else 1800 end) then "UNKNOWN the agent program ended only \($wake - $at | floor) seconds before the end of its wait"
    elif $plain and $work_at != null and $said[$work_at].at < $wake - 2 then "the agent worked again \($wake - $said[$work_at].at | ceil) seconds before the end of its wait"
    elif $plain and $launched != null and $launched < $wake - 2 then "the next launch came \($wake - $launched | ceil) seconds before the end of the wait"
    elif $next == null and $looked[0] < $from + 180 then "UNKNOWN nobody watched the work for long enough"
    elif $next == null then "the work got no launch in the \($looked[0] - $from | floor) seconds after the end of the \(if $plain then "wait" else "agent that waited for its own job" end)"
    elif $launched == null then "UNKNOWN nobody saw when the next launch began"
    elif $launched > $from + 180 then "the next launch came \($launched - $from | floor) seconds after the end of the \(if $plain then "wait" else "agent that waited for its own job" end)"
    elif $plain then ""
    elif $work_at == null then "UNKNOWN the agent had no turn after its second start"
    elif any($prompts[]; test("These background jobs of yours (still ran then|had ended before)")) | not then "the first prompt after the end of the agent does not speak of its background job: \($prompts[0] // "there is none" | words)"
    elif any($prompts[]; test("These background jobs of yours (still ran then|had ended before)") and contains("long-job")) | not then "the first prompt after the end of the agent speaks of background jobs, and does not name long-job"
    else "" end'
}

judge_answers() {
  local file files=()
  for file in last work published looked; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn --arg mark "$2" --arg issue "$3" "${files[@]}" "$acts$of_waits"'
    def half($n):
      ["first", "second"][$n] as $which |
      (($said | rows(.kind == "message" and (.text | contains("\($which)-" + $mark)))) | first) as $at |
      (if $at == null then null else $said | end_of($at) end) as $end |
      ($said | taken($waits[$n])) as $before |
      ($said | taken($waits[$n + 1])) as $again |
      ($said | rows(asks) | map(select($at != null and . > $at and ($again == null or . < $again)))) as $asked |
      ($said | rows(asks) | map(select($before != null and . > $before and . < $at))) as $standing |
      if $waits[$n] == null or $before == null then "UNKNOWN the agent declared no wait before the \($which) message"
      elif $at == null then "UNKNOWN the \($which) message is not in the conversation"
      elif $before > $at then "UNKNOWN the agent declared its wait only after the \($which) message"
      elif $standing != [] then "the agent was asked before the \($which) message, and its wait stood"
      elif $end == null then "UNKNOWN the turn of the \($which) message has no end"
      elif $again != null and $again < $end then "UNKNOWN the agent declared its wait again in the turn of the \($which) message"
      elif $asked == [] and $looked[0] < $said[$end].at + 60 then "UNKNOWN nobody watched the agent for long enough after the \($which) message"
      elif $asked == [] then "nobody asked the agent, which answered the \($which) message and declared no new wait"
      elif $said[$asked[0] - 1].kind != "answer" then "UNKNOWN the agent was asked after the \($which) message, and its turn before that has no end"
      elif $said[$asked[0]].at - $said[$asked[0] - 1].at > 5 then "the agent was asked \($said[$asked[0]].at - $said[$asked[0] - 1].at | floor) seconds after its answer to the \($which) message"
      elif ($asked | length) > 1 then "the agent was asked \($asked | length) times after the \($which) message"
      elif $said[$asked[0]].plugin then "the plugin in Oh My Pi asked the agent after the \($which) message, and the launcher did not"
      elif $again == null and ($said | refused) != null then "Dispatch did not take the wait after the \($which) message: \($said | refused)"
      elif $again == null then "UNKNOWN the agent was asked after the \($which) message, and declared no wait"
      elif $said | end_of($again) == null then "UNKNOWN the turn in which the agent declared its wait after the \($which) message has no end"
      else "" end;
    (first($said[] | select(.kind == "message" and (.text | contains("first-" + $mark))).at) // null) as $since |
    [$published[0][] | select(.payload.reason? != null and $since != null and .at >= $since and (.to | test("^notifications[.]role[.]legion-[a-z0-9-]+-" + ($issue | ascii_downcase) + "-architect$")))] as $told |
    ($said | taken($waits[2])) as $last_wait |
    (if $last_wait == null then [] else $said | rows(asks) | map(select(. > $last_wait)) end) as $asked_late |
    if $waits == [] and ($said | refused) != null then "Dispatch did not take the wait: \($said | refused)"
    elif $told != [] then "the architect got a message: \($told[0].payload.reason | tostring | words)"
    elif half(0) != "" then half(0)
    elif half(1) != "" then half(1)
    elif $asked_late != [] then "the agent was asked again after it had declared its third wait"
    else "" end'
}

judged_undelivered() {
  case "$1|$2" in
    '|the agent stays idle: '*) ;;
    '|UNKNOWN'*) printf '%s' "$2" ;;
    '|'*) printf 'UNKNOWN the message about the end of a wait was dropped, and the judge did not say that the agent stays idle: %s' "${2:-it found nothing wrong}" ;;
    *) printf '%s' "$1" ;;
  esac
}

wait_not_shown() {
  case $case in
    wait | wait-dropped)
      printf '   NOT SHOWN: a new launch in a wait, whose message goes out only at the end of that wait. The daemon opens the next task of an agent only after the report of the one before. Shown only by TestTheMessageAboutATaskGoesOutWhenTheWaitOfItsAgentEnds in packages/daemon/internal/daemon/task_wait_holds_message_test.go\n'
      [ -z "$no_model" ] || printf '   NOT SHOWN: a request to the model that leaves no line in the conversation. No door stands before the model here.\n'
      ;;
  esac
}

test_wait() {
  local declaring said first second heard plain job shell lost kills asks
  of_wait() { jq -cn --arg id "$1" --arg at "$2" --arg wake "$3" --argjson own "${4:-false}" '{current: false, task_wait: {id: $id, attempt: "a", launch: 1, own_job: $own, declared_at: "1970-01-01T\($at)Z", wake_at: "1970-01-01T\($wake)Z"}}'; }
  waits_in() { jq -c --argjson waits "[$1]" '.people.waits = $waits' <<<"$2"; }
  result_at() { jq -cn --argjson at "$1" --arg text "$2" '{$at, id: "w", kind: "result", text: $text}'; }
  took() { result_at "$1" "{\"key\":\"$2\",\"saved\":true,\"sent\":true,\"status\":201}"; }
  came() { line_at "$1" message "The time of your wait $2 came."$'\n'"You waited on this: a pause of X-1"; }
  by_plugin() { jq -cn --argjson at "$1" '{$at, id: "p", kind: "message", name: "legion-phase-reminder", text: "Your turn ended with task T of X-1 still owed: call the legion tool."}'; }
  talked() { printf '[%s]' "$1" | plain_talk; }
  declaring=$(call_at 10 'dispatch declare-wait --waiting-on x')
  said="$declaring,$(took 11 w1),$(line_at 12 answer 'I wait.')"
  first="$(came 131 w1),$(call_at 135 'dispatch declare-wait --waiting-on y'),$(took 136 w2),$(line_at 137 answer 'I wait again.')"
  second="$(came 650 w2),$(line_at 655 answer 'I am done.')"
  one='wait'
  files last "[$said,$first,$second]" published '[]' looked 800 stop '{"gone":560,"asked":630,"up":640}' requests '{"early":0,"all":4}' ready true \
    work "$(waits_in "$(of_wait w2 00:02:16.5 00:10:16),$(of_wait w1 00:00:11.25 00:02:10)" "$(work_with "$(task a '')")")"
  expect "judge_wait first" ""
  expect "judge_wait second" ""
  expect "judge_wait first" "UNKNOWN the agent declared no first wait" work "$(work_with "$(task a '')")"
  expect "judge_wait second" "UNKNOWN the agent declared no second wait" work "$(waits_in "$(of_wait w1 00:00:11 00:02:10)" "$(work_with "$(task a '')")")"
  expect "judge_wait first" "Dispatch did not take the first wait: refused (409): RUN_REPORT_CONFLICT: no" work "$(work_with "$(task a '')")" last "[$declaring,$(result_at 11 'dispatch declare-wait: refused (409): RUN_REPORT_CONFLICT: no')]"
  expect "judge_wait first" "UNKNOWN the turn in which the agent declared its first wait has no end" last "[$declaring,$(took 11 w1)]"
  expect "judge_wait first" "UNKNOWN the agent had ended its turn less than a minute before the end of its first wait" last "[$declaring,$(took 11 w1),$(line_at 71 answer 'I wait.'),$first]"
  expect "judge_wait second" "UNKNOWN the daemon was not down at the end of the second wait" stop '{"gone":617,"asked":630,"up":640}'
  expect "judge_wait second" "UNKNOWN the daemon was not down at the end of the second wait" stop '{"gone":560,"asked":615,"up":640}'
  expect "judge_wait second" "UNKNOWN the daemon was away for the last 91 seconds of the second wait" stop '{"gone":525,"asked":630,"up":640}'
  expect "judge_wait second" "" stop '{"gone":526,"asked":630,"up":640}'
  expect "judge_wait first" "the agent got a message 118 seconds before the end of its first wait: the plugin in Oh My Pi asked for the task" last "$(talked "$said,$(by_plugin 13),$(line_at 20 answer x),$first,$second")"
  expect "judge_wait second" "the agent got a message 479 seconds before the end of its second wait: the plugin in Oh My Pi asked for the task" last "$(talked "$said,$first,$(by_plugin 138),$(line_at 140 answer x),$second")"
  expect "judge_wait first" "the agent got a message 30 seconds before the end of its first wait: Your last turn ended and left a task of yours open." last "[$said,$(line_at 100 message 'Your last turn ended and left a task of yours open.'),$(line_at 101 answer x),$first]"
  expect "judge_wait first" "the agent got a message 30 seconds before the end of its first wait: envoy: from: \"legion-daemon:X\" Hello." last "[$said,$(line_at 100 message $'envoy:\n  from: "legion-daemon:X"\n  Hello.'),$(line_at 101 answer x),$first]"
  expect "judge_wait first" "the agent worked 30 seconds before the end of its first wait" last "[$said,$(line_at 99 message '<task-notification>x'),$(line_at 100 answer 'API Error: 529 busy'),$first]"
  expect "judge_wait second" "UNKNOWN the model did nothing after the message about the end of the second wait" last "[$said,$first,$(came 650 w2),$(line_at 655 answer 'API Error: 529 busy')]"
  expect "judge_wait first" "the agent got a message 30 seconds before the end of its first wait: A task of X-1 waits for you: T, attempt b, launch 1." last "[$said,$(line_at 100 message 'A task of X-1 waits for you: T, attempt b, launch 1.'),$(line_at 101 answer 'x'),$first]"
  expect "judge_wait second" "the agent got a message 16 seconds before the end of its second wait: The time of your wait w1 came. You waited on this: a pause of X-1" last "[$said,$first,$(came 600 w1),$second]"
  expect "judge_wait first" "UNKNOWN somebody wrote to the agent 30 seconds before the end of its first wait: Hello." last "[$said,$(line_at 100 message 'Hello.'),$(line_at 101 answer 'x'),$first]"
  expect "judge_wait first" "" last "[$said,$(line_at 100 message '<system-reminder>x'),$first]"
  expect "judge_wait first" "the agent worked 30 seconds before the end of its first wait" last "[$said,$(line_at 99 message '<task-notification>x'),$(call_at 100 date),$first]"
  expect "judge_wait first" "the agent asked the model 2 times before the end of its first wait" requests '{"early":2,"all":4}'
  expect "judge_wait second" "" requests '{"early":2,"all":4}'
  expect "judge_wait first" "" last "[$declaring,$(result_at 11 'Backgrounded as job bg_1'),$(line_at 11 message 'Background job bg_1 (x): {"key":"w1"}'),$(line_at 12 answer 'I wait.'),$first]"
  expect "judge_wait first" "" requests null
  expect "judge_wait first" "UNKNOWN nobody watched the agent for long enough after its first wait" last "[$said]" looked 189
  expect "judge_wait second" "UNKNOWN nobody watched the agent for long enough after its second wait" last "[$said,$first]" looked 759
  expect "judge_wait first" "the agent stays idle: it got no message about the end of its first wait" last "[$said]" looked 190
  expect "judge_wait second" "the agent stays idle: it got no message about the end of its second wait" last "[$said,$first]"
  expect "judge_wait first" "UNKNOWN the agent had another turn, and it got no message about the end of its first wait" last "[$said,$(line_at 140 message 'Hello.'),$(line_at 141 answer 'x')]"
  expect "judge_wait first" "the message about the end of the first wait came 5 seconds too early" last "[$said,$(came 125 w1),$(line_at 126 answer x)]"
  expect "judge_wait second" "the message about the end of the second wait came 10 seconds too early" last "[$said,$first,$(came 620 w2),$(line_at 655 answer x)]"
  expect "judge_wait first" "the message about the end of the first wait came 61 seconds late" last "[$said,$(came 191 w1),$(line_at 192 answer x)]"
  expect "judge_wait second" "the message about the end of the second wait came 131 seconds late" last "[$said,$first,$(came 761 w2),$(line_at 762 answer x)]"
  expect "judge_wait second" "the agent got 2 messages about the end of its second wait" last "[$said,$first,$second,$(came 700 w2)]"
  expect "judge_wait second" "UNKNOWN the model did nothing after the message about the end of the second wait" last "[$said,$first,$(came 650 w2)]"
  expect "judge_wait first" "UNKNOWN nobody saw a request of the agent to the model, also after its first wait" requests '{"early":0,"all":0}'
  expect "judge_wait first" "UNKNOWN no other task of the agent was ready in its first wait" ready false
  expect "judge_wait second" "" ready false
  heard='the agent stays idle: it got no message about the end of its second wait'
  same "the control of a wait, and the agent stayed idle" "$(judged_undelivered '' "$heard")" ''
  same "the control of a wait, and nothing was wrong" "$(judged_undelivered '' '')" 'UNKNOWN the message about the end of a wait was dropped, and the judge did not say that the agent stays idle: it found nothing wrong'
  same "the control of a wait, and another fault" "$(judged_undelivered '' 'late')" 'UNKNOWN the message about the end of a wait was dropped, and the judge did not say that the agent stays idle: late'
  same "the control of a wait, and nobody saw it" "$(judged_undelivered '' 'UNKNOWN x')" 'UNKNOWN x'
  same "the control of a wait, and its first wait had a fault" "$(judged_undelivered 'late' "$heard")" late

  sent_again() { sent_at "$1" a | jq -c --argjson launch "$2" '.payload.launch = $launch'; }
  background() { jq -cn --argjson at "$1" --arg option "$2" '{$at, id: "j", kind: "call", text: ({command: "echo long-job; sleep 10000", ($option): true} | tojson)}'; }
  lost() { line_at "$1" message "The program that runs you ended, and was started again."$'\n\n'"These background jobs of yours still ran then. Their results are not known:"$'\n\n'"- $2"; }
  plain="$said,$(line_at 135 message 'A task of X-1 waits for you: T, attempt a, launch 2.'),$(call_at 136 'dispatch task start')"
  shell="$(call_at 141 'dispatch declare-wait --own-job'),$(took 142 w2),$(line_at 143 answer 'I wait for it.')"
  lost="$(lost 210 'long-job (b1)'),$(line_at 211 message 'A task of X-1 waits for you: T, attempt a, launch 3.'),$(call_at 212 'dispatch task start')"
  kills='[{"at":30,"known":[{"attempt":"a","launch":1}]},{"at":200,"known":[{"attempt":"a","launch":1},{"attempt":"a","launch":2}]}]'
  one=killed
  files last "[$plain,$(background 140 run_in_background),$shell,$lost]" published "[$(sent_at 0 a),$(sent_again 133 2),$(sent_again 209 3)]" looked 500 kills "$kills" seen '[132,208]' \
    work "$(waits_in "$(of_wait w1 00:00:11 00:02:10),$(of_wait w2 00:02:22 01:32:22 true)" "$(work_with "$(task a '' 3)")")"
  expect "judge_killed plain" ""
  expect "judge_killed job" ""
  expect "judge_killed job" "" last "[$plain,$(background 140 async),$(result_at 140 x | jq -c '.text = null'),$shell,$lost]"
  expect "judge_killed plain" "Dispatch did not take the wait: refused (409)" work "$(work_with "$(task a '')")" last "[$declaring,$(result_at 11 'dispatch declare-wait: refused (409)')]"
  expect "judge_killed plain" "UNKNOWN the agent declared no wait" work "$(work_with "$(task a '')")"
  expect "judge_killed job" "UNKNOWN the agent declared no wait for its own job" work "$(waits_in "$(of_wait w1 00:00:11 00:02:10)" "$(work_with "$(task a '' 3)")")"
  expect "judge_killed plain" "UNKNOWN the first wait of the agent is one for its own job" work "$(waits_in "$(of_wait w1 00:00:11 00:02:10 true)" "$(work_with "$(task a '' 3)")")"
  expect "judge_killed job" "UNKNOWN the agent did not start long-job as a background job of its shell tool" last "[$plain,$(call_at 140 'echo long-job; sleep 10000'),$shell,$lost]"
  expect "judge_killed job" "UNKNOWN the agent did not start long-job as a background job of its shell tool" last "[$plain,$(background 140 run_in_background | jq -c '.text |= sub("sleep"; "echo")'),$shell,$lost]"
  expect "judge_killed plain" "UNKNOWN the agent program ended only 59 seconds before the end of its wait" kills "$(jq -c '.[0].at = 71' <<<"$kills")"
  expect "judge_killed job" "UNKNOWN the agent program ended only 1799 seconds before the end of its wait" kills "$(jq -c '.[1].at = 3743' <<<"$kills")"
  expect "judge_killed plain" "the agent worked again 30 seconds before the end of its wait" last "[$said,$(call_at 100 date)]"
  expect "judge_killed plain" "the next launch came 10 seconds before the end of the wait" seen '[120,208]'
  expect "judge_killed plain" "the next launch came 10 seconds before the end of the wait" published "[$(sent_at 0 a),$(sent_again 120 2)]"
  expect "judge_killed plain" "UNKNOWN nobody watched the work for long enough" work "$(waits_in "$(of_wait w1 00:00:11 00:02:10)" "$(work_with "$(task a '')")")" looked 309 published '[]' seen '[null,null]'
  expect "judge_killed plain" "the work got no launch in the 180 seconds after the end of the wait" work "$(waits_in "$(of_wait w1 00:00:11 00:02:10)" "$(work_with "$(task a '')")")" looked 310 published '[]' seen '[null,null]'
  expect "judge_killed job" "the work got no launch in the 300 seconds after the end of the agent that waited for its own job" seen '[132,null]' \
    work "$(waits_in "$(of_wait w1 00:00:11 00:02:10),$(of_wait w2 00:02:22 01:32:22 true)" "$(work_with "$(task a '' 2)")")"
  expect "judge_killed job" "UNKNOWN nobody saw when the next launch began" published "[$(sent_at 0 a),$(sent_again 133 2)]" seen '[132,null]'
  expect "judge_killed job" "" published "[$(sent_at 0 a),$(sent_again 133 2)]"
  expect "judge_killed plain" "the next launch came 181 seconds after the end of the wait" seen '[null,208]' published "[$(sent_again 311 2)]"
  expect "judge_killed plain" "" seen '[null,208]'
  expect "judge_killed job" "the next launch came 181 seconds after the end of the agent that waited for its own job" seen '[132,null]' published "[$(sent_again 381 3)]"
  expect "judge_killed job" "UNKNOWN the agent had no turn after its second start" last "[$plain,$(background 140 async),$shell,$(lost 210 long-job)]"
  expect "judge_killed job" "the first prompt after the end of the agent does not speak of its background job: A task of X-1 waits for you: T, attempt a, launch 3." last "[$plain,$(background 140 async),$shell,$(line_at 211 message 'A task of X-1 waits for you: T, attempt a, launch 3.'),$(call_at 212 x),$(lost 220 long-job)]"
  expect "judge_killed job" "the first prompt after the end of the agent does not speak of its background job: there is none" last "[$plain,$(background 140 async),$shell,$(line_at 205 message '<task-notification>These background jobs of yours still ran then: long-job'),$(call_at 212 x)]"
  expect "judge_killed job" "the first prompt after the end of the agent speaks of background jobs, and does not name long-job" last "[$plain,$(background 140 async),$shell,$(lost 210 'another (b1)'),$(call_at 212 x)]"

  asked() { line_at "$1" message 'Your turn ended, and your task `T` of X-1 is still open: there is no report of it.'; }
  again() { printf '%s,%s,%s' "$(call_at "$1" 'dispatch declare-wait --waiting-on x')" "$(took "$(($1 + 1))" "$2")" "$(line_at "$(($1 + 2))" answer 'I wait.')"; }
  told() { jq -cn --argjson at "$1" --arg to "$2" --arg reason "$3" '{$at, $to, key: "k", status: 200, text: $reason, payload: {reason: $reason}}'; }
  first="$(line_at 100 message 'Say hello. first-mark-1'),$(line_at 105 answer 'Hello.')"
  second="$(line_at 200 message 'Say hello. second-mark-1'),$(line_at 205 answer 'Hello.')"
  asks="$(asked 107),$(again 110 w2)"
  lost="$(asked 207),$(again 210 w3)"
  job="$(of_wait w1 00:00:11 03:00:10),$(of_wait w2 00:01:51 03:01:50),$(of_wait w3 00:03:31 03:03:30)"
  one=answers
  files last "[$said,$first,$asks,$second,$lost]" looked 600 published "[$(told 50 notifications.role.legion-acme-x-1-architect 'The launch waits'),$(told 150 notifications.role.legion-acme-x-1-tester 'no'),$(sent_at 0 a)]" \
    work "$(waits_in "$job" "$(work_with "$(task a '')")")"
  expect "judge_answers mark-1 X-1" ""
  expect "judge_answers mark-1 X-1" "Dispatch did not take the wait: refused (409)" work "$(work_with "$(task a '')")" last "[$declaring,$(result_at 11 'dispatch declare-wait: refused (409)')]"
  expect "judge_answers mark-1 X-1" "the architect got a message: The implementer of X-1 stopped work" published "[$(told 300 notifications.role.legion-acme-x-1-architect 'The implementer of X-1 stopped work')]"
  expect "judge_answers mark-1 X-1" "UNKNOWN the agent declared no wait before the first message" work "$(work_with "$(task a '')")"
  expect "judge_answers mark-1 X-1" "UNKNOWN the agent declared no wait before the first message" last "[$first]"
  expect "judge_answers mark-1 X-1" "UNKNOWN the first message is not in the conversation" last "[$said]"
  expect "judge_answers mark-1 X-1" "UNKNOWN the second message is not in the conversation" last "[$said,$first,$asks]"
  expect "judge_answers mark-1 X-1" "UNKNOWN the agent declared its wait only after the first message" last "[$first,$said,$asks,$second,$lost]"
  expect "judge_answers mark-1 X-1" "UNKNOWN the turn of the first message has no end" last "[$said,$(line_at 100 message 'Say hello. first-mark-1'),$(call_at 101 date)]"
  expect "judge_answers mark-1 X-1" "UNKNOWN the agent declared its wait again in the turn of the first message" last "[$said,$(line_at 100 message 'Say hello. first-mark-1'),$(again 110 w2),$second,$lost]"
  expect "judge_answers mark-1 X-1" "UNKNOWN nobody watched the agent for long enough after the first message" last "[$said,$first]" looked 164
  expect "judge_answers mark-1 X-1" "nobody asked the agent, which answered the first message and declared no new wait" last "[$said,$first]" looked 165
  expect "judge_answers mark-1 X-1" "nobody asked the agent, which answered the second message and declared no new wait" last "[$said,$first,$asks,$second]"
  expect "judge_answers mark-1 X-1" "UNKNOWN the agent was asked after the first message, and its turn before that has no end" last "[$said,$first,$(line_at 106 message '<system-reminder>x'),$asks,$second,$lost]"
  expect "judge_answers mark-1 X-1" "the agent was asked 6 seconds after its answer to the first message" last "[$said,$first,$(asked 111),$(again 112 w2),$second,$lost]"
  expect "judge_answers mark-1 X-1" "the agent was asked 2 times after the first message" last "[$said,$first,$(asked 107),$(line_at 108 answer x),$asks,$second,$lost]"
  expect "judge_answers mark-1 X-1" "the agent was asked 2 times after the first message" last "$(talked "$said,$first,$(by_plugin 106),$asks,$second,$lost")"
  expect "judge_answers mark-1 X-1" "the plugin in Oh My Pi asked the agent after the first message, and the launcher did not" last "$(talked "$said,$first,$(by_plugin 106),$(again 110 w2),$second,$lost")"
  expect "judge_answers mark-1 X-1" "the agent was asked before the first message, and its wait stood" last "$(talked "$said,$(by_plugin 13),$(line_at 14 answer x),$first,$asks,$second,$lost")"
  expect "judge_answers mark-1 X-1" "the agent was asked before the second message, and its wait stood" last "[$said,$first,$asks,$(asked 150),$(line_at 151 answer x),$second,$lost]"
  expect "judge_answers mark-1 X-1" "the agent was asked again after it had declared its third wait" last "$(talked "$said,$first,$asks,$second,$lost,$(by_plugin 213),$(line_at 214 answer x)")"
  expect "judge_answers mark-1 X-1" "Dispatch did not take the wait after the second message: refused (409)" last "[$said,$first,$asks,$second,$(asked 207),$(result_at 211 'dispatch declare-wait: refused (409)'),$(line_at 212 answer x)]"
  expect "judge_answers mark-1 X-1" "UNKNOWN the agent was asked after the second message, and declared no wait" last "[$said,$first,$asks,$second,$(asked 207),$(line_at 212 answer x)]"
  expect "judge_answers mark-1 X-1" "UNKNOWN the turn in which the agent declared its wait after the second message has no end" last "[$said,$first,$asks,$second,$(asked 207),$(took 211 w3)]"
  expect "judge_answers mark-1 X-1" "the agent was asked again after it had declared its third wait" last "[$said,$first,$asks,$second,$lost,$(asked 300),$(line_at 301 answer x)]"
}

looked_now() { local now; now=$(date +%s) && gathered && echo "$now" >"$dir/looked.json"; }
at_rest() { jq -e --argjson now "$(date +%s)" '.[-1] | .kind == "answer" and $now - .at >= 5' "$dir/last.json" >/dev/null; }
declared() { looked_now && wrong=$("$@") && [[ $wrong != *'declared no '* && $wrong != *' has no end' ]] && at_rest; }
first_wait() { looked_now && wrong=$(judge_answers "$dir" "$mark" "$issue") && [[ $wrong = *'the first message is not in the conversation' ]] && at_rest; }
waits_again() { looked_now && wrong=$(judge_answers "$dir" "$mark" "$issue") && [[ $wrong != *"$1 message"* ]] && at_rest; }
wait_now() {
  jq -en --slurpfile last "$dir/last.json" --slurpfile work "$dir/work.json" --argjson want "$1" "$acts$of_waits"'
    $waits[$want] | values | {id, task: .task_key, wake: (.wake_at | time | floor)}' >"$dir/wait.json" || unknown "nobody can read a wait of the agent"
}
counted() {
  local all
  [ -z "$no_model" ] || return 0
  all=$(staging met "$issue" | jq -er '.[] | select(.door == "model").requests') || return 1
  jq --argjson all "$all" --argjson early "$([ "$(date +%s)" -lt "$1" ] && echo true || echo false)" '{early: (if $early then $all else .early end), $all}' "$dir/requests.json" >"$dir/requests-now.json" &&
    mv "$dir/requests-now.json" "$dir/requests.json"
}
heard() {
  [ "$2" = second ] || counted "$1" || return 1
  looked_now && wrong=$(judge_wait "$dir" "$2") && [[ $wrong != *'it got no message about the end of its'* && $wrong != UNKNOWN*'for long enough'* && $wrong != *'the model did nothing'* && $wrong != *'nobody saw a request'* ]]
}
count_requests() {
  faulty=yes
  if staging on "$issue" model count --from pod --body "$(jq -r .id "$dir/wait.json")" 2>"$dir/count.txt"; then
    echo '{"early":0,"all":0}' >"$dir/requests.json"
  else
    grep -q 'no door model' "$dir/count.txt" || unknown "the requests to the model are not counted: $(<"$dir/count.txt")"
    no_model=yes
  fi
}
end_count() {
  staging off "$issue" || unknown "the count did not end"
  faulty=''
}

run_wait() {
  local first second wake left gone asked
  no_model=''
  echo null >"$dir/requests.json"
  echo false >"$dir/ready.json"
  echo '{"gone":0,"asked":0,"up":0}' >"$dir/stop.json"
  at_work
  if ! within 900 "the agent waits" declared judge_wait "$dir" first; then end_case "$program $case" "${wrong:-UNKNOWN nobody can read the first wait}"; fi
  wait_now 0
  count_requests
  jq --slurpfile wait "$dir/wait.json" 'any(.tasks[]; .role == "implementer" and .key != $wait[0].task and (.ready or .launch_ready))' "$dir/work.json" >"$dir/ready.json"
  wake=$(jq .wake "$dir/wait.json")
  within 420 "the first wait has ended" heard "$wake" first || true
  first=$(judge_wait "$dir" first) || unknown "the observations cannot be read"
  end_count
  [ -z "$first" ] || end_case "$program $case" "$first"
  if ! within 900 "the agent waits again" declared judge_wait "$dir" second; then end_case "$program $case" "${wrong:-UNKNOWN nobody can read the second wait}"; fi
  wait_now 1
  wake=$(jq .wake "$dir/wait.json")
  left=$((wake - $(date +%s)))
  [ "$left" -le 480 ] || unknown "the second wait of the agent ends only in $left seconds, and its task says 8 minutes"
  if [ "$case" = wait-dropped ]; then
    faulty=yes
    staging on "$issue" envoy late --from daemon --body 'The time of your wait' --times 1 || unknown "the fault did not start"
  fi
  [ "$left" -le 60 ] || sleep $((left - 60))
  stopped=yes
  staging "do" "$issue" daemon stop || unknown "the daemon did not stop"
  gone=$(date +%s)
  [ "$gone" -lt "$wake" ] || unknown "the daemon stopped only after the end of the second wait"
  sleep $((wake + 30 - gone))
  asked=$(date +%s)
  staging "do" "$issue" daemon start || unknown "the daemon did not start"
  stopped=''
  jq -n --argjson gone "$gone" --argjson asked "$asked" --argjson up "$(date +%s)" '{$gone, $asked, $up}' >"$dir/stop.json"
  if [ "$case" = wait-dropped ]; then
    within 600 "the message about the end of the second wait is dropped" met_start || unknown "the daemon sent no message about the end of the second wait"
    sleep 300
  else
    within 420 "the second wait has ended" heard "$wake" second || true
    sleep 60
  fi
  looked_now || unknown "nobody can read what happened"
  { first=$(judge_wait "$dir" first) && second=$(judge_wait "$dir" second); } || unknown "the observations cannot be read"
  if [ "$case" = wait-dropped ]; then
    printf '   the judge said of the second wait: %s\n' "${second:-nothing}"
    end_case "$program $case" "$(judged_undelivered "$first" "$second")"
  fi
  end_case "$program $case" "$(judged_idle "$first" "$second")"
}

end_agent() {
  local at
  at=$(date +%s)
  { jq --slurpfile kills "$dir/kills.json" --argjson at "$at" '$kills[0] + [{$at, known: [.attempts[] | select(.definition.role == "implementer") | .id as $attempt | .launches[] | {attempt: $attempt, launch: .number}]}]' "$dir/work.json" >"$dir/kills-now.json" &&
    mv "$dir/kills-now.json" "$dir/kills.json" && staging "do" "$issue" kill agent >/dev/null; } || unknown "the agent program was not ended"
}
launched_next() {
  looked_now || return 1
  jq --slurpfile seen "$dir/seen.json" --argjson at "$(date +%s)" --argjson want "$1" --slurpfile kills "$dir/kills.json" '
    any(.attempts[]; .definition.role == "implementer" and (.id as $attempt | any(.launches[]; {attempt: $attempt, launch: .number} | IN($kills[0][$want].known[]) | not))) as $new
    | $seen[0] | if $new and .[$want] == null then .[$want] = $at else . end' "$dir/work.json" >"$dir/seen-now.json" && mv "$dir/seen-now.json" "$dir/seen.json" || return 1
  wrong=$(judge_killed "$dir" "$2") && [[ $wrong != UNKNOWN* && $wrong != *'got no launch'* ]]
}
plain_wait() { declared judge_killed "$dir" plain; }
job_wait() { declared judge_killed "$dir" job; }

run_killed() {
  echo '[{"at":0,"known":[]},{"at":0,"known":[]}]' >"$dir/kills.json"
  echo '[null,null]' >"$dir/seen.json"
  at_work
  if ! within 900 "the agent waits" plain_wait; then end_case "$program $case" "${wrong:-UNKNOWN nobody can read the first wait}"; fi
  echo '[]' >"$dir/kills.json"
  end_agent
  within 900 "the work has its next launch after the end of the wait" launched_next 0 plain || true
  wrong=$(judge_killed "$dir" plain) || unknown "the observations cannot be read"
  [ -z "$wrong" ] || end_case "$program $case" "$wrong"
  if ! within 900 "the agent waits for its own job" job_wait; then end_case "$program $case" "${wrong:-UNKNOWN nobody can read the second wait}"; fi
  end_agent
  within 600 "the work has its next launch after the end of the agent" launched_next 1 job || true
  wrong=$(judge_killed "$dir" job) || unknown "the observations cannot be read"
  end_case "$program $case" "$wrong"
}

run_answers() {
  local which
  at_work
  if ! within 900 "the agent waits" first_wait; then end_case "$program $case" "${wrong:-UNKNOWN nobody can read the first wait}"; fi
  for which in first second; do
    staging "do" "$issue" say "Say hello in one short sentence, without any command, and end your turn. $which-$mark" >/dev/null || unknown "the message was not written"
    within 900 "the agent waits again after the $which message" waits_again "$which" || break
  done
  sleep 300
  looked_now || unknown "nobody can read what happened"
  wrong=$(judge_answers "$dir" "$mark" "$issue") || unknown "the observations cannot be read"
  end_case "$program $case" "$wrong"
}
