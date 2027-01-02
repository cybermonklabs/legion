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

# works_now leaves out the implementer of a default plan that was replaced.
of_plan='def of_plan: .definition.role == "implementer";'

# faults_of CASE: the faults that the case plants in the files of its own run.
faults_of() {
  case $1 in
    lost-sent) echo lost-sent lost-sent-text ;;
    lost-both) echo lost-both lost-both-other lost-both-lost ;;
    lost-job) echo lost-job lost-job-turn lost-job-news ;;
    *) echo "$1" ;;
  esac
}

# plant FAULT DIR NEW: writes what a run of a faulty product would have given into NEW, and prints the sentence that the
# judge must say about it.
# shellcheck disable=SC2016
plant() {
  mkdir "$3" && cp "$2"/*.json "$3" || return 1
  case $1 in
    start-other)
      jq --slurpfile one "$2/one.json" '
        def ids: [.[] | select(.kind == "call" and (.text | contains("/api/internal/agents/"))).id];
        ($one[0] | ids | last) as $owner | (first($one[0][] | select(.kind == "result" and .id == $owner)) // {text: ""}) as $answer |
        ids as $asked | map(if .kind == "result" and (.id | IN($asked[])) then .text = $answer.text else . end)' "$2/two.json" >"$3/two.json" &&
        printf 'the agent "two" got the task of the agent "one"'
      ;;
    start-taken)
      jq '. + [{at: (map(.at) | max + 30), code: "0", said: ""}]' "$2/asked.json" >"$3/asked.json" &&
        printf 'the start still gave the first task after its cancellation'
      ;;
    lost-sent)
      jq --slurpfile work "$2/work.json" "$of_plan"'
        first($work[0].attempts[] | select(of_plan)).id as $task |
        ([range(length) as $at | select(.[$at].payload | .kind? == "task-waiting" and .attempt == $task) | $at] | last) as $again |
        .[$again].key += "/again"' "$2/published.json" >"$3/published.json" &&
        printf 'the launch was announced with 2 messages'
      ;;
    lost-sent-text)
      jq --slurpfile starts "$2/starts.json" '(first($starts[0][] | select(.task != null)).text) as $task |
        (first(.[] | select(.kind == "message")) | .text = $task) as $other | . + [$other]' "$2/last.json" >"$3/last.json" &&
        printf 'a message to the agent has the text of the task'
      ;;
    lost-daemon)
      jq --slurpfile stop "$2/stop.json" 'map(select(.at < $stop[0].end))' "$2/published.json" >"$3/published.json" &&
        printf 'the daemon that started again sent no message about the launch'
      ;;
    lost-both)
      jq --arg mark "$mark" 'map(select(.kind != "message" or (.text | contains($mark) | not)))' "$2/last.json" >"$3/last.json" &&
        printf 'the message is not in the conversation'
      ;;
    lost-both-other)
      jq --slurpfile killed "$2/killed.json" 'map(if .task != null and .asked >= $killed[0].at then .task = "another task" else . end)' "$2/starts.json" >"$3/starts.json" &&
        printf 'after the kill, the start gave the agent: another task'
      ;;
    lost-both-lost)
      jq '.attempts[].report = null' "$2/work.json" >"$3/work.json" && printf 'the task has no report'
      ;;
    lost-job-turn)
      jq "$job_news"' .[:first(range(length) as $at | select(.[$at] | of_job) | $at) // 0]' "$2/before.json" >"$3/before.json" &&
        printf 'the agent got no turn when its background job ended'
      ;;
    lost-job-news)
      jq "$job_news"' .[:first(range(length) as $at | select(.[$at] | goes_on) | $at)]' "$2/conversation.json" >"$3/conversation.json" &&
        printf 'the message that tells the agent to go on is not in the conversation'
      ;;
    lost-job)
      jq '.attempts[].launches[].ended_at = "2027-01-02T00:00:00Z"' "$2/during.json" >"$3/during.json" &&
        printf 'the turn that the background job started ended the launch of the task'
      ;;
    lost-model)
      jq '.attempts[].report = null' "$2/work.json" >"$3/work.json" && printf 'the task has no report'
      ;;
    lost-retro)
      jq '(.attempts[] | select(.definition.role == "retro")).report = null' "$2/work.json" >"$3/work.json" &&
        printf 'the retrospective has no report'
      ;;
  esac
}

# judged_planted WRONG SAID WANT
judged_planted() {
  if [ -n "$1" ]; then printf '%s' "$1"
  elif [ "$2" != "$3" ]; then printf 'UNKNOWN the judge was given a faulty run, and it said "%s" in place of "%s"' "$2" "$3"
  fi
}

judge_taken() {
  local file files=()
  for file in work asked cut; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" '
    (first($work[0].attempts[] | select(.definition.agent == "one")) // null) as $first |
    [$work[0].attempts[] | select(.definition.agent == "two")] as $new |
    (first($work[0].tasks[] | select(.key == $first.task_key and .cancelled)) // null) as $gone |
    $cut[0].at as $cut |
    ([$asked[0][] | select(.code == "0")] | last) as $given |
    (first($asked[0][] | select(.code != "0" and (.code | tonumber) < 128 and .at > ($given.at // 0))) // null) as $refused |
    if $given == null or $asked[0][0].at >= ($cut // infinite) then "UNKNOWN the agent \"one\" did not get its task before the cancellation"
    elif $gone == null then "UNKNOWN the first task was not cancelled"
    elif $cut == null then "UNKNOWN nobody saw the request that cancelled the first task"
    elif $given.at > $cut + 1 then "the start still gave the first task after its cancellation"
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

judge_sent() {
  local file files=()
  for file in last work published met stop starts; do files+=(--slurpfile "$file" "$2/$file.json"); done
  jq -rn --arg case "$1" "${files[@]}" "$of_plan"'
    ($case == "lost-daemon") as $stopped |
    [$work[0].attempts[] | select(of_plan)] as $attempts | ($attempts[0] // null) as $task |
    [$published[0][] | select(.payload.kind? == "task-waiting" and .payload.attempt == $task.id and .payload.launch == 1)] as $sent |
    def taken: .status != null and .status < 300;
    [$sent[] | select(taken)] as $took |
    (first(range($sent | length) as $at | select($sent[$at] | taken) | $at) // null) as $lost |
    [$last[0][] | select(.kind == "message" and (.text | contains("attempt \($task.id), launch 1.")))] as $read |
    (first($starts[0][] | select(.task != null)).text // null) as $text |
    def bare: [.[].key | sub("/reached/[0-9]+$"; "")] | unique;
    if ($met[0][0].requests // 0) == 0 or $task == null then "UNKNOWN the fault met no message about a task"
    elif any($sent[]; .key == "") then "UNKNOWN a message has no key"
    elif $stopped and ($sent == [] or $sent[0].at >= $stop[0].start) then "UNKNOWN the daemon had not tried to send the message when it stopped"
    elif $stopped and any($took[]; .at < $stop[0].start) then "UNKNOWN the message went out before the daemon stopped"
    elif $stopped and $took == [] then "the daemon that started again sent no message about the launch"
    elif $took == [] then "UNKNOWN Envoy took no message about the task"
    elif ($stopped | not) and $met[0][0].requests <= $lost then "UNKNOWN the answer of Envoy to the first message that it took was not lost"
    elif ($stopped | not) and ($took | length) < 2 then "the daemon did not send the message again after its answer was lost"
    elif ($sent | bare | length) > 1 then "the launch was announced with \($sent | bare | length) messages"
    elif $text != null and any($sent[], ($last[0][] | select(.kind == "message")); (.text // "") as $said | any($text | split("\n")[] | select(length > 30); . as $line | $said | contains($line))) then "a message to the agent has the text of the task"
    elif $read == [] then "the message is not in the conversation"
    elif ($read | length) > 1 then "the message is \($read | length) times in the conversation"
    elif ($attempts | length) > 1 then "the task got \($attempts | length) attempts"
    elif ($task.launches | length) > 1 then "the task was launched \($task.launches | length) times"
    elif $task.report == null then "the task has no report"
    elif $text == null then "UNKNOWN nobody saw the text of the task"
    elif ($stopped | not) and ($took | group_by(.key) | all(length == 1)) then "UNKNOWN Envoy took no message twice with the same key"
    else "" end'
}

# reached_in DIR: says how often Envoy took the message about the launch under one more key. The daemon sends it so when
# Envoy reports that messages reach the session again and the task was not started yet.
reached_in() {
  jq -rn --slurpfile work "$1/work.json" --slurpfile published "$1/published.json" "$of_plan"'
    (first($work[0].attempts[] | select(of_plan)) // null) as $task |
    [$published[0][] | select(.payload.kind? == "task-waiting" and .payload.attempt == $task.id and .status != null and .status < 300 and (.key | test("/reached/[0-9]+$")))] |
    select(. != []) | "   messages reached the session again, so Envoy took \(length) more about the launch: \(map(.key) | join(", "))"'
}

judge_both() {
  local wrong file files=()
  wrong=$(judge_message killed-before "$1" "$2") || return 1
  [ -z "$wrong" ] || { printf '%s\n' "$wrong"; return; }
  for file in work starts killed; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" "$of_plan"'
    [$work[0].attempts[] | select(of_plan)] as $attempts |
    [$starts[0][] | select(.task != null and .asked >= $killed[0].at)] as $again |
    if any($again[]; .task != $attempts[0].task_key) then "after the kill, the start gave the agent: \(first($again[].task | select(. != $attempts[0].task_key)))"
    elif $attempts == [] or any($attempts[]; .report == null) then "the task has no report"
    elif $again == [] then "UNKNOWN the agent reported its task without a new start of it after the kill"
    elif ($attempts | length) > 1 then "the task got \($attempts | length) attempts"
    elif ($attempts[0].launches | length) > 2 then "the task was launched \($attempts[0].launches | length) times"
    else "" end'
}

job_news='def of_job: .kind == "message" and (.name == "async-result" or (.text | test("<task-notification>|^Background job ")));
  def goes_on: .kind == "message" and (.text | contains("Go on with your task now"));'
judge_job() {
  local file files=()
  for file in conversation before during work; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" "$of_plan$job_news"'
    def heard: [.[] | select(.name != "developer")];
    ($conversation[0] | heard) as $said | ($before[0] | heard | length) as $early |
    def implementer: [.attempts[] | select(of_plan)];
    def end_of($from): first(range($from; $said | length) as $at | select($said[$at].kind == "answer" and ($said[$at + 1].kind // "message") == "message") | $at) // null;
    def calls($words): .kind == "call" and (.text | fromjson | .command? // "" | tostring | test($words));
    def reports: any(.[]; calls("\\bdispatch report\\b"));
    (first($said[] | select(calls("^\\s*sleep 60; echo the job has ended"))).at // null) as $started |
    (first(range($said | length) as $at | select($said[$at] | calls("\\bdispatch declare-wait\\b")) | $at) // null) as $wait |
    (if $wait == null then null else end_of($wait) end) as $first |
    (if $first == null or $first + 1 >= $early then null else $first + 1 end) as $woke |
    (if $woke == null then null else end_of($woke) end) as $end |
    (first(range($end // ($said | length); $said | length) as $at | select($said[$at] | goes_on) | $at) // null) as $told |
    ($during[0] | implementer) as $then | ($work[0] | implementer) as $now |
    if $wait == null then "UNKNOWN the agent declared no wait for its background job"
    elif $woke == null and ($started == null or $first == null or $said[$first].at >= $started + 60) then "UNKNOWN nobody saw the first turn end before the background job"
    elif $woke == null then "the agent got no turn when its background job ended"
    elif $said[$woke] | of_job | not then "UNKNOWN something else than the background job started the next turn: \($said[$woke].text[:200])"
    elif $end == null then "UNKNOWN the turn that the background job started has no end"
    elif $said[$woke:$end] | reports then "UNKNOWN the agent reported its task in the turn that the background job started"
    elif $told == null then "the message that tells the agent to go on is not in the conversation"
    elif $said[$end:$told] | reports then "UNKNOWN the agent reported its task before the message that tells it to go on"
    elif any($then[]; .report != null or any(.launches[]; .ended_at != null)) then "the turn that the background job started ended the launch of the task"
    elif $said[$told - 1].kind != "answer" then "UNKNOWN the agent was at work when the message came that tells it to go on"
    elif any($now[]; (.launches | length) > 1) then "the task was launched \($now[0].launches | length) times"
    elif $now == [] or any($now[]; .report == null) then "the task has no report"
    elif $said[$told:end_of($told)] | reports | not then "UNKNOWN the agent did not report its task in the turn of the message that tells it to go on"
    else "" end'
}

judge_model() {
  local file files=()
  for file in last work met; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" "$of_plan"'
    [$work[0].attempts[] | select(of_plan)] as $attempts |
    if ($met[0][0].requests // 0) == 0 then "UNKNOWN the fault met no request to the model"
    elif $attempts == [] or any($attempts[]; .report == null) then "the task has no report"
    elif any($last[0][]; .kind == "message" and (.text | startswith("A turn of yours failed with an error of the model"))) | not then "UNKNOWN no turn of the implementer failed"
    elif any($attempts[]; (.launches | length) > 1) then "the task was launched \([$attempts[].launches | length] | max) times"
    else "" end'
}

judge_retro() {
  jq -r '
    [.attempts[] | select(.definition.role == "retro")] as $retros |
    (first(.. | objects | select(has("waiting_on") and .current == true and .attempt == $retros[0].id)) // null) as $waits |
    if any(.pull_requests[]?; .state == "merged") | not then "UNKNOWN the pull request was not merged"
    elif $retros == [] or any($retros[]; .launches == []) then "the retrospective did not start"
    elif any($retros[]; (.launches | length) > 1) then "the retrospective was launched \([$retros[].launches | length] | max) times"
    elif ($retros | length) > 1 then "the retrospective got \($retros | length) attempts"
    elif $retros[0].report == null and $waits != null then "UNKNOWN the retrospective has no report yet, because it waits for: \($waits.waiting_on)"
    elif $retros[0].report == null then "the retrospective has no report"
    else "" end' "$1/work.json"
}

judge_v1() {
  local file files=()
  for file in last work reported programs; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" "$of_plan"'
    $last[0] as $said |
    [$programs[0][] | select(.role == "implementer")] as $ran |
    (first($reported[0].attempts[] | select(of_plan and .report != null)) // null) as $first |
    (first($work[0].attempts[] | select(of_plan and .id != $first.id)) // null) as $second |
    (first(range($said | length) as $at | select($said[$at] | .kind == "call" and (.name // "" | test("^(mcp__legion__)?legion$")) and (.text | fromjson | .op? == "handoff_complete")) | $at) // null) as $report |
    (if $report == null then null else first(range($report; $said | length) as $at | select($said[$at].kind == "answer" and ($said[$at + 1].kind // "message") == "message") | $at) // null end) as $end |
    (if $second == null then null else first(range($said | length) as $at | select($said[$at] | .kind == "message" and (.text | contains($second.id))) | $at) // null end) as $told |
    if $ran == [] or any($ran[]; .way != "v1") then "UNKNOWN the implementer does not run in the way of Legion v1"
    elif $report == null then "UNKNOWN the agent did not report its first task"
    elif $end == null then "UNKNOWN the turn of the first report has no end"
    elif [$said[$report:$end][] | select(.kind == "call" and (.text | fromjson | .command? // "" | tostring | test("^\\s*sleep 6\\s*(#.*)?$")))] | length < 8 then "UNKNOWN the agent ran fewer than 8 commands of 6 seconds after its report in that turn"
    elif any($reported[0].tasks[]; .role == "implementer" and .key != $first.task_key and (.ready or .launch_ready)) | not then "UNKNOWN the second task was not ready in the turn of the first report"
    elif $told == null then "UNKNOWN the second task never came, so nobody knows that it waited for the end of the turn"
    elif $told < $end then "UNKNOWN the control passed: the agent of Legion v1 got its second task in the turn of its first report"
    else "" end'
}

test_start() {
  # controls CASE JUDGE...: what the judge says of "$work/planted", where each fault of the case is planted in turn.
  controls() {
    local faults fault want
    faults=$(faults_of "$1")
    shift
    for fault in $faults; do
      want=$(mark=mark-1 && plant "$fault" "$work/$one" "$work/planted")
      same "the control $fault" "$("$@")" "$want"
      rm -r "$work/planted"
    done
  }
  local request refused mine own want taken of_a of_both again read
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
  want=$(plant start-other "$work/other" "$work/planted-other")
  same "the control of start-other" "$(judge_other "$work/planted-other")" "$want"
  same "a control that the judge saw" "$(judged_planted '' "$want" "$want")" ''
  same "a control of a run that failed" "$(judged_planted 'UNKNOWN x' "$want" "$want")" 'UNKNOWN x'
  same "a control that the judge did not see" "$(judged_planted '' '' want)" 'UNKNOWN the judge was given a faulty run, and it said "" in place of "want"'

  asked() { jq -cn --argjson at "$1" --arg code "$2" --arg said "${3:-}" '{$at, $code, $said}'; }
  taken='dispatch task start: task start: the task was taken from this session: it was stopped'
  cancelled() { jq -c '.tasks = [{key: "key-a", cancelled: true, cancellation: {version: 2}}, {key: "key-b"}]'; }
  one=taken
  files work "$(work_with "$(of_agent b r2 two)" "$(of_agent a '' one)" | cancelled)" asked "[$(asked 10 0),$(asked 13 1 'dispatch task start: task start: timed out'),$(asked 16 0),$(asked 19 1 "$taken"),$(asked 22 1 'the launcher is gone')]" cut '{"at":17.2}'
  expect taken ""
  expect taken "UNKNOWN nobody saw the request that cancelled the first task" cut '{"at":null}'
  expect taken "" cut '{"at":15.9}'
  expect taken 'UNKNOWN the agent "one" did not get its task before the cancellation' cut '{"at":10}'
  expect taken 'UNKNOWN the agent "one" did not get its task before the cancellation' asked "[$(asked 19 1 "$taken")]"
  expect taken "UNKNOWN the first task was not cancelled" work "$(work_with "$(of_agent b r2 two)" "$(of_agent a '' one)" | jq -c '.tasks = [{key: "key-a", cancelled: false}, {key: "key-b", cancelled: true}]')"
  expect taken "the start still gave the first task after its cancellation" asked "[$(asked 10 0),$(asked 19 0),$(asked 33 1 "$taken")]"
  expect taken 'UNKNOWN the agent "one" ended before it asked again for the cancelled task' asked "[$(asked 10 0)]"
  expect taken 'UNKNOWN the agent "one" ended before it asked again for the cancelled task' asked "[$(asked 10 0),$(asked 18 143)]"
  expect taken "after the cancellation, the start said: dispatch task start: no task is ready" asked "[$(asked 10 0),$(asked 19 1 'dispatch task start: no task is ready'),$(asked 22 1 "$taken")]"
  expect taken "after the cancellation, the start said: the task was taken from this session: " asked "[$(asked 10 0),$(asked 19 1 'the task was taken from this session: ')]"
  expect taken "the cancelled task was launched again" work "$(work_with "$(of_agent b r2 two)" "$(of_agent a '' one 2)" | cancelled)"
  expect taken 'UNKNOWN nobody planned the task again for the agent "two"' work "$(work_with "$(of_agent a '' one)" | cancelled)"
  expect taken "the new task did not start" work "$(work_with "$(of_agent b '' two 0)" "$(of_agent a '' one)" | cancelled)"
  expect taken "the new task was launched in the session that had the cancelled one" work "$(work_with "$(of_agent b r2 two)" "$(of_agent a '' one)" | cancelled | jq -c '.attempts[].launches[].session = "session-one"')"
  expect taken "the new task was launched 2 times" work "$(work_with "$(of_agent b r2 two 2)" "$(of_agent a '' one)" | cancelled)"
  expect taken "the new task has no report" work "$(work_with "$(of_agent b '' two)" "$(of_agent a '' one)" | cancelled)"
  controls start-taken judge_taken "$work/planted"
  echo '{"requests":1,"last":5}' >"$work/plans-before.json"
  plans() { printf '{"requests":%s,"last":17}' "$1" >"$work/plans-after.json" && cut_of "$work/plans-before.json" "$work/plans-after.json" | jq -c .; }
  same "the plan that cancelled the first task" "$(plans 2)" '{"at":17}'
  same "two plans between two looks" "$(plans 3)" '{"at":null}'
  same "no plan since the last look" "$(plans 1)" '{"at":null}'
  same "the lines of the agent one" "$(printf '5\t0\t\n8\t1\tdispatch: no\ttask\n9\t' | asked_in)" '[{"at":5,"code":"0","said":""},{"at":8,"code":"1","said":"dispatch: no\ttask"}]'

  again=$(sent_at 60 a) read=$(waits_for 61 a) of_a=$(sent_at 20 a) refused_a=$(sent_at 10 a | jq -c '.status = 404')
  one=sent
  files last "[$read,$(call_at 62 'dispatch task start'),$(line_at 90 answer 'It is done.')]" work "$(work_with "$(task a r1)")" published "[$refused_a,$of_a,$again]" met '[{"requests":3},{"requests":4}]' stop null starts "[$(start 61 62 'no task is ready' 'no task is ready'),$(start 62 63 'do first')]"
  expect lost-sent ""
  expect lost-sent "UNKNOWN the fault met no message about a task" met '[{"requests":0},{"requests":4}]'
  expect lost-sent "UNKNOWN the fault met no message about a task" work "$(work_with)"
  expect lost-sent "UNKNOWN a message has no key" published "[$of_a,$(jq -c '.key = ""' <<<"$again")]"
  expect lost-sent "UNKNOWN Envoy took no message about the task" published "[$refused_a]"
  expect lost-sent "UNKNOWN the answer of Envoy to the first message that it took was not lost" met '[{"requests":1},{"requests":4}]'
  expect lost-sent "the daemon did not send the message again after its answer was lost" published "[$refused_a,$of_a]"
  expect lost-sent "the launch was announced with 2 messages" published "[$of_a,$(jq -c '.key = "other"' <<<"$again")]"
  expect lost-sent "" published "[$of_a,$again,$(sent_at 70 b)]"
  expect lost-sent "the message is not in the conversation" last "[$(waits_for 61 b),$(call_at 62 'dispatch task start')]"
  reached=$(jq -c '.key += "/reached/1798871599123"' <<<"$again")
  expect lost-sent "" published "[$of_a,$again,$reached]"
  expect lost-sent "UNKNOWN Envoy took no message twice with the same key" published "[$of_a,$reached]"
  expect lost-sent "the message is 2 times in the conversation" published "[$of_a,$again,$reached]" last "[$read,$read,$(call_at 62 'dispatch task start')]"
  expect lost-sent "a message to the agent has the text of the task" last "[$(jq -c '.text += "\nWork on task key-a of X-1 as implementer.\n"' <<<"$read"),$(call_at 62 'dispatch task start')]"
  expect lost-sent "a message to the agent has the text of the task" last "[$(line_at 60 message 'Work on task key-a of X-1 as implementer.'),$read,$(call_at 62 'dispatch task start')]"
  expect lost-sent "a message to the agent has the text of the task" published "[$of_a,$(jq -c '.text += "\nWork on task key-a of X-1 as implementer.\n"' <<<"$again")]"
  same "no second key" "$(reached_in "$work/sent")" ''
  cp -r "$work/sent" "$work/reached" && printf '%s' "[$of_a,$again,$reached,$(jq -c '.status = 404' <<<"$reached")]" >"$work/reached/published.json"
  same "a second key" "$(reached_in "$work/reached")" "   messages reached the session again, so Envoy took 1 more about the launch: $(jq -r .key <<<"$reached")"
  expect lost-sent "UNKNOWN nobody saw the text of the task" starts '[]'
  expect lost-sent "the message is 2 times in the conversation" last "[$read,$(call_at 62 'dispatch task start'),$read]"
  expect lost-sent "the task got 2 attempts" work "$(work_with "$(task a r1)" "$(task b '')")"
  expect lost-sent "the task was launched 2 times" work "$(work_with "$(task a r1 2)")"
  expect lost-sent "the task has no report" work "$(work_with "$(task a '')")"
  controls lost-sent judge_sent lost-sent "$work/planted"
  expect lost-sent "" work "$(work_with "$(task a '' | jq -c '.id = "d" | .task_key = "default/implementer"')" "$(task a r1)" | jq '.tasks = [{key: "default/implementer", cancelled: true}]' | of_plan)"
  expect lost-sent "" work "$(work_with "$(task a r1 | jq -c '.task_key = "default/implementer"')" | jq '.tasks = [{key: "default/implementer", cancelled: false}]' | of_plan)"
  one=daemon
  files last "[$read,$(call_at 62 'dispatch task start'),$(line_at 90 answer 'It is done.')]" work "$(work_with "$(task a r1)")" published "[$(jq -c '.status = null' <<<"$of_a"),$again]" met '[{"requests":1}]' stop '{"start":30,"end":50}' starts "[$(start 62 63 'do first')]"
  expect lost-daemon ""
  expect lost-daemon "UNKNOWN the daemon had not tried to send the message when it stopped" published "[$(sent_at 20 b),$again]"
  expect lost-daemon "UNKNOWN the daemon had not tried to send the message when it stopped" published "[$(sent_at 20 b)]"
  expect lost-daemon "UNKNOWN the message went out before the daemon stopped" published "[$of_a,$again]"
  expect lost-daemon "the daemon that started again sent no message about the launch" published "[$(jq -c '.status = null' <<<"$of_a")]"
  controls lost-daemon judge_sent lost-daemon "$work/planted"

  of_both=$(jq -c '. + [{"at":30,"kind":"call","text":"{}"}]' "$work/message/last.json")
  one=both
  cp -r "$work/message" "$work/both" && printf '%s' "$of_both" >"$work/both/last.json"
  printf '%s' "$(work_with "$(task a r1 2)")" >"$work/both/work.json"
  printf '%s' "[$(start 2 3 'do first'),$(start 20 21 'do first')]" >"$work/both/starts.json"
  echo '{"at":10}' >"$work/both/killed.json"
  expect lost-both ""
  expect lost-both "the message is not in the conversation" last "[$(call_at 20 'dispatch task start')]"
  expect lost-both "the task has no report" work "$(work_with "$(task a '' 2)")"
  expect lost-both "the task has no report" work "$(work_with)" starts '[]'
  expect lost-both "after the kill, the start gave the agent: key-b" starts "[$(start 2 3 'do first'),$(start 20 21 'do second')]"
  expect lost-both "UNKNOWN the agent reported its task without a new start of it after the kill" starts "[$(start 2 3 'do first'),$(start 20 21 'how to use it')]"
  expect lost-both "UNKNOWN the agent reported its task without a new start of it after the kill" starts "[$(start 2 3 'do first'),$(start 20 21 'no task is ready' 'no task is ready')]"
  expect lost-both "the task got 2 attempts" work "$(work_with "$(task a r1)" "$(task b r2)")"
  expect lost-both "the task was launched 3 times" work "$(work_with "$(task a r1 3)")"
  controls lost-both judge_both "$work/planted" mark-1

  local woken
  woken=$(jq -cn '{at: 50, kind: "message", name: "", text: "<task-notification>\n<status>completed</status>"}')
  one=job
  files conversation "[$(call_at 1 'sleep 60; echo the job has ended'),$(call_at 2 'dispatch declare-wait --own-job'),$(line_at 3 answer 'I wait.'),$woken,$(line_at 51 answer 'The job has ended.'),$(line_at 120 message 'x: Go on with your task now: add it.'),$(call_at 121 'dispatch report')]" before "[{\"kind\":\"call\"},{\"kind\":\"call\"},{\"kind\":\"answer\"},$woken]" \
    during "$(work_with "$(task a '')")" work "$(work_with "$(task a r1)")"
  expect job ""
  expect job "" conversation "$(jq -c '.[3] |= (.name = "async-result" | .text = "done")' "$work/job/conversation.json")"
  expect job "" conversation "$(jq -c '.[:3] + [{at: 50, kind: "message", name: "developer", text: "A rule of Oh My Pi."}] + .[3:]' "$work/job/conversation.json")"
  expect job "" conversation "$(jq -c '.[3].text = "Background job bg_1 (sleep 60) has completed"' "$work/job/conversation.json")"
  expect job "UNKNOWN the agent declared no wait for its background job" conversation "$(jq -c 'del(.[1])' "$work/job/conversation.json")"
  expect job "the agent got no turn when its background job ended" before "$(jq -c '.[:3]' "$work/job/before.json")" conversation "$(jq -c '.[:3]' "$work/job/conversation.json")"
  expect job "the agent got no turn when its background job ended" before "$(jq -c '.[:3]' "$work/job/before.json")" conversation "$(jq -c 'del(.[3, 4])' "$work/job/conversation.json")"
  expect job "UNKNOWN nobody saw the first turn end before the background job" before "$(jq -c '.[:3]' "$work/job/before.json")" conversation "$(jq -c '.[:3] | .[2].at = 61' "$work/job/conversation.json")"
  expect job "UNKNOWN nobody saw the first turn end before the background job" before "$(jq -c '.[:2]' "$work/job/before.json")" conversation "$(jq -c '.[:2]' "$work/job/conversation.json")"
  expect job "UNKNOWN nobody saw the first turn end before the background job" before "$(jq -c '.[:3]' "$work/job/before.json")" conversation "$(jq -c '.[:3] | .[0].text = "{}"' "$work/job/conversation.json")"
  expect job "UNKNOWN the agent was at work when the message came that tells it to go on" conversation "$(jq -c --argjson asks "$(line_at 52 message 'Your turn ended, and your task is still open')" --argjson works "$(call_at 119 'sleep 9')" '.[:5] + [$asks, $works] + .[5:]' "$work/job/conversation.json")"
  expect job "the turn that the background job started ended the launch of the task" during "$(work_with "$(task a '' | jq -c '.launches[0].ended_at = "2027-01-02T00:00:00Z"')")" conversation "$(jq -c --argjson asks "$(line_at 52 message 'Your turn ended, and your task is still open')" --argjson works "$(call_at 119 'sleep 9')" '.[:5] + [$asks, $works] + .[5:]' "$work/job/conversation.json")"
  expect job "UNKNOWN something else than the background job started the next turn: x: Go on with your task now: add it." conversation "$(jq -c 'del(.[3, 4])' "$work/job/conversation.json")"
  expect job "" conversation "$(jq -c --argjson asks "$(line_at 52 message 'Your turn ended, and your task is still open')" --argjson waits "$(line_at 53 answer 'I wait.')" '.[:5] + [$asks, $waits] + .[5:]' "$work/job/conversation.json")"
  expect job "UNKNOWN the agent reported its task before the message that tells it to go on" during "$(work_with "$(task a r1)")" conversation "$(jq -c --argjson asks "$(line_at 52 message 'Your turn ended, and your task is still open')" '.[:5] + [$asks, .[6]] + .[5:]' "$work/job/conversation.json")"
  expect job "the message that tells the agent to go on is not in the conversation" conversation "$(jq -c '.[5].text = "Hello."' "$work/job/conversation.json")"
  expect job "UNKNOWN the agent did not report its task in the turn of the message that tells it to go on" conversation "$(jq -c --argjson ends "$(line_at 121 answer 'I do not.')" --argjson asks "$(line_at 122 message 'Your turn ended, and your task is still open')" '.[:6] + [$ends, $asks] + .[6:]' "$work/job/conversation.json")"
  expect job "UNKNOWN the turn that the background job started has no end" conversation "$(jq -c '.[:4]' "$work/job/conversation.json")"
  expect job "UNKNOWN the agent reported its task in the turn that the background job started" conversation "$(jq -c '.[:4] + [.[6], .[4]]' "$work/job/conversation.json")"
  expect job "the turn that the background job started ended the launch of the task" during "$(work_with "$(task a r1)")"
  expect job "the task was launched 2 times" work "$(work_with "$(task a r1 2)")"
  expect job "the task has no report" work "$(work_with "$(task a '')")"
  controls lost-job judge_job "$work/planted"

  one=model
  files last "[$(call_at 1 'dispatch task start'),$(line_at 5 message 'A turn of yours failed with an error of the model, which was no fault of yours: 529'),$(call_at 9 'dispatch report')]" work "$(work_with "$(task a r1)")" met '[{"requests":3}]'
  expect model ""
  expect model "UNKNOWN the fault met no request to the model" met '[{"requests":0}]'
  expect model "UNKNOWN no turn of the implementer failed" last "[$(call_at 1 'dispatch task start')]"
  expect model "the task has no report" work "$(work_with "$(task a '')")"
  expect model "the task was launched 2 times" work "$(work_with "$(task a r1 2)")"
  want=$(plant lost-model "$work/model" "$work/planted-model")
  same "the control of lost-model" "$(judge_model "$work/planted-model")" "$want"

  merged() { jq -c '.pull_requests = [{state: "merged"}] | .attempts[1:][].definition.role = "retro"'; }
  one=retro
  files work "$(work_with "$(task a r1)" | merged)"
  expect retro ""
  expect retro "UNKNOWN the pull request was not merged" work "$(work_with "$(task a r1)" | merged | jq -c '.pull_requests[0].state = "open"')"
  expect retro "the retrospective did not start" work "$(work_with | merged)"
  expect retro "the retrospective did not start" work "$(work_with "$(task a '' 0)" | merged)"
  expect retro "the retrospective was launched 2 times" work "$(work_with "$(task a r1 2)" | merged)"
  expect retro "the retrospective got 2 attempts" work "$(work_with "$(task a '')" "$(task b r1)" | merged)"
  expect retro "the retrospective has no report" work "$(work_with "$(task a '')" | merged)"
  waits() { jq -c --argjson current "$1" --arg attempt "$2" '.tasks = [{waits: [{waiting_on: "a decision", $attempt, $current}]}]'; }
  expect retro "UNKNOWN the retrospective has no report yet, because it waits for: a decision" work "$(work_with "$(task a '')" | merged | waits true a)"
  expect retro "the retrospective has no report" work "$(work_with "$(task a '')" | merged | waits false a)"
  expect retro "the retrospective has no report" work "$(work_with "$(task a '')" | merged | waits true b)"
  want=$(plant lost-retro "$work/retro" "$work/planted-retro")
  same "the control of lost-retro" "$(judge_retro "$work/planted-retro")" "$want"

  reports_v1() { jq -cn --argjson at "$1" '{$at, id: "r\($at)", kind: "call", name: "mcp__legion__legion", text: "{\"op\":\"handoff_complete\",\"summary\":\"done\"}"}'; }
  sleeps() { local at; for at in $(seq "$1" "$2"); do call_at "$at" "sleep 6 # $((at - 10))"; done | paste -sd ,; }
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
# cut_of BEFORE NOW: the time of the plan that cancelled the first task, when it is the only one that Dispatch got since
# the last look at which the task stood. The events of an issue do not name its plans.
cut_of() { jq -n --slurpfile before "$1" --slurpfile now "$2" '{at: (if $now[0].requests == $before[0].requests + 1 then $now[0].last else null end)}'; }
plans_now() { staging met "$issue" | jq 'first(.[] | select(.action == "count"))' >"$dir/plans-$1.json"; }
cut_now() {
  jq -e '.at == null' "$dir/cut.json" >/dev/null || return 0
  if jq -e 'any(.tasks[]; .cancelled and (.key | startswith("default/") | not))' "$dir/work.json" >/dev/null; then
    plans_now after && cut_of "$dir/plans-before.json" "$dir/plans-after.json" >"$dir/cut-now.json" && mv "$dir/cut-now.json" "$dir/cut.json"
  else
    mv "$dir/plans-now.json" "$dir/plans-before.json"
  fi
}
taken_now() {
  plans_now now && works_now && asked_now && cut_now || return 1
  wrong=$(judge_taken "$dir") && [[ $wrong != *'was not cancelled' && $wrong != *'asked again for the cancelled task' && $wrong != *'before the cancellation' ]]
}
new_done() { works_now && wrong=$(judge_taken "$dir") && [[ $wrong != *'planned the task again'* && $wrong != 'the new task did not start' && $wrong != 'the new task has no report' ]]; }

v1_reported() { works_now && jq -e 'any(.attempts[]; .definition.role == "implementer" and .report != null)' "$dir/work.json" >/dev/null && cp "$dir/work.json" "$dir/reported.json"; }
v1_over() { works_now && keep conversation last && wrong=$(judge_v1 "$dir") && [[ $wrong != *'did not report its first task' && $wrong != *'has no end' && $wrong != *'fewer than 8'* && $wrong != *'never came'* ]]; }

announced_twice() {
  keep published published && jq -e '[.[] | select(.payload.kind? == "task-waiting" and (.payload.task | contains("#first@")) and .status != null and .status < 300)] | length > 1' "$dir/published.json" >/dev/null
}

# control JUDGE...: what the judge says of the files of this run with each fault of the case planted in them, and the end of
# the case
control() {
  local fault text want odd=$wrong
  for fault in $(faults_of "$case"); do
    { want=$(plant "$fault" "$dir" "$dir/planted") && text=$("$@") && mv "$dir/planted" "$dir/planted-$fault"; } || unknown "the control cannot be made"
    printf '   with the planted fault %s, the judge said: %s\n' "$fault" "${text:-nothing}"
    odd=$(judged_planted "$odd" "$text" "$want")
  done
  end_case "$program $case" "$odd"
}

run_both() {
  at_work
  within 900 "the implementer runs a long command" sleeping || unknown "the implementer runs no command of 100 seconds"
  { keep agents agents-before && keep pod pod-before; } || unknown "nobody can read the pod"
  staging "do" "$issue" say "Your task stays as it is. Write this word in your next answer: $mark" >/dev/null || unknown "the message was not written"
  sleep 5
  jq -n --argjson at "$(date +%s)" '{$at}' >"$dir/killed.json"
  staging "do" "$issue" kill agent >/dev/null || unknown "the agent was not ended"
  keep conversation before || unknown "nobody can read the conversation after the kill"
  within 3600 "the task has a report" plan_reported || true
  sleep 60
  { look && gathered; } || unknown "nobody can read what happened"
  wrong=$(judge_both "$dir" "$mark") || unknown "the observations cannot be read"
  control judge_both "$dir/planted" "$mark"
}

job_look() { gathered && cp "$dir/work.json" "$dir/during.json" && cp "$dir/conversation.json" "$dir/before.json" && wrong=$(judge_job "$dir"); }
job_over() { job_look && [[ $wrong != *'declared no wait'* && $wrong != *'the first turn end'* && $wrong != *'got no turn'* && $wrong != *'has no end' ]]; }
run_job() {
  at_work
  within 1800 "the turn that the background job started has ended" job_over || true
  sleep 60
  job_look || unknown "nobody can read the task after the background job"
  [[ $wrong != *'the first turn end'* && $wrong != *'got no turn'* ]] || end_case "$program $case" "$wrong"
  staging "do" "$issue" say "Go on with your task now: add the file, and report the task." >/dev/null || unknown "the message was not written"
  within 3600 "the task has a report" plan_reported || true
  sleep 60
  gathered || unknown "nobody can read what happened"
  ! jq -e 'any(.[]; .kind == "message" and (.text | startswith("Your turn ended, and your task ")))' "$dir/last.json" >/dev/null ||
    printf '   the launcher asked the agent for its report too\n'
  wrong=$(judge_job "$dir") || unknown "the observations cannot be read"
  control judge_job "$dir/planted"
}

plan_reported() { works_now && jq -e "$of_plan"'[.attempts[] | select(of_plan)] | . != [] and all(.[]; .report != null)' "$dir/work.json" >/dev/null; }
failed_turn() { gathered && jq -e 'any(.[]; .kind == "message" and (.text | startswith("A turn of yours failed with an error of the model")))' "$dir/last.json" >/dev/null; }
run_model() {
  at_work
  within 900 "the implementer runs a long command" sleeping || unknown "the implementer runs no command of 100 seconds"
  faulty=yes
  staging on "$issue" model status:529 --from pod || unknown "the fault did not start"
  within 3600 "a turn failed, and the next one has begun" failed_turn || true
  staging met "$issue" >"$dir/met.json" || unknown "nobody can read which requests the fault met"
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
  within 3600 "the task has a report" plan_reported || true
  sleep 60
  gathered || unknown "nobody can read what happened"
  wrong=$(judge_model "$dir") || unknown "the observations cannot be read"
  control judge_model "$dir/planted"
}

merged_now() { works_now && jq -e 'any(.pull_requests[]?; .state == "merged")' "$dir/work.json" >/dev/null; }
retro_done() { works_now && jq -e 'any(.attempts[]; .definition.role == "retro" and .report != null)' "$dir/work.json" >/dev/null; }
run_retro() {
  agent_runs
  within 7200 "the pull request is merged" merged_now || unknown "the pull request was not merged"
  within 3600 "the retrospective has a report" retro_done || true
  sleep 60
  works_now || unknown "nobody can read what happened"
  wrong=$(judge_retro "$dir") || unknown "the observations cannot be read"
  control judge_retro "$dir/planted"
}

run_sent() {
  local began_at action=refuse of_first='task-waiting.*#first@|#first@.*task-waiting'
  faulty=yes
  echo null >"$dir/stop.json"
  [ "$case" = lost-daemon ] || action=lose-answer
  staging on "$issue" envoy "$action" --from daemon --body "$of_first" || unknown "the fault did not start"
  if [ "$case" = lost-sent ]; then
    within 3600 "Dispatch has the start of an implementer" works_now || unknown "no implementer started"
    staging on "$issue" dispatch status:503 --from pod --match '^GET /api/internal/agents/[^/]+/task([?]|$)' || unknown "the fault did not start"
    within 900 "Envoy took the message about the task two times" announced_twice || true
  else
    within 3600 "the daemon could not send the message about the task" met_start || unknown "the daemon sent no message about the task"
    stopped=yes began_at=$(date +%s)
    staging "do" "$issue" daemon stop || unknown "the daemon did not stop"
  fi
  staging met "$issue" >"$dir/met.json" || unknown "nobody can read which requests the fault met"
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
  if [ "$case" = lost-daemon ]; then
    jq -n --argjson start "$began_at" --argjson end "$(date +%s)" '{$start, $end}' >"$dir/stop.json"
    staging "do" "$issue" daemon start || unknown "the daemon did not start"
    stopped=''
  fi
  agent_runs
  within 3600 "the task has a report" plan_reported || true
  sleep 60
  gathered || unknown "nobody can read what happened"
  { wrong=$(judge_sent "$case" "$dir") && reached_in "$dir"; } || unknown "the observations cannot be read"
  control judge_sent "$case" "$dir/planted"
}

run_start() {
  local session text
  case $case in
    lost-both) run_both ;;
    lost-job) run_job ;;
    lost-model) run_model ;;
    lost-retro) run_retro ;;
    lost-*) run_sent ;;
  esac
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
    control judge_other "$dir/planted"
  fi
  pod=$(staging read "$issue" pod | jq -er .name) || unknown "nobody can read the pod"
  within 1800 "the agent \"one\" asks for its task every few seconds" asks_again_and_again || unknown "the agent \"one\" did not ask for its task again and again"
  faulty=yes
  echo '{"at":null}' >"$dir/cut.json"
  echo '{"requests":0}' >"$dir/plans-before.json"
  staging on "$issue" dispatch count --match "^PUT /api/v2/issues/$issue/plans/" || unknown "the plans cannot be counted"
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
  control judge_taken "$dir/planted"
}
