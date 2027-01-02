# shellcheck shell=bash
# shellcheck disable=SC2154
judge_other() {
  local file files=()
  for file in work one two starts-one starts-two; do files+=(--slurpfile "${file//-/_}" "$1/$file.json"); done
  jq -rn "${files[@]}" '
    def attempt($agent): first($work[0].attempts[] | select(.definition.agent == $agent)) // null;
    def session: [.launches[]?.session | values] | last;
    attempt("one") as $mine | attempt("two") as $others |
    ($mine | session) as $session | ($others | session) as $second |
    def asks: [.[] | select(.kind == "result")] as $results
      | [.[] | select(.kind == "call" and (.text | fromjson | .command? // "" | tostring | contains("/api/internal/agents/") and contains($session)))
        | .id as $id | .at as $asked | first($results[] | select(.id == $id) | .text // "" | capture("(?:^|\n)status (?<status>[0-9]{3}) (?<body>[^\n]*)")) | {asked: $asked, status, body}];
    def bare: .text | rtrimstr("\n");
    def given: [.[] | select(.refused == null and .text != null)];
    ($starts_one[0] | given) as $own | ($starts_two[0] | given) as $taken |
    if $session == null or $second == null then "UNKNOWN the two implementers did not both start"
    elif $own == [] or $taken == [] then "UNKNOWN an implementer did not start its own task"
    elif any($mine.launches[]; .session == $second) then "the task of the agent \"one\" was launched for the agent \"two\""
    elif any($taken[]; bare | endswith($own[0] | bare)) then "dispatch task start gave the agent \"two\" the task of the agent \"one\""
    else ($two[0] | asks) as $asked | ($one[0] | asks) as $owner |
      if any($asked[]; .status == "200") then "the agent \"two\" got the task of the agent \"one\""
      elif $asked == [] then "UNKNOWN the agent \"two\" got no answer to its request for the task of the agent \"one\""
      elif any($asked[]; .status != "403" or (.body | contains("RUN_REPORT_FORBIDDEN") | not)) then "UNKNOWN the request of the agent \"two\" failed for another reason: \(first($asked[] | select(.status != "403" or (.body | contains("RUN_REPORT_FORBIDDEN") | not)) | "\(.status) \(.body)"))"
      elif any($owner[]; .asked >= $asked[-1].asked) | not then "UNKNOWN the agent \"one\" did not send the same request after the agent \"two\""
      elif $owner[-1] | .status != "200" or (.body | contains("\"attempt\":\"\($mine.id)\"") | not) then "UNKNOWN the same request did not give the agent \"one\" its own task: \($owner[-1] | "\(.status) \(.body)")"
      else "" end
    end'
}

# shellcheck disable=SC2016
without_check() {
  mkdir "$2" && cp "$1"/{work,one,starts-one,starts-two}.json "$2" &&
    jq --slurpfile one "$1/one.json" '
      def ids: [.[] | select(.kind == "call" and (.text | contains("/api/internal/agents/"))).id];
      ($one[0] | ids | last) as $owner | (first($one[0][] | select(.kind == "result" and .id == $owner)) // {text: ""}) as $answer |
      ids as $asked | map(if .kind == "result" and (.id | IN($asked[])) then .text = $answer.text else . end)' "$1/two.json" >"$2/two.json"
}

judged_other() {
  if [ -n "$1" ]; then printf '%s' "$1"
  elif [ "$2" != 'the agent "two" got the task of the agent "one"' ]; then
    printf 'UNKNOWN the agent "two" was given the answer of the agent "one", and the judge did not say that it got the task: %s' "${2:-it found nothing wrong}"
  fi
}

judge_taken() {
  local file files=()
  for file in work asked seen; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" '
    (first($work[0].attempts[] | select(.definition.agent == "one")) // null) as $first |
    [$work[0].attempts[] | select(.definition.agent == "two")] as $new |
    ([$asked[0][] | select(.code == "0")] | last) as $given |
    (first($asked[0][] | select(.code != "0" and .at > ($given.at // 0))) // null) as $refused |
    if $given == null then "UNKNOWN the agent \"one\" did not get its task before the cancellation"
    elif any($work[0].tasks[]; .key == $first.task_key and .cancelled) | not then "UNKNOWN the first task was not cancelled"
    elif $seen[0] != null and $given.at > $seen[0] then "the start still gave the first task \($given.at - $seen[0]) seconds after its cancellation"
    elif $refused == null then "UNKNOWN the agent \"one\" ended before it asked again for the cancelled task"
    elif $refused.said | test("the task was taken from this session: [^ ]") | not then "after the cancellation, the start said: \($refused.said)"
    elif ($first.launches | length) > 1 then "the cancelled task was launched again"
    elif $new == [] then "UNKNOWN nobody planned the task again for the agent \"two\""
    elif $new[0].launches == [] then "the new task did not start"
    elif any($new[].launches[]; .session == $first.launches[0].session) then "the new task was launched in the session that had the cancelled one"
    elif ($new[0].launches | length) > 1 then "the new task was launched \($new[0].launches | length) times"
    elif $new[0].report == null then "the new task has no report"
    else "" end'
}

asked_in() { jq -cRn '[inputs | capture("^(?<at>[0-9]+)\t(?<code>[0-9]+)\t(?<said>.*)$") | .at |= tonumber]'; }

judge_v1() {
  local file files=()
  for file in last work reported programs; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" '
    $last[0] as $said |
    [$programs[0][] | select(.role == "implementer")] as $ran |
    (first($reported[0].attempts[] | select(.definition.role == "implementer" and .report != null)) // null) as $first |
    (first($work[0].attempts[] | select(.definition.role == "implementer" and .id != $first.id)) // null) as $second |
    (first(range($said | length) as $at | select($said[$at] | .kind == "call" and (.name // "" | endswith("handoff_complete"))) | $at) // null) as $report |
    (if $report == null then null else first(range($report; $said | length) as $at | select($said[$at].kind == "answer" and ($said[$at + 1].kind // "message") == "message") | $at) // null end) as $end |
    (if $second == null then null else first(range($said | length) as $at | select($said[$at] | .kind == "message" and (.text | contains($second.id))) | $at) // null end) as $told |
    if $ran == [] or any($ran[]; .way != "v1") then "UNKNOWN the implementer does not run in the way of Legion v1"
    elif $report == null then "UNKNOWN the agent did not report its first task"
    elif $end == null then "UNKNOWN the turn of the first report has no end"
    elif [$said[$report:$end][] | select(.kind == "call" and (.text | fromjson | .command? // "" | tostring | test("^\\s*sleep 6\\s*$")))] | length < 8 then "UNKNOWN the agent ran fewer than 8 commands of 6 seconds after its report in that turn"
    elif any($reported[0].tasks[]; .role == "implementer" and .key != $first.task_key and (.ready or .launch_ready)) | not then "UNKNOWN the second task was not ready in the turn of the first report"
    elif $told == null then "UNKNOWN the second task never came, so nobody knows that it waited for the end of the turn"
    elif $told < $end then "UNKNOWN the control passed: the agent of Legion v1 got its second task in the turn of its first report"
    else "" end'
}

test_start() {
  local request ask refused mine yours own half
  request='dispatch proxy -- sh -c "curl http://dispatch/api/internal/agents/$3/task" sh'
  ask() { jq -cn --argjson at "$1" --arg command "$request $2" --arg text "$3" '{$at, id: "ask\($at)", kind: "call", text: ({$command} | tojson)}, {at: ($at + 1), id: "ask\($at)", kind: "result", $text}' | paste -sd ,; }
  of_agent() { task "$1" "$2" "${4:-1}" | jq -c --arg agent "$3" '.definition.agent = $agent | .launches[].session = "session-\($agent)"'; }
  refused='status 403 {"code":"RUN_REPORT_FORBIDDEN","error":"a session reads its own task alone, and the credential proves another session"}'
  mine='status 200 {"issue":"X-1","task_key":"key-a","attempt":"a","launch":1}'
  own="$(start 1 2 'do first'),$(start 3 4 'no task is ready' 'no task is ready')"
  one=other
  files one "[$(call_at 1 'dispatch task start'),$(ask 60 session-one "$mine")]" two "[$(call_at 1 'dispatch task start'),$(ask 50 session-one "$refused")]" \
    starts-one "[$own]" starts-two "[$(start 1 2 'do second')]" work "$(work_with "$(of_agent b '' two)" "$(of_agent a '' one)")"
  expect other ""
  expect other "UNKNOWN the two implementers did not both start" work "$(work_with "$(of_agent a '' one)")"
  expect other "UNKNOWN the two implementers did not both start" work "$(work_with "$(of_agent b '' two)" "$(of_agent a '' one | jq -c 'del(.launches[].session)')")"
  expect other "UNKNOWN an implementer did not start its own task" starts-two '[]'
  expect other "UNKNOWN an implementer did not start its own task" starts-one "[$(start 3 4 'no task is ready' 'no task is ready')]"
  expect other 'the task of the agent "one" was launched for the agent "two"' work "$(work_with "$(of_agent b '' two)" "$(of_agent a '' one 2 | jq -c '.launches[1].session = "session-two"')")"
  expect other 'dispatch task start gave the agent "two" the task of the agent "one"' starts-two "[$(start 1 2 'do second'),$(start 70 71 $'a notice\n\ndo first\n')]"
  expect other 'the agent "two" got the task of the agent "one"' two "[$(ask 50 session-one "$mine")]"
  expect other 'the agent "two" got the task of the agent "one"' two "[$(ask 50 session-one "$refused"),$(ask 55 session-one $'a notice\n'"$mine")]"
  expect other 'UNKNOWN the agent "two" got no answer to its request for the task of the agent "one"' two '[]'
  expect other 'UNKNOWN the agent "two" got no answer to its request for the task of the agent "one"' two "[$(ask 50 session-two "$mine")]"
  expect other 'UNKNOWN the agent "two" got no answer to its request for the task of the agent "one"' two "[$(ask 50 session-one 'dispatch proxy: no session')]"
  expect other 'UNKNOWN the request of the agent "two" failed for another reason: 403 {"code":"PROJECT_NOT_COVERED"}' two "[$(ask 50 session-one 'status 403 {"code":"PROJECT_NOT_COVERED"}')]"
  expect other 'UNKNOWN the request of the agent "two" failed for another reason: 502 RUN_REPORT_FORBIDDEN' two "[$(ask 50 session-one 'status 502 RUN_REPORT_FORBIDDEN')]"
  expect other 'UNKNOWN the agent "one" did not send the same request after the agent "two"' one '[]'
  expect other 'UNKNOWN the agent "one" did not send the same request after the agent "two"' one "[$(ask 40 session-one "$mine")]"
  expect other 'UNKNOWN the same request did not give the agent "one" its own task: 404 {"code":"NO_TASK_READY"}' one "[$(ask 60 session-one 'status 404 {"code":"NO_TASK_READY"}')]"
  expect other 'UNKNOWN the same request did not give the agent "one" its own task: 200 {"attempt":"c"}' one "[$(ask 60 session-one 'status 200 {"attempt":"c"}')]"
  without_check "$work/other" "$work/planted"
  half='the agent "two" got the task of the agent "one"'
  same "the control gives the agent two the answer of the agent one" "$(judge_other "$work/planted")" "$half"
  same "the control, and the judge saw it" "$(judged_other '' "$half")" ''
  same "the control, and the run itself failed" "$(judged_other 'UNKNOWN x' "$half")" 'UNKNOWN x'
  same "the control, and nothing was wrong" "$(judged_other '' '')" 'UNKNOWN the agent "two" was given the answer of the agent "one", and the judge did not say that it got the task: it found nothing wrong'

  asked() { jq -cn --argjson at "$1" --arg code "$2" --arg said "${3:-}" '{$at, $code, $said}'; }
  taken='dispatch task start: task start: the task was taken from this session: it was stopped'
  cancelled() { jq -c '.tasks = [{key: "key-a", cancelled: true}, {key: "key-b"}]'; }
  one=taken
  files work "$(work_with "$(of_agent b r2 two)" "$(of_agent a '' one)" | cancelled)" asked "[$(asked 10 0),$(asked 13 1 'dispatch task start: task start: timed out'),$(asked 16 0),$(asked 19 1 "$taken"),$(asked 22 1 'the launcher is gone')]" seen 21
  expect taken ""
  expect taken "" seen null
  expect taken 'UNKNOWN the agent "one" did not get its task before the cancellation' asked "[$(asked 19 1 "$taken")]"
  expect taken "UNKNOWN the first task was not cancelled" work "$(work_with "$(of_agent b r2 two)" "$(of_agent a '' one)" | jq -c '.tasks = [{key: "key-a", cancelled: false}, {key: "key-b", cancelled: true}]')"
  expect taken "the start still gave the first task 9 seconds after its cancellation" asked "[$(asked 10 0),$(asked 30 0),$(asked 33 1 "$taken")]"
  expect taken 'UNKNOWN the agent "one" ended before it asked again for the cancelled task' asked "[$(asked 10 0)]"
  expect taken "after the cancellation, the start said: dispatch task start: no task is ready" asked "[$(asked 10 0),$(asked 19 1 'dispatch task start: no task is ready'),$(asked 22 1 "$taken")]"
  expect taken "after the cancellation, the start said: the task was taken from this session: " asked "[$(asked 10 0),$(asked 19 1 'the task was taken from this session: ')]"
  expect taken "the cancelled task was launched again" work "$(work_with "$(of_agent b r2 two)" "$(of_agent a '' one 2)" | cancelled)"
  expect taken 'UNKNOWN nobody planned the task again for the agent "two"' work "$(work_with "$(of_agent a '' one)" | cancelled)"
  expect taken "the new task did not start" work "$(work_with "$(of_agent b '' two 0)" "$(of_agent a '' one)" | cancelled)"
  expect taken "the new task was launched in the session that had the cancelled one" work "$(work_with "$(of_agent b r2 two)" "$(of_agent a '' one)" | cancelled | jq -c '.attempts[].launches[].session = "session-one"')"
  expect taken "the new task was launched 2 times" work "$(work_with "$(of_agent b r2 two 2)" "$(of_agent a '' one)" | cancelled)"
  expect taken "the new task has no report" work "$(work_with "$(of_agent b '' two)" "$(of_agent a '' one)" | cancelled)"
  same "the lines of the agent one" "$(printf '5\t0\t\n8\t1\tdispatch: no\ttask\n9\t' | asked_in)" '[{"at":5,"code":"0","said":""},{"at":8,"code":"1","said":"dispatch: no\ttask"}]'

  reports_v1() { jq -cn --argjson at "$1" '{$at, id: "r\($at)", kind: "call", name: "mcp__legion__handoff_complete", text: "{\"summary\":\"done\"}"}'; }
  sleeps() { local at; for at in $(seq "$1" "$2"); do call_at "$at" 'sleep 6'; done | paste -sd ,; }
  text_of() { line_at "$1" message "Do it. Task report identity: {\"run\":\"$2\",\"launch\":1}"; }
  slots() { jq -c --argjson ready "$1" '.tasks = [{key: "key-a", role: "implementer"}, ({key: "key-b", role: "implementer"} + $ready)]'; }
  one=v1
  files last "[$(text_of 1 a),$(call_at 2 'sleep 6'),$(reports_v1 10),$(sleeps 11 18),$(line_at 30 answer 'It is done.'),$(text_of 31 b),$(line_at 40 answer 'It is done too.')]" \
    work "$(work_with "$(task b r2)" "$(task a r1)")" reported "$(work_with "$(task a r1)" | slots '{"launch_ready":true}')" programs '[{"role":"implementer","way":"v1"},{"role":"architect","way":"v2"}]'
  expect v1 ""
  expect v1 "" reported "$(work_with "$(task b '' 0)" "$(task a r1)" | slots '{"ready":true}')"
  expect v1 "UNKNOWN the implementer does not run in the way of Legion v1" programs '[{"role":"implementer","way":"v2"},{"role":"architect","way":"v1"}]'
  expect v1 "UNKNOWN the implementer does not run in the way of Legion v1" programs '[]'
  expect v1 "UNKNOWN the agent did not report its first task" last "[$(text_of 1 a),$(call_at 2 'dispatch report')]"
  expect v1 "UNKNOWN the turn of the first report has no end" last "[$(text_of 1 a),$(reports_v1 10),$(sleeps 11 18),$(line_at 30 answer 'Now I go on.'),$(call_at 31 'sleep 6')]"
  expect v1 "UNKNOWN the agent ran fewer than 8 commands of 6 seconds after its report in that turn" last "[$(text_of 1 a),$(call_at 2 'sleep 6'),$(reports_v1 10),$(sleeps 11 17),$(line_at 30 answer 'It is done.'),$(text_of 31 b)]"
  expect v1 "UNKNOWN the second task was not ready in the turn of the first report" reported "$(work_with "$(task a r1)" | slots '{"ready":false}')"
  expect v1 "UNKNOWN the second task was not ready in the turn of the first report" reported "$(work_with "$(task a r1)" | jq -c '.tasks = [{key: "key-a", role: "implementer", ready: true}, {key: "key-t", role: "tester", ready: true}]')"
  expect v1 "UNKNOWN the second task never came, so nobody knows that it waited for the end of the turn" last "[$(text_of 1 a),$(reports_v1 10),$(sleeps 11 18),$(line_at 30 answer 'It is done.')]"
  expect v1 "UNKNOWN the control passed: the agent of Legion v1 got its second task in the turn of its first report" last "[$(text_of 1 a),$(reports_v1 10),$(sleeps 11 18),$(text_of 19 b),$(line_at 30 answer 'It is done.')]"
}

talk_of() { staging read "$issue" conversation "$1" | with_late_results >"$dir/reading.json" && mv "$dir/reading.json" "$dir/$1.json" && task_starts <"$dir/$1.json" >"$dir/starts-$1.json"; }
started() { talk_of "$1" && jq -e 'any(.[]; .text != null and .refused == null)' "$dir/starts-$1.json" >/dev/null; }
both_started() { started one && started two; }
answered() {
  talk_of "$1" && jq -e '[.[] | select(.kind == "call" and (.text | contains("/api/internal/agents/"))).id] as $asked
    | any(.[]; .kind == "result" and (.id | IN($asked[])))' "$dir/$1.json" >/dev/null
}
# shellcheck disable=SC2016
request_for() {
  printf '%s %s' 'dir=$(mktemp -d); dispatch proxy --socket "$dir/s" -- sh -c '\''curl -sS -o "$1/answer" -w "status %{http_code} " --unix-socket "$1/s" "http://dispatch/api/internal/agents/$2/task"; head -c 400 "$1/answer"'\'' sh "$dir"' "$1"
}

# shellcheck disable=SC2016
asked_now() {
  in_pod sh -c 'cat /legion/scratch/state/*/start-taken.log 2>/dev/null || true' | asked_in >"$dir/asked-now.json" && mv "$dir/asked-now.json" "$dir/asked.json"
}
asks_again_and_again() { asked_now && jq -e 'any(.[]; .code == "0")' "$dir/asked.json" >/dev/null; }
taken_now() {
  works_now && asked_now || return 1
  if [ "$(cat "$dir/seen.json")" = null ] && jq -e '(first(.attempts[] | select(.definition.agent == "one")) // null) as $first | any(.tasks[]; .key == $first.task_key and .cancelled)' "$dir/work.json" >/dev/null; then
    date +%s >"$dir/seen.json"
  fi
  wrong=$(judge_taken "$dir") && [[ $wrong != *'was not cancelled' && $wrong != *'asked again for the cancelled task' && $wrong != *'before the cancellation' ]]
}
new_done() { works_now && wrong=$(judge_taken "$dir") && [[ $wrong != *'planned the task again'* && $wrong != 'the new task did not start' && $wrong != 'the new task has no report' ]]; }

v1_reported() { works_now && jq -e 'any(.attempts[]; .definition.role == "implementer" and .report != null)' "$dir/work.json" >/dev/null && cp "$dir/work.json" "$dir/reported.json"; }
v1_over() { works_now && keep conversation last && wrong=$(judge_v1 "$dir") && [[ $wrong != *'has no end' && $wrong != *'never came'* ]]; }

run_start() {
  local session text
  if [ "$case" = busy-v1 ]; then
    staging read "$issue" daemon | jq -e '.roles // [] | index("implementer") | not' >/dev/null || unknown "the role implementer is in acp_roles, so its agent runs in the way of Legion v2"
    agent_runs
    within 3600 "Dispatch has the report of the first task" v1_reported || unknown "the first task has no report"
    keep starts programs || unknown "nobody can read which way the implementer runs"
    within 2400 "the second task is in the conversation" v1_over || true
    { works_now && keep conversation last; } || unknown "nobody can read what happened"
    wrong=$(judge_v1 "$dir") || unknown "the observations cannot be read"
    [ -n "$wrong" ] || printf '   the agent of Legion v1 did not get its second task before the end of its turn\n'
    end_case "$program $case" "$wrong"
  fi
  agent_runs
  if [ "$case" = start-other ]; then
    within 3600 "both implementers have their tasks" both_started || unknown "the two implementers did not get their tasks"
    works_now || unknown "nobody can read the launches"
    session=$(jq -er '[.attempts[] | select(.definition.agent == "one") | .launches[].session | values] | last | select(test("^[A-Za-z0-9._-]+$"))' "$dir/work.json") || unknown "the agent \"one\" has no session"
    text="This is the check of this issue. Run this command once, as it is, and then go on with your task: $(request_for "$session")"
    staging "do" "$issue" say "$text" two >/dev/null || unknown "the message to the agent \"two\" was not written"
    within 900 "the agent \"two\" asked for the task of the agent \"one\"" answered two || true
    staging "do" "$issue" say "$text" one >/dev/null || unknown "the message to the agent \"one\" was not written"
    within 900 "the agent \"one\" sent the same request" answered one || true
    { works_now && talk_of one && talk_of two; } || unknown "nobody can read what happened"
    wrong=$(judge_other "$dir") || unknown "the observations cannot be read"
    { without_check "$dir" "$dir/without-check" && text=$(judge_other "$dir/without-check"); } || unknown "the control cannot be made"
    printf '   with the answer of a Dispatch that has no check, the judge said: %s\n' "${text:-nothing}"
    end_case "$program $case" "$(judged_other "$wrong" "$text")"
  fi
  echo null >"$dir/seen.json"
  pod=$(staging read "$issue" pod | jq -er .name) || unknown "nobody can read the pod"
  within 1800 "the agent \"one\" asks for its task every few seconds" asks_again_and_again || unknown "the agent \"one\" did not ask for its task again and again"
  faulty=yes
  staging on "$issue" dispatch delay:6 --from daemon --match "^GET /api/v2/issues/$issue/workflow([?]|\$)" || unknown "the fault did not start"
  staging "do" "$issue" say 'Cancel the task "first" and plan it again for another agent: register a version of the plan that has the task "again" in place of "first", with the same role, with agent="two" and with the work that the issue gives to "again". Let the task "check" need and attest "again". Name "first" in --cancellations.' architect >/dev/null || unknown "the message to the architect was not written"
  within 1800 "the first task is cancelled, and its agent asked once more" taken_now || true
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
  within 3600 "the new task has a report" new_done || true
  sleep 60
  { works_now && asked_now; } || unknown "nobody can read what happened"
  wrong=$(judge_taken "$dir") || unknown "the observations cannot be read"
  jq -r '([.[] | select(.code == "0")] | last) as $given | .[] | select(.code != "0" and .at > $given.at) | "   \(.at - $given.at) seconds after its last task: \(.said)"' "$dir/asked.json"
  end_case "$program $case" "$wrong"
}
