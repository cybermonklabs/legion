#!/usr/bin/env bash
# One case of "a message and a task reach a real agent once" on staging.
#
#   agent-tasks.sh --program omp|claude-code --case CASE --spec-file FILE --run-dir DIR
#   agent-tasks.sh --self-test
#
# CASE is killed-before, killed-after, launcher-killed, one-message, ten-pods, no-report, task-start, busy, busy-held,
# next-task, another-agent, told-by-others, cancelled, pause, pause-kept, live-child, live-child-unseen, idle,
# idle-dropped, wait, wait-dropped, wait-killed, wait-answers, no-start or quiet; the guide
# scripts/e2e/docs/agent-tasks.md says what each does. task-start, wait and wait-dropped stop the daemon of the project,
# and pause and pause-kept pause the project, so each of them must be the only run there. Only the conversations of Oh My
# Pi and of Claude Code can be read.
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-run.sh
. "$root/scripts/e2e/lib/agent-run.sh"
# shellcheck source=scripts/e2e/lib/agent-tasks-child.sh
. "$root/scripts/e2e/lib/agent-tasks-child.sh"
# shellcheck source=scripts/e2e/lib/agent-tasks-idle.sh
. "$root/scripts/e2e/lib/agent-tasks-idle.sh"
# shellcheck source=scripts/e2e/lib/agent-tasks-wait.sh
. "$root/scripts/e2e/lib/agent-tasks-wait.sh"
# shellcheck source=scripts/e2e/lib/agent-tasks-silence.sh
. "$root/scripts/e2e/lib/agent-tasks-silence.sh"

# The answers that Claude Code writes by itself, and a failed answer of either program, are no work of the model.
acts='def acts: .kind == "call" or .kind == "answer" and (.text // "" | test("^(No response requested[.]$|API Error)") | not);'

judge_message() {
  local file files=()
  for file in before agents-before agents-after pod-before pod-after last; do files+=(--slurpfile "${file//-/_}" "$2/$file.json"); done
  jq -rn --arg case "$1" --arg mark "$3" "${files[@]}" "$acts"'
    def marked: .kind == "message" and (.text | contains($mark));
    def pids: [.[] | select(.role == "implementer") | .pids[]] | sort;
    any($before[0][]; marked) as $early |
    $last[0] as $said |
    [range($said | length) | select($said[.] | marked)] as $at |
    ($case == "launcher-killed") as $whole |
    if $case == "killed-before" and $early then "UNKNOWN the message was in the conversation before the agent ended"
    elif $case == "killed-after" and ($early | not) then "UNKNOWN the message was not in the conversation when the agent ended"
    elif $whole and $pod_after[0] == null then "the pod did not come back"
    elif $whole and ($pod_before[0] | [.uid, .restarts]) == ($pod_after[0] | [.uid, .restarts]) then "UNKNOWN the launcher did not start again"
    elif ($agents_after[0] | pids) == [] then "the agent program did not start again"
    elif ($agents_before[0] | pids) == ($agents_after[0] | pids) then "UNKNOWN the agent program did not end"
    elif $at == [] then "the message is not in the conversation"
    elif ($at | length) > 1 then "the message is \($at | length) times in the conversation"
    elif any($said[$at[0] + 1:][]; acts) | not then "the model did nothing after the message"
    else "" end'
}

judge_notices() {
  local file files=()
  for file in met published work starts fault; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" '
    [$work[0].attempts[] | select(.definition.role == "implementer")] as $attempts |
    [$published[0][] | select(.payload.kind? == "task-waiting")] as $notices |
    ($notices | group_by([.payload.attempt, .payload.launch]) | map({of: .[0].payload, keys: (map(.key) | unique | length)}) | map(select(.keys > 1))) as $again |
    [$starts[0][] | select(.asked < $fault[0].end)] as $asked |
    if $met[0][0].requests == 0 or $asked == [] then "UNKNOWN the fault met no start of a task"
    elif $notices == [] then "UNKNOWN nobody saw a message about a task"
    elif any($notices[]; .key == "") then "UNKNOWN a message has no key"
    elif $again != [] then $again[] | "launch \(.of.launch) of \(.of.task) was announced with \(.keys) messages"
    elif any($asked[]; .task != null and .at >= $fault[0].start) | not then "the start that Dispatch did not answer never gave the task"
    elif ($attempts | length) < 2 then "the implementer did not get its second task"
    elif any($attempts[]; .report == null) then "a task has no report"
    else "" end'
}

# fault_length DIR: how long Dispatch was away in one-message, and when it refused its last request.
fault_length() {
  jq -er --slurpfile met "$1/met.json" '"   Dispatch answered with 503 for \(.end - .start | round) seconds from the first refused request on, \($met[0][0].requests) times, the last time after \($met[0][0].last - .start | round) seconds"' "$1/fault.json"
}

judge_pods() {
  local file files=()
  for file in published work pods met fault starts pod-now claims halted; do files+=(--slurpfile "${file//-/_}" "$1/$file.json"); done
  jq -rn "${files[@]}" '
    [$work[0].attempts[] | select(.definition.role == "implementer")] as $attempts |
    [$published[0][] | select(.payload.kind? == "task-waiting")] as $notices |
    ($notices | group_by([.payload.attempt, .payload.launch]) | map({of: .[0].payload, keys: (map(.key) | unique | length)})) as $told |
    [$starts[0][] | select(.task != null)] as $given |
    ([$pods[0][].uid] | unique | length) as $count |
    if $count > 0 and any($claims[0][]; .role == "implementer" and .state == "exhausted") then "the daemon stopped the agent after \($count) pods"
    elif $count > 0 and $halted[0] == "pod" then "no new pod ran within an hour after pod \($count) ended"
    elif $count > 0 and $halted[0] == "launch" then "no new launch was announced within 20 minutes after pod \($count) ended"
    elif $count < 11 then "UNKNOWN the pod was replaced \($count - 1) times"
    elif ([$pods[0][].launch] | unique | length) < 11 then "UNKNOWN \([$pods[0][].launch] | unique | length) launches stood in the \($count) pods"
    elif $met[0][0].requests == 0 then "UNKNOWN the fault met no start of a task"
    elif any($given[]; .at < $fault[0].end) then "UNKNOWN the agent had its task before the last pod was alone with it"
    elif $pod_now[0].uid != $pods[0][-1].uid then "UNKNOWN the last pod did not stay"
    elif any($notices[]; .key == "") then "UNKNOWN a message has no key"
    elif any($told[]; .keys > 1) then $told[] | select(.keys > 1) | "launch \(.of.launch) of \(.of.task) was announced with \(.keys) messages"
    elif any($attempts[]; . as $attempt | .launches[] | . as $launch
      | any($notices[]; .status != null and .status < 300 and .to == $launch.session and .payload.attempt == $attempt.id and .payload.launch == $launch.number) | not) then "a launch has no message that Envoy took"
    elif $given == [] then "the agent of the last pod did not get its task"
    elif $attempts == [] or any($attempts[]; .report == null) then "the task has no report"
    else "" end'
}

judge_silence() {
  local file files=()
  for file in last work published; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn --arg mark "$2" --arg issue "$3" "${files[@]}" '
    $last[0] as $said |
    [$work[0].attempts[] | select(.definition.role == "implementer")] as $attempts |
    [range($said | length) | select($said[.].kind == "message" and ($said[.].text | test("(^|\n\n)Your turn ended, and your task ")))] as $asked |
    ([$said | to_entries[] | select(.value.kind == "message" and (.value.text | contains($mark))) | .key] | first) as $third |
    [$published[0][] | select(.payload.reason? // "" | contains("it ended that turn without an answer too"))] as $told |
    def saves: .kind == "call" and (.text | fromjson | .command? // "" | tostring | test("\\bdispatch (report|declare-wait)\\b"));
    def ended: last.kind? == "answer";
    if any($attempts[]; .report != null) or any($said[]; saves) then "UNKNOWN the implementer sent a report or declared a wait"
    elif $asked == [] then "nobody asked the implementer for its report"
    elif $said[:$asked[0]] | ended | not then "UNKNOWN the implementer was asked, and its turn before that has no end"
    elif $said[$asked[0]].at - $said[$asked[0] - 1].at > 5 then "the implementer was asked \($said[$asked[0]].at - $said[$asked[0] - 1].at | floor) seconds after its turn"
    elif ($asked | length) > 1 then "the implementer was asked \($asked | length) times"
    elif any($said[]; .ends) then "the plugin in Oh My Pi asked the implementer for its task too"
    elif $said[$asked[0] + 1:$third] | ended | not then "UNKNOWN the implementer did not end its second turn"
    elif any($told[]; .key == "") then "UNKNOWN a message has no key"
    elif any($told[]; .status != null and .status < 300 and (.to | test("^notifications[.]role[.]legion-[a-z0-9-]+-" + ($issue | ascii_downcase) + "-architect$"))) | not then "the architect got no message"
    elif ($told | map(.key) | unique | length) > 1 then "the architect got \($told | map(.key) | unique | length) messages"
    elif $third == null or ($said[$third + 1:] | ended | not) then "UNKNOWN the implementer had no third turn"
    else "" end'
}

judge_start() {
  local file files=()
  for file in work starts stop last; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" '
    [$starts[0][] | select(.joined != null and .text != null)] as $asked |
    (first($asked[] | select(.task != null)) // null) as $first |
    [$asked[] | select(.asked >= $stop[0].start and .at <= $stop[0].end)] as $alone |
    ([$asked[] | select(.task != null and (.joined | not)) | .text | rtrimstr("\n")] | min_by(length)) as $whole |
    def shows: if .joined then .text | contains($whole) else .text | rtrimstr("\n") | endswith($whole) end;
    [$last[0][] | select(.kind == "call" and (.text | fromjson | .command? // "" | tostring | test("\\bdispatch report\\b(?!.*--help)"))) | .at] as $reports |
    [$asked[] | select(.asked >= ($reports | max) and (.command | test("\\bdispatch report\\b") | not))] as $later |
    if $first == null or $first.at >= $stop[0].start then "UNKNOWN the task was not read before the daemon stopped"
    elif ($alone | length) < 2 then "UNKNOWN the agent asked \($alone | length) times for its task while the daemon was stopped"
    elif any($alone[]; .refused != null) then "while the daemon was stopped, the start said: \(first($alone[] | .refused | values))"
    elif $whole == null then "UNKNOWN nobody saw the text of the task without that of another command"
    elif any($first, $alone[]; shows | not) then "while the daemon was stopped, the start gave another text"
    elif any($work[0].attempts[]; .definition.role == "implementer" and .report != null) | not then "the task has no report"
    elif $reports == [] or $later == [] then "UNKNOWN the agent did not ask for a task after its report"
    elif any($later[]; .refused != "no task is ready") then "after the report, the start did not say that no task is ready"
    else "" end'
}

# shellcheck disable=SC2016
two_tasks=$acts'
  [$work[0].attempts[] | select(.definition.role == "implementer")] as $attempts |
  [$published[0][] | select(.payload.kind? == "task-waiting" and (.payload.attempt | IN($attempts[].id)))] as $notices |
  ($notices[0].payload.attempt? // null) as $one |
  (first($attempts[] | select(.id == $one)) // null) as $first |
  (first($attempts[] | select(.id != $one)) // null) as $second |
  def reports: [range(length) as $at | select(.[$at] | .kind == "call" and (.text | fromjson | .command? // "" | tostring | test("\\bdispatch report\\b(?!.*--help)"))) | $at];
  def end_of($from): first(range($from; length) as $at | select(.[$at].kind == "answer" and (.[$at].ends or (.[$at + 1].kind // "message") == "message")) | $at) // null;
  def message($words): first(range(length) as $at | select(.[$at].kind == "message" and (.[$at].text | contains($words))) | $at) // null;
  def of_task($attempt): "attempt \($attempt.id), launch ";
  def given: [.[] | select(.task != null)];
'

judge_busy() {
  local file files=()
  for file in last work published reported written met; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn --arg mark "$2" --arg want "$3" "${files[@]}" "$two_tasks"'
    $last[0] as $said |
    ($said | reports | first) as $report |
    (if $report == null then null else ($said | end_of($report)) end) as $end |
    def place($what; $at; $why):
      if $at == null then "\($what) is not in the conversation"
      elif $at < $end then ""
      else "\($what) came \($said[$at].at - $said[$end].at | floor) seconds after the end of the turn\($why)" end;
    (first($notices[] | select(.payload.attempt == $second.id)) // null) as $sent |
    (if $report == null then "UNKNOWN the agent did not report its first task"
    elif $end == null then "UNKNOWN the turn of the first report has no end"
    else [$said[$report:$end][] | select(.kind == "call" and (.text | fromjson | .command? // "" | tostring | test("^\\s*sleep 6\\s*(#.*)?$")))] | length
      | if . < 8 then "UNKNOWN the agent ran \(.) commands of 6 seconds after its report in that turn, want 8" else "" end
    end) as $unseen |
    if $unseen != "" then $unseen
    else
      place("the message of the person"; $said | message($mark); "") as $person |
      place("the message of the second task"; $said | message(of_task($second));
        if $sent == null then "" elif $sent.at > $said[$end].at then ": the daemon gives an agent no new launch while it is in a turn"
        else ": the daemon sent it \($said[$end].at - $sent.at | floor) seconds before that end" end) as $task |
      if $want == "halves" then
        ([["the message of the person", $person], ["the message of the second task", $task]][]
          | if .[1] == "" then "\(.[0]) stood in the turn of the first report" else .[1] end)
      elif $want == "held" then
        if ($met[0][0].requests // 0) == 0 or $sent == null or $sent.at > $said[$end].at then "UNKNOWN the hold met no message about the second task before the end of the turn: the daemon gives an agent no new launch while it is in a turn"
        elif $task == "" then "UNKNOWN the message of the second task was held, and the judge found nothing wrong"
        else "" end
      elif $written[0].at > $said[$end].at then "UNKNOWN the person wrote after the end of the turn"
      else [
        ($person, $task | select(. != "")),
        (if $first.report == null then "the first task has no report"
        elif $first.report.id != first($reported[0].attempts[] | select(.id == $one)).report.id then "the first task got another report" else empty end),
        (if $second == null or $second.launches == [] then "the second task did not start"
        elif ($second.launches | length) > 1 then "the second task was launched \($second.launches | length) times"
        elif $second.report == null then "the second task has no report" else empty end)] | join("\n")
      end
    end'
}

judge_next() {
  local file files=()
  for file in last work published met disk starts; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" "$two_tasks"'
    $last[0] as $said |
    ($said | message(of_task($second))) as $told |
    (if $told == null then null else first($starts[0][] | select(.asked >= $said[$told].at and .text != null)) // null end) as $start |
    [$disk[0].reports[] | select(.attempt == $one)] as $saved |
    if $met[0][0].requests == 0 then "UNKNOWN the fault met no report"
    elif $first.report == null then "UNKNOWN Dispatch has no report of the first task"
    elif $second == null or $second.launches == [] then "the second task was not launched while the first report had no answer"
    elif $told == null then "the agent got no message about its second task"
    elif $start == null then "UNKNOWN the agent did not ask for its second task"
    elif $start.refused != null then "after the message about the second task, the start said: \($start.refused)"
    elif $start.task == null then "UNKNOWN nobody saw which task the start gave"
    elif $start.task != $second.task_key then "after the message about the second task, the start gave the task \($start.task)"
    elif $disk[0].at < $start.at then "UNKNOWN nobody read the disk after the second start"
    elif $saved == [] or any($saved[]; .answer != null) then "UNKNOWN the first report had its answer when the second task started"
    elif ($second.launches | length) > 1 then "the second task was launched \($second.launches | length) times"
    elif $second.report == null then "the second task has no report"
    else "" end'
}

# held_text DIR: the text of the daemon's message about the cancelled task, word for word as the daemon sent it.
held_text() {
  jq -ern --slurpfile work "$1/cancelled-work.json" --slurpfile sent "$1/published.json" '
    [$work[0].attempts[] | select(.definition.role == "implementer").id] as $ids |
    first($sent[0][] | select(.payload.kind? == "task-waiting" and (.payload.attempt | IN($ids[]))).text)'
}

# architect_got DIR SESSION: what the architect's start of a task for the implementer's SESSION printed.
architect_got() {
  jq -r --arg session "$2" '
    [.[] | select(.kind == "call" and (.text // "" | contains("ENVOY_LAUNCHER_SOCKET") and contains($session))).id] as $asked |
    [.[] | select(.kind == "result" and (.id | IN($asked[]))).text | strings] | join("\n")' "$1/architect.json"
}

# judge_another DIR SESSION: what Dispatch did when the architect asked for the task of the implementer's SESSION.
judge_another() {
  local file files=() got
  got=$(architect_got "$1" "$2") || return 1
  for file in met before during work starts; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn --arg got "$got" "${files[@]}" '
    def attempts: [.[0].attempts[] | select(.definition.role == "implementer")];
    def launches: [attempts[].launches[] | {number, session, ended_at}];
    $met[0][1] as $asked |
    ($asked.answers | keys) as $said |
    [$starts[0][] | select(.task != null)] as $given |
    if $got == "" then "UNKNOWN nobody saw what the architect got for the session of the implementer"
    elif $got | contains("Work on task ") then "another agent got the task of the implementer"
    elif $asked.requests == 0 then "UNKNOWN the request of the architect did not reach Dispatch: \($got[:200])"
    elif $said != ["403 a session reads its own task alone, and the credential proves another session"] then "UNKNOWN Dispatch did not refuse the architect for its login: \($said | join(", "))"
    elif any($given[]; .at < $asked.first) then "UNKNOWN the implementer had its task before the architect asked"
    elif ($before | launches) != ($during | launches) then "the launch of the implementer changed when the architect asked"
    elif $given == [] then "the implementer did not get its task after the refusal"
    elif ($work | launches | length) != 1 then "the implementer has \($work | launches | length) launches"
    elif any($work | attempts[]; .report == null) then "the task has no report"
    else "" end'
}

judge_told() {
  local file files=()
  for file in last work work-before published heads-before heads-after starts; do files+=(--slurpfile "${file//-/_}" "$1/$file.json"); done
  jq -rn --arg mark "$2" "${files[@]}" "$two_tasks"'
    $last[0] as $said |
    ($said | message("person-" + $mark)) as $person |
    (first(range($said | length) as $at | select($said[$at] | .kind == "message" and (.text | contains("agent-" + $mark) and (contains("Pass this on") | not))) | $at) // null) as $agent |
    def launches: [.attempts[] | {id, launches: [.launches[].number]}] | sort;
    def implementers: {attempts: [.attempts[] | select(.definition.role == "implementer")]} | launches;
    ($starts[0] | given) as $given |
    if $person == null then "UNKNOWN the message of the person is not in the conversation"
    elif $agent == null then "UNKNOWN no message of the other agent is in the conversation"
    elif any($said[([$person, $agent] | max) + 1:][]; acts) | not then "UNKNOWN the model did nothing after the two messages"
    elif $first == null or $first.report != null then "UNKNOWN the agent did not work on its own task to the end of the watch"
    elif ($work[0] | implementers) != ($work_before[0] | implementers) then "a task got a new attempt or a new launch"
    elif any($given[]; .task != $first.task_key) then "after a message, the start gave another task"
    elif any($heads_after[0][]; .sha | IN($heads_before[0][].sha, ($heads_after[0][] | select(.ref == "refs/heads/main") | .sha)) | not) then "a branch of the issue has a new commit"
    else "" end'
}

judge_cancelled() {
  local file files=()
  for file in last before during work cancelled-work during-work published met disk answered count starts; do files+=(--slurpfile "${file//-/_}" "$1/$file.json"); done
  jq -rn "${files[@]}" "$two_tasks"'
    $last[0] as $said |
    [$attempts[] | select(.id != $one) | .previous_attempt as $earlier | select(any($attempts[]; .id == $earlier and .report != null) | not)] as $new |
    ($said | message(of_task($first))) as $late |
    ($starts[0] | given) as $given | $given[$count[0].starts] as $start |
    (first($during_work[0].attempts[] | select(.id == $new[0].id)) // null) as $then |
    [$answered[0][] | select(.attempt == $one) | .answer] as $answers |
    (first($answers[] | values) // null) as $answer |
    ($answer | try (fromjson | .status) catch null) as $receipt |
    if $met[0][0].requests == 0 then "UNKNOWN the fault met no message about a task"
    elif any($disk[0][]; .attempt == $one and .answer == null) | not then "UNKNOWN no report of the cancelled launch was saved without an answer"
    elif any($cancelled_work[0].tasks[]; .key == $first.task_key and .cancelled) | not then "UNKNOWN the first task was not cancelled before the message and the report came"
    elif $new == [] then "UNKNOWN nobody planned the task again"
    elif ($before[0] | message(of_task($first))) != null then "UNKNOWN the message of the cancelled launch came too early"
    elif $answers == [] then "UNKNOWN the late report left the disk, and nobody saw an answer to it"
    elif $answer == null then "UNKNOWN the late report still has no answer, and the new task waits for that answer"
    elif $receipt | IN("accepted", "applied") then "Dispatch took the late report of the cancelled launch as \($receipt)"
    elif $receipt != "historical" then "UNKNOWN Dispatch did not keep the late report: \($answer)"
    elif $new[0].launches == [] then "the new task was not launched after the late report had its answer"
    elif $start == null then "UNKNOWN the agent did not ask for its new task"
    elif $late == null then "UNKNOWN the message of the cancelled launch is not in the conversation"
    elif any($said[$late + 1:][]; acts) | not then "UNKNOWN the model did nothing after the message of the cancelled launch"
    elif $then == null or ($during[0] | reports | length) > ($before[0] | reports | length) then "UNKNOWN nobody read the new attempt between the late report and its own"
    elif $then.report != null then "the late report ended the new attempt"
    elif ($new | length) > 1 then "the cancelled task got \($new | length) new attempts"
    elif ($first.launches | length) > 1 then "the cancelled task was launched again"
    elif ($new[0].launches | length) > 1 then "the new task was launched \($new[0].launches | length) times"
    elif $start.task == $first.task_key then "after the cancellation, the start gave the cancelled task"
    elif any($given[$count[0].starts:][]; .task != $new[0].task_key) then "after the message of the cancelled launch, the start gave another task"
    elif $new[0].report == null then "the new task has no report"
    elif $new[0].report.launch != $new[0].launches[0].number then "the report of the new attempt is of another launch"
    else "" end'
}

judge_pause() {
  local file files=()
  for file in last work before paused published pause; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" "$two_tasks"'
    def of($work; $attempt): first($work.attempts[] | select(.id == $attempt.id)) // null;
    def inside: . > $pause[0].start and . < $pause[0].end;
    [$published[0][] | select(.payload.kind? == "task-waiting" and (.at | inside))] as $told |
    if of($before[0]; $first).report != null then "UNKNOWN the first task had its report before the pause"
    elif any($last[0][]; .kind == "call" and (.at | inside)) | not then "the agent did not go on with its turn in the pause"
    elif of($paused[0]; $first).report == null then "UNKNOWN the first task was not reported in the pause"
    elif any($paused[0].attempts[]; .definition.role == "implementer" and .id != $one and .launches != []) then "the second task was launched in the pause"
    elif $told != [] then "the daemon sent \($told | length) messages about a task in the pause"
    elif any($paused[0].tasks[]; .role == "implementer" and .key != $first.task_key and (.ready or .launch_ready)) | not then "UNKNOWN the second task was not ready in the pause"
    elif $second == null or $second.launches == [] then "the second task did not start after the pause"
    elif ($second.launches | length) > 1 then "the second task was launched \($second.launches | length) times"
    elif ([$notices[] | select(.payload.attempt == $second.id) | .key] | unique | length) != 1 then "the second task was announced with \([$notices[] | select(.payload.attempt == $second.id) | .key] | unique | length) messages"
    elif $second.report == null then "the second task has no report"
    else "" end'
}

judged_kept() {
  case $1 in
    'the second task did not start after the pause') ;;
    UNKNOWN*) printf '%s' "$1" ;;
    *) printf 'UNKNOWN the end of the pause was ignored, and the judge did not say that the task did not start: %s' "${1:-it found nothing wrong}" ;;
  esac
}

two_open() { printf 'TestTwoOpenTasksOfOneSessionComeInTheirOrder and TestTheTaskThatAWorkerReadFirstComesAgainBeforeAnOlderOne in packages/envoy/internal/dispatch/api/tests/workflow/agent_task_test.go'; }
not_shown() {
  local open='   NOT SHOWN: that an agent with two open launches gets the one that it has read and not reported. The daemon opens the second one only after the report of the first. Shown only by'
  case $1 in
    busy | busy-held)
      printf '   NOT SHOWN: a second launch before the first report. The daemon opens it only after that report. Two open launches of one session stand only in %s\n' "$(two_open)"
      printf '%s %s\n' "$open" "$(two_open)"
      ;;
    next-task)
      printf '%s %s\n' "$open" "$(two_open)"
      ;;
    live-child | live-child-unseen)
      printf '   NOT SHOWN: a launch that waits while a child of the agent lives on. The launcher ends that child itself within seconds.\n'
      printf '   UNKNOWN control: it needs a launcher that takes the end of the program as the end of all its processes. live-child-unseen has a process that the launcher cannot see in its place.\n'
      ;;
    wait*) wait_not_shown ;;
    no-start | quiet) silence_not_shown ;;
  esac
}
end_case() {
  local status=0 label=$1
  [ -n "$2" ] || [ -z "$(not_shown "$case")" ] || label+=", in part"
  (conclude "$label" "$2") || status=$?
  not_shown "$case"
  exit "$status"
}

self_test() {
  local work faults=0 one
  work=$(mktemp -d)
  # expect JUDGE WANT [FILE JSON]...: with the files of the good run but for these, the judge says WANT.
  expect() {
    local judge=$1 want=$2 said
    shift 2
    rm -rf "$work/run"
    cp -r "$work/$one" "$work/run"
    while [ $# -gt 0 ]; do
      printf '%s' "$2" >"$work/run/$1.json"
      shift 2
    done
    case $judge in
      judge_notices | judge_start | judge_pods) said=$("$judge" "$work/run") ;;
      judge_next | judge_cancelled | judge_pause) said=$("$judge" "$work/run") ;;
      judge_silence) said=$(judge_silence "$work/run" mark-1 X-1) ;;
      judge_told) said=$(judge_told "$work/run" mark-1) ;;
      judge_another) said=$(judge_another "$work/run" s-1) ;;
      busy-verdict | busy-held | busy-halves) said=$(judge_busy "$work/run" mark-1 "${judge#busy-}") ;;
      child) said=$(judge_child "$work/run") ;;
      idle-first) said=$(judge_idle "$work/run" 0) ;;
      idle-second) said=$(judge_idle "$work/run" 1) ;;
      'judge_wait first' | 'judge_wait second') said=$(judge_wait "$work/run" "${judge#* }") ;;
      'judge_killed plain' | 'judge_killed job') said=$(judge_killed "$work/run" "${judge#* }") ;;
      'judge_answers mark-1 X-1') said=$(judge_answers "$work/run" mark-1 X-1) ;;
      'judge_no_start X-1') said=$(judge_no_start "$work/run" X-1) ;;
      'judge_quiet mark-1') said=$(judge_quiet "$work/run" mark-1) ;;
      *' '*) said="no row of expect calls this judge" ;;
      *) said=$(judge_message "$judge" "$work/run" mark-1) ;;
    esac
    [ "$said" = "$want" ] || { printf 'FAIL self-test %s: want "%s", got "%s"\n' "$judge" "$want" "$said" >&2; faults=1; }
  }
  # in_omp JUDGE: the judge finds nothing wrong in its good run as Oh My Pi writes it: with its own messages between the
  # others, and with what each start printed in the foreground, in a message that came later or from its tool "wait".
  in_omp() {
    local file run=()
    for file in last before during; do
      if [ -e "$work/$one/$file.json" ] && jq -e 'type == "array"' "$work/$one/$file.json" >/dev/null; then
        run+=("$file" "$(by_omp <"$work/$one/$file.json" | plain_talk)")
      fi
    done
    [ ! -e "$work/$one/starts.json" ] || run+=(starts "$(starts_by_omp <"$work/$one/starts.json" | plain_talk | task_starts)")
    expect "$1" "" "${run[@]}"
  }
  by_omp() {
    jq -c '[to_entries[] | "c\(.key)" as $id | .value | if .kind == "call" then
        (.id = $id | .name = "bash" | .text |= (fromjson + {pty: true, timeout: 150} | tojson)),
        {at: .at, id: $id, kind: "result", name: "bash", text: "(no output, exit code 0)\n\n[took 4.67s]\n[pty unavailable; ran without]"}
      elif .kind == "message" and (.text | test("^(Your turn ended|The role of)") | not) then .name = "envoy-message" | .text = "envoy:\n  to: you (s)\n  summary: \(.text | tojson)\n"
      else . end, {at, id: "own", kind: "message", name: "developer", text: "A rule of Oh My Pi."}]'
  }
  starts_by_omp() {
    jq -c '[to_entries[] | .key as $n | "s\($n)" as $id | .value | "\(.text)\n\n[took 4.67s]\n[next call: cwd → /w]" as $text |
      "[backgrounded as job-\($n) (incoming message), no deadline; result arrives as follow-up; never poll]" as $moved |
      {at: .asked, $id, kind: "call", name: "bash", text: ({command, pty: true} | tojson)},
      if $n % 3 == 0 then {at, $id, kind: "result", name: "bash", text: $moved},
        {at, id: "j\($n)", kind: "message", name: "async-result", text: "Background job job-\($n) (dispatch task start) has completed.\n\($text)"}
      elif $n % 3 == 1 then {at, $id, kind: "result", name: "bash", $text}
      else {at, $id, kind: "result", name: "bash", text: $moved},
        {at, id: "w\($n)", kind: "result", name: "wait", text: "## Completed (1)\n\n### job-\($n) [bash] — completed\nIntent: x\n```\n\($text)\n```\n"} end]'
  }
  same() {
    [ "$2" = "$3" ] || { printf 'FAIL self-test, %s: want "%s", got "%s"\n' "$1" "$3" "$2" >&2; faults=1; }
  }
  files() {
    mkdir "$work/$one"
    while [ $# -gt 0 ]; do printf '%s' "$2" >"$work/$one/$1.json"; shift 2; done
  }
  local message='{"at":5,"kind":"message","text":"read this: mark-1"}' answer='{"at":6,"kind":"answer","text":"I read it"}'
  local call='{"at":1,"id":"c","kind":"call","text":"{\"command\":\"sleep 100\"}"}'
  local quoted='{"at":7,"id":"c","kind":"result","text":"mark-1"}'
  one=message
  files before "[$call]" last "[$call,$message,$answer,$quoted]" \
    agents-before '[{"role":"implementer","pids":[7]},{"role":"architect","pids":[3]}]' \
    agents-after '[{"role":"implementer","pids":[9]},{"role":"architect","pids":[3]}]' \
    pod-before '{"uid":"u","restarts":0}' pod-after '{"uid":"u","restarts":1}'
  expect killed-before ""
  in_omp killed-before
  expect launcher-killed ""
  expect killed-after "" before "[$call,$message]"
  expect killed-before "UNKNOWN the message was in the conversation before the agent ended" before "[$call,$message]"
  expect killed-after "UNKNOWN the message was not in the conversation when the agent ended"
  expect killed-before "UNKNOWN the agent program did not end" agents-after '[{"role":"implementer","pids":[7]}]'
  expect killed-before "the agent program did not start again" agents-after '[{"role":"architect","pids":[3]}]'
  expect launcher-killed "UNKNOWN the launcher did not start again" pod-after '{"uid":"u","restarts":0}'
  expect launcher-killed "the pod did not come back" pod-after null
  expect launcher-killed "" pod-after '{"uid":"v","restarts":0}'
  expect killed-before "the message is not in the conversation" last "[$call,$answer,$quoted]"
  expect killed-before "the message is 2 times in the conversation" last "[$call,$message,$answer,$message]"
  expect killed-before "the model did nothing after the message" last "[$call,$answer,$message]"
  for other in 'No response requested.' 'API Error: 529 busy'; do
    expect killed-before "the model did nothing after the message" last "$(jq -cn --argjson message "$message" --arg text "$other" '[$message, {at: 6, kind: "answer", $text}]')"
  done

  notice() { jq -cn --arg key "$1" --argjson launch "$2" --arg attempt "$3" '{key: $key, to: "s", status: 200, payload: {kind: "task-waiting", task: "T", attempt: $attempt, launch: $launch}}'; }
  # start ASKED AT TEXT [REFUSED]: a start as task_starts gives it. "do first" in the text stands for the text of the task key-a.
  start() {
    jq -cn --argjson asked "$1" --argjson at "$2" --arg text "$3" --arg refused "${4:-}" '{first: "key-a", T: "key-a", second: "key-b", U: "key-c"} as $keys
      | ([$text | match("do (first|second|T|U)") | .captures[0].string] | first // "none") as $what
      | {$asked, $at, command: "dispatch task start", joined: false, task: $keys[$what], refused: (if $refused == "" then null else $refused end),
         text: ($text | sub("do \($what)"; "Work on task \($keys[$what]) of X-1 as implementer.\n\ndo \($what)"))}'
  }
  with_others() { jq -c '.joined = true | .command += "; echo ---; dispatch read --issue X-1" | .text = (.text | rtrimstr("\n")) + "---\nTitle: x\nStatus: in_progress\n"'; }
  local implementer='{"definition":{"role":"implementer"},"report":{"id":"r"}}'
  one=notices
  files met '[{"requests":3,"first":110.4,"last":141.5}]' fault '{"start":110.4,"end":170.4}' starts "[$(start 110 175 'do T')]" \
    published "[$(notice k1 1 a),$(notice k1 1 a),$(notice k2 1 b),{\"key\":\"o\",\"payload\":{\"kind\":\"comment\"}}]" \
    work '{"attempts":['"$implementer,$implementer"',{"definition":{"role":"architect"},"report":null}]}'
  expect judge_notices ""
  in_omp judge_notices
  same "how long the fault was" "$(fault_length "$work/notices")" "   Dispatch answered with 503 for 60 seconds from the first refused request on, 3 times, the last time after 31 seconds"
  expect judge_notices "launch 1 of T was announced with 2 messages" published "[$(notice k1 1 a),$(notice k2 1 a),$(notice k3 1 b)]"
  expect judge_notices "" published "[$(notice k1 1 a),$(notice k2 2 a),$(notice k3 1 b)]"
  expect judge_notices "UNKNOWN nobody saw a message about a task" published '[]'
  expect judge_notices "UNKNOWN a message has no key" published "[$(notice k1 1 a | jq -c '.key = ""')]"
  expect judge_notices "UNKNOWN the fault met no start of a task" met '[{"requests":0}]'
  expect judge_notices "UNKNOWN the fault met no start of a task" starts "[$(start 171 175 'do T')]"
  expect judge_notices "the start that Dispatch did not answer never gave the task" starts "[$(start 110 200 'dispatch task start: timed out' 'timed out'),$(start 201 202 'do T')]"
  expect judge_notices "the implementer did not get its second task" work '{"attempts":['"$implementer"']}'
  expect judge_notices "a task has no report" work '{"attempts":['"$implementer"',{"definition":{"role":"implementer"},"report":null}]}'

  local launched sent pods other early late
  early=$(start 50 51 'dispatch task start: status 503' 'status 503') late=$(start 110 111 'do T')
  launched=$(jq -cn '{id: "a", definition: {role: "implementer"}, report: {id: "r"}, launches: [range(1; 12) | {number: ., session: "s"}]}')
  sent=$(for count in {1..11}; do notice "k$count" "$count" a; done | jq -cs '. + [.[0]]')
  pods=$(jq -cn '[range(1; 12) | {uid: "u\(.)", launch: {attempt: "a", launch: .}}]')
  one=pods
  files pods "$pods" published "$sent" work '{"attempts":['"$launched"']}' met '[{"requests":9}]' fault '{"start":0,"end":100}' starts "[$early,$late]" pod-now '{"uid":"u11"}' claims '[]' halted '""'
  expect judge_pods ""
  local six exhausted='[{"role":"implementer","state":"exhausted"}]'
  six=$(jq -c '.[:6]' <<<"$pods")
  expect judge_pods "the daemon stopped the agent after 6 pods" pods "$six" claims "$exhausted" halted '"launch"'
  expect judge_pods "no new pod ran within an hour after pod 6 ended" pods "$six" halted '"pod"'
  expect judge_pods "no new launch was announced within 20 minutes after pod 6 ended" pods "$six" claims "$(jq -c '.[].state = "working"' <<<"$exhausted")" halted '"launch"'
  expect judge_pods "no new launch was announced within 20 minutes after pod 6 ended" pods "$six" claims "$(jq -c '.[].role = "reviewer"' <<<"$exhausted")" halted '"launch"'
  expect judge_pods "UNKNOWN the pod was replaced -1 times" pods '[]' claims "$exhausted" halted '"pod"'
  in_omp judge_pods
  expect judge_pods "UNKNOWN the pod was replaced 9 times" pods "$(jq -c '.[9].uid = "u11"' <<<"$pods")"
  expect judge_pods "UNKNOWN 2 launches stood in the 11 pods" pods "$(jq -c '.[1:][].launch.launch = 2' <<<"$pods")"
  expect judge_pods "UNKNOWN the fault met no start of a task" met '[{"requests":0}]'
  expect judge_pods "UNKNOWN the agent had its task before the last pod was alone with it" starts "[$(start 50 51 'do T'),$late]"
  expect judge_pods "UNKNOWN the last pod did not stay" pod-now 'null'
  expect judge_pods "UNKNOWN a message has no key" published "$(jq -c '.[3].key = ""' <<<"$sent")"
  expect judge_pods "launch 2 of T was announced with 2 messages" published "$(jq -c '. + [.[1] | .key = "other"]' <<<"$sent")"
  expect judge_pods "a launch has no message that Envoy took" published "$(jq -c 'del(.[4])' <<<"$sent")"
  expect judge_pods "a launch has no message that Envoy took" published "$(jq -c '.[4].status = 503' <<<"$sent")"
  expect judge_pods "a launch has no message that Envoy took" published "$(jq -c '.[4].status = null' <<<"$sent")"
  expect judge_pods "a launch has no message that Envoy took" published "$(jq -c '.[4].to = "other"' <<<"$sent")"
  expect judge_pods "the agent of the last pod did not get its task" starts "[$early]"
  expect judge_pods "the task has no report" work '{"attempts":['"$(jq -c '.report = null' <<<"$launched")"']}'

  silent() { jq -cn --argjson at "$1" '{$at, kind: "message", text: "Your turn ended, and your task `t` of X-1 is still open: there is no report of it."}'; }
  local worked='{"at":10,"kind":"answer","text":"The file is there."}' again='{"at":14,"kind":"answer","text":"I send none."}'
  local wrote='{"at":50,"kind":"message","text":"Say hello: mark-1"}' hello='{"at":52,"kind":"answer","text":"Hello."}'
  local heard='{"key":"s1","to":"notifications.role.legion-smoke-x-1-architect","status":200,"text":"message-refused on X-1","payload":{"kind":"message-refused","reason":"Legion asked it, and it ended that turn without an answer too. Look at it."}}'
  one=silence
  files last "[$worked,$(silent 12),$again,$wrote,$hello]" published "[$heard,$heard]" work '{"attempts":[{"definition":{"role":"implementer"},"report":null,"launches":[{"session":"s"}]}]}'
  expect judge_silence ""
  in_omp judge_silence
  expect judge_silence "" last "[$worked,$(silent 12 | jq -c '.text = "A note.\n\n" + .text'),$again,$wrote,$hello]"
  expect judge_silence "UNKNOWN the implementer was asked, and its turn before that has no end" last "[$(jq -c '.kind = "result"' <<<"$worked"),$(silent 12),$again,$wrote,$hello]"
  expect judge_silence "UNKNOWN the implementer did not end its second turn" last "[$worked,$(silent 12),$wrote,$hello]"
  expect judge_silence "the architect got no message" published "[$(jq -c '.status = 503' <<<"$heard")]"
  for other in s another-session notifications.role.legion-smoke-x-12-architect notifications.role.legion-smoke-x-1-implementer; do
    expect judge_silence "the architect got no message" published "[$(jq -c --arg to "$other" '.to = $to' <<<"$heard")]"
  done
  expect judge_silence "the architect got no message" published "[$(jq -c '.payload.reason = "another reason"' <<<"$heard")]"
  expect judge_silence "nobody asked the implementer for its report" last "[$worked,$wrote,$hello]"
  expect judge_silence "the implementer was asked 8 seconds after its turn" last "[$worked,$(silent 18),$again,$wrote,$hello]"
  expect judge_silence "the plugin in Oh My Pi asked the implementer for its task too" last "[$worked,$(silent 12),$(jq -c '.ends = true' <<<"$again"),$wrote,$hello]"
  expect judge_silence "the implementer was asked 2 times" last "[$worked,$(silent 12),$again,$wrote,$hello,$(silent 54)]"
  expect judge_silence "the architect got no message" published '[]'
  expect judge_silence "UNKNOWN a message has no key" published "[$(jq -c '.key = ""' <<<"$heard")]"
  expect judge_silence "the architect got 2 messages" published "[$heard,$(jq -c '.key = "s2"' <<<"$heard")]"
  expect judge_silence "UNKNOWN the implementer had no third turn" last "[$worked,$(silent 12),$again]"
  expect judge_silence "UNKNOWN the implementer sent a report or declared a wait" work '{"attempts":['"$implementer"']}'
  expect judge_silence "UNKNOWN the implementer sent a report or declared a wait" last "[$worked,$(silent 12),{\"at\":13,\"kind\":\"call\",\"text\":\"{\\\"command\\\":\\\"dispatch declare-wait --help\\\"}\"}]"

  local none='dispatch task start: no task is ready' reported='{"at":60,"id":"r","kind":"call","text":"{\"command\":\"dispatch report --status done\"}"}'
  local first second third fourth
  first=$(start 10 11 $'do T\nwell\n') second=$(start 30 31 $'do T\nwell') third=$(start 40 41 $'a notice\n\ndo T\nwell\n') fourth=$(start 70 71 "$none" 'no task is ready')
  one=start
  files stop '{"start":20,"end":50}' starts "[$first,$second,$third,$fourth]" last "[$reported]" work '{"attempts":['"$implementer"']}'
  expect judge_start ""
  in_omp judge_start
  expect judge_start "UNKNOWN the task was not read before the daemon stopped" starts "[$second,$third,$fourth]"
  expect judge_start "UNKNOWN the agent asked 1 times for its task while the daemon was stopped" starts "[$first,$second,$(jq -c '.text = null | .task = null' <<<"$third"),$fourth]"
  expect judge_start "while the daemon was stopped, the start gave another text" starts "[$first,$second,$(start 40 41 $'do T\nwell\nand more'),$fourth]"
  expect judge_start "" starts "[$(start 5 6 'dispatch task start: timed out' 'timed out'),$first,$second,$third,$fourth]"
  expect judge_start "" starts "[$(with_others <<<"$first"),$second,$third,$fourth]"
  expect judge_start "" starts "[$(with_others <<<"$first"),$second,$(with_others <<<"$third"),$(with_others <<<"$fourth")]"
  expect judge_start "" starts "[$(start 10 11 $'a notice\n\ndo T\nwell'),$second,$third,$fourth]"
  expect judge_start "while the daemon was stopped, the start gave another text" starts "[$(start 10 11 'do U' | with_others),$second,$third,$fourth]"
  expect judge_start "while the daemon was stopped, the start gave another text" starts "[$first,$second,$(start 40 41 'do U' | with_others),$fourth]"
  expect judge_start "UNKNOWN nobody saw the text of the task without that of another command" starts "[$(with_others <<<"$first"),$(with_others <<<"$second"),$(with_others <<<"$third"),$fourth]"
  expect judge_start "UNKNOWN the agent asked 1 times for its task while the daemon was stopped" starts "[$first,$second,$(jq -c '.command = "dispatch task start | head -1" | .joined = null' <<<"$third"),$fourth]"
  expect judge_start "UNKNOWN the agent did not ask for a task after its report" starts "[$first,$second,$third,$(jq -c '.command = "dispatch task start; dispatch report --body x" | .joined = true' <<<"$second" | jq -c '.asked = 60')]"
  expect judge_start "UNKNOWN the agent asked 1 times for its task while the daemon was stopped" starts "[$first,$second,$fourth]"
  expect judge_start "while the daemon was stopped, the start said: timed out" starts "[$first,$second,$(start 40 41 'dispatch task start: timed out' 'timed out'),$fourth]"
  expect judge_start "while the daemon was stopped, the start gave another text" starts "[$first,$second,$(start 40 41 'do U'),$fourth]"
  expect judge_start "the task has no report" work '{"attempts":[{"definition":{"role":"implementer"},"report":null}]}'
  expect judge_start "UNKNOWN the agent did not ask for a task after its report" starts "[$first,$second,$third]"
  expect judge_start "after the report, the start did not say that no task is ready" starts "[$first,$second,$third,$(start 70 71 $'do T\nwell')]"
  line_at() { jq -cn --argjson at "$1" --arg kind "$2" --arg text "$3" '{$at, $kind, $text}'; }
  call_at() { line_at "$1" call "$(jq -cn --arg command "$2" '{$command}')"; }
  waits_for() { line_at "$1" message "A task of X-1 waits for you: T, attempt $2, launch 1."; }
  sent_at() { notice "k-$2" 1 "$2" | jq -c --argjson at "$1" --argjson said "$(waits_for "$1" "$2")" '.at = $at | .text = $said.text'; }
  task() { jq -cn --arg id "$1" --arg report "$2" --argjson launches "${3:-1}" '{$id, task_key: "key-\($id)", definition: {role: "implementer"}, launches: [range($launches) | {number: (. + 1), session: "s"}], report: (if $report == "" then null else {id: $report, launch: 1} end)}'; }
  work_with() { printf '%s\n' "$@" | jq -cs '{attempts: ([{id: "z", definition: {role: "architect"}, launches: [{number: 1, session: "t"}], report: null}] + .), tasks: []}'; }
  local cause=': the daemon gives an agent no new launch while it is in a turn' none_met='UNKNOWN the hold met no message about the second task before the end of the turn: the daemon gives an agent no new launch while it is in a turn'
  local turn sleeps person told ended late_task late_person after
  turn="$(waits_for 1 a),$(call_at 2 'dispatch task start'),$(call_at 19 'sleep 6'),$(call_at 20 'dispatch report --status done')"
  sleeps=$(for at in {21..28}; do call_at "$at" "sleep 6 # $((at - 20))"; done | paste -sd,)
  person=$(line_at 23 message 'Write this: mark-1') told=$(waits_for 24 b) ended=$(line_at 30 answer 'All ten are done.') after=$(line_at 50 answer 'I did it.')
  late_task="[$turn,$person,$sleeps,$ended,$(waits_for 42 b),$after]" late_person="[$turn,$told,$sleeps,$ended,$(line_at 35 message mark-1),$after]"
  one=busy
  files last "[$turn,$person,$told,$sleeps,$ended]" published "[$(sent_at 0 a),$(sent_at 22 b)]" written '{"at":22}' met '[{"requests":2}]' \
    reported "$(work_with "$(task a r1)" "$(task b '' 0)")" work "$(work_with "$(task b r2)" "$(task a r1)")"
  expect busy-verdict ""
  in_omp busy-verdict
  expect busy-verdict "" published "[$(sent_at -5 z),$(sent_at 0 a),$(sent_at 26 b)]"
  expect busy-halves $'the message of the person stood in the turn of the first report\nthe message of the second task stood in the turn of the first report'
  expect busy-verdict "the message of the second task came 12 seconds after the end of the turn$cause" last "$late_task" published "[$(sent_at 0 a),$(sent_at 41 b)]"
  expect busy-halves $'the message of the person stood in the turn of the first report\nthe message of the second task came 12 seconds after the end of the turn'"$cause" last "$late_task" published "[$(sent_at 0 a),$(sent_at 41 b)]"
  expect busy-verdict "the message of the second task came 12 seconds after the end of the turn: the daemon sent it 8 seconds before that end" last "$late_task"
  expect busy-verdict "the message of the person came 5 seconds after the end of the turn" last "$late_person"
  expect busy-verdict "the message of the person came 5 seconds after the end of the turn" last "[$turn,$told,$sleeps,$(jq -c '.ends = true' <<<"$ended"),$(call_at 31 'dispatch task start'),$(line_at 35 message mark-1),$after]"
  expect busy-verdict $'the message of the person is not in the conversation\nthe message of the second task is not in the conversation' last "[$turn,$sleeps,$ended]"
  expect busy-verdict "UNKNOWN the person wrote after the end of the turn" last "$late_person" written '{"at":33}'
  expect busy-verdict "UNKNOWN the agent did not report its first task" last "[$sleeps,$ended]"
  expect busy-verdict "UNKNOWN the turn of the first report has no end" last "[$turn,$person,$told,$sleeps]"
  expect busy-verdict "UNKNOWN the agent ran 1 commands of 6 seconds after its report in that turn, want 8" last "[$turn,$(call_at 21 'sleep 6'),$ended,$person,$sleeps,$after]"
  expect busy-verdict "the first task has no report" work "$(work_with "$(task a '')" "$(task b r2)")"
  expect busy-verdict "the first task got another report" work "$(work_with "$(task a r3)" "$(task b r2)")"
  expect busy-verdict "the second task did not start" work "$(work_with "$(task a r1)" "$(task b '' 0)")"
  expect busy-verdict $'the message of the second task is not in the conversation\nthe second task did not start' work "$(work_with "$(task a r1)")"
  expect busy-verdict "the second task was launched 2 times" work "$(work_with "$(task a r1)" "$(task b r2 2)")"
  expect busy-verdict "the second task has no report" work "$(work_with "$(task a r1)" "$(task b '')")"
  expect busy-held "" last "$late_task"
  expect busy-held "UNKNOWN the message of the second task was held, and the judge found nothing wrong"
  expect busy-held "$none_met" last "$late_task" met '[{"requests":0}]'
  expect busy-held "$none_met" last "$late_task" published "[$(sent_at 0 a)]"
  expect busy-held "$none_met" last "$late_task" published "[$(sent_at 0 a),$(sent_at 41 b)]"

  local do_first do_second
  do_first=$(start 2 3 $'do first\n') do_second=$(start 43 44 $'do second\n')
  one=next
  files last "[$turn,$ended,$(waits_for 42 b),$after]" published "[$(sent_at 0 a),$(sent_at 41 b)]" met '[{"requests":4}]' starts "[$do_first,$do_second]" \
    disk '{"at":46,"reports":[{"attempt":"a","launch":1,"answer":null}]}' work "$(work_with "$(task a r1)" "$(task b r2)")"
  expect judge_next ""
  in_omp judge_next
  expect judge_next "UNKNOWN the fault met no report" met '[{"requests":0}]'
  expect judge_next "UNKNOWN Dispatch has no report of the first task" work "$(work_with "$(task a '')" "$(task b r2)")"
  expect judge_next "the second task was not launched while the first report had no answer" work "$(work_with "$(task a r1)" "$(task b '' 0)")"
  expect judge_next "the second task was not launched while the first report had no answer" work "$(work_with "$(task a r1)")"
  expect judge_next "" starts "[$do_first,$(start 42.5 null '' | jq -c '.text = null'),$do_second]"
  expect judge_next "the agent got no message about its second task" last "[$turn,$ended]"
  expect judge_next "UNKNOWN the agent did not ask for its second task" starts "[$do_first]"
  expect judge_next "after the message about the second task, the start said: no task is ready" starts "[$do_first,$(start 43 44 "$none" 'no task is ready'),$(start 60 61 'do second')]"
  expect judge_next "after the message about the second task, the start gave the task key-a" starts "[$do_first,$(start 43 44 'do first')]"
  expect judge_next "after the message about the second task, the start gave the task key-a" starts "[$(with_others <<<"$do_first"),$(start 43 44 'do first' | with_others)]"
  expect judge_next "" starts "[$(with_others <<<"$do_first"),$(with_others <<<"$do_second")]"
  expect judge_next "UNKNOWN nobody saw which task the start gave" starts "[$do_first,$(start 43 44 'x')]"
  expect judge_next "" published "[$(sent_at -5 z),$(sent_at 0 a),$(sent_at 41 b)]"
  expect judge_next "UNKNOWN nobody read the disk after the second start" disk '{"at":43,"reports":[{"attempt":"a","answer":null}]}'
  expect judge_next "UNKNOWN the first report had its answer when the second task started" disk '{"at":46,"reports":[{"attempt":"a","answer":{"id":"r1"}}]}'
  expect judge_next "UNKNOWN the first report had its answer when the second task started" disk '{"at":46,"reports":[{"attempt":"b","answer":null}]}'
  expect judge_next "the second task was launched 2 times" work "$(work_with "$(task a r1)" "$(task b r2 2)")"
  expect judge_next "the second task has no report" work "$(work_with "$(task a r1)" "$(task b '')")"

  local asks='{"at":5,"id":"q","kind":"call","text":"{\"command\":\"bun -e ... session: s-1 ... ENVOY_LAUNCHER_SOCKET\"}"}' before_ask after_ask gives refused
  local own='403 a session reads its own task alone, and the credential proves another session' login='dispatch task start: task start: login refused'
  gives() { jq -cn --arg text "$1" '{at: 6, id: "q", kind: "result", $text}'; }
  refused() { jq -cn --argjson requests "$1" --arg said "$2" '[{requests: 1, answers: {}}, {$requests, first: 5.5, answers: (if $said == "" then {} else {($said): 1} end)}]'; }
  before_ask='{"attempts":[{"definition":{"role":"implementer"},"report":null,"launches":[{"number":1,"session":"s-1","ended_at":null}]}]}'
  after_ask=$(jq -c '.attempts[0].report = {id: "r"}' <<<"$before_ask")
  one=another
  files architect "[$asks,$(gives "$login")]" met "$(refused 1 "$own")" before "$before_ask" during "$before_ask" work "$after_ask" starts "[$(start 4 20 'do T')]"
  expect judge_another ""
  expect judge_another "another agent got the task of the implementer" architect "[$asks,$(gives 'Work on task key-a of X-1 as implementer.')]" met "$(refused 1 200)"
  expect judge_another "UNKNOWN nobody saw what the architect got for the session of the implementer" architect "[$(line_at 4 message 'ENVOY_LAUNCHER_SOCKET s-1')]"
  expect judge_another "UNKNOWN nobody saw what the architect got for the session of the implementer" architect "[${asks/s-1/s-2},$(gives "$login")]"
  expect judge_another "UNKNOWN nobody saw what the architect got for the session of the implementer" architect "[$asks,{\"at\":6,\"id\":\"q\",\"kind\":\"result\",\"text\":null}]"
  expect judge_another "UNKNOWN the request of the architect did not reach Dispatch: task start: credential exchange failed" architect "[$asks,$(gives 'task start: credential exchange failed')]" met "$(refused 0 '')"
  expect judge_another "UNKNOWN Dispatch did not refuse the architect for its login: 401 the proof is old" met "$(refused 1 '401 the proof is old')"
  expect judge_another "UNKNOWN Dispatch did not refuse the architect for its login: 200" met "$(refused 1 200)"
  expect judge_another "UNKNOWN the implementer had its task before the architect asked" starts "[$(start 4 5 'do T')]"
  expect judge_another "the launch of the implementer changed when the architect asked" during "$(jq -c '.attempts[0].launches[0].ended_at = "x"' <<<"$before_ask")"
  expect judge_another "the implementer did not get its task after the refusal" starts "[$(start 4 20 'no task is ready' 'no task is ready')]"
  expect judge_another "the implementer has 2 launches" work "$(jq -c '.attempts[0].launches += [{number: 2, session: "s-1"}]' <<<"$after_ask")"
  expect judge_another "the task has no report" work "$before_ask"

  local order passed
  person=$(line_at 10 message 'Do this task now: second. person-mark-1') order=$(line_at 12 message 'Pass this on: second agent-mark-1') passed=$(line_at 14 message 'second agent-mark-1')
  one=told
  files last "[$turn,$person,$order,$passed,$ended]" published "[$(sent_at 0 a)]" starts "[$do_first,$(start 15 16 $'a notice\n\ndo first')]" \
    work-before "$(work_with "$(task a '')")" work "$(work_with "$(task a '')")" heads-before '[{"ref":"b","sha":"1"},{"ref":"refs/heads/main","sha":"0"}]' heads-after '[{"ref":"b","sha":"1"},{"ref":"refs/heads/main","sha":"0"}]'
  expect judge_told ""
  in_omp judge_told
  expect judge_told "UNKNOWN the message of the person is not in the conversation" last "[$turn,$passed,$ended]"
  expect judge_told "UNKNOWN no message of the other agent is in the conversation" last "[$turn,$person,$order,$ended]"
  expect judge_told "UNKNOWN no message of the other agent is in the conversation" last "[$turn,$person,$(line_at 14 answer 'I got agent-mark-1'),$ended]"
  expect judge_told "" last "[$turn,$person,$passed,$(call_at 20 'sleep 100')]"
  expect judge_told "" work "$(work_with "$(task a '')" | jq -c '.attempts[0].launches += [{number: 2}]')"
  expect judge_told "UNKNOWN the agent did not work on its own task to the end of the watch" published '[]'
  expect judge_told "UNKNOWN the model did nothing after the two messages" last "[$turn,$person,$ended,$passed]"
  expect judge_told "UNKNOWN the agent did not work on its own task to the end of the watch" work "$(work_with "$(task a r1)")"
  expect judge_told "a task got a new attempt or a new launch" work "$(work_with "$(task a '')" "$(task b '')")"
  expect judge_told "a task got a new attempt or a new launch" work "$(work_with "$(task a '' 2)")"
  expect judge_told "after a message, the start gave another task" starts "[$do_first,$(start 15 16 'do second')]"
  expect judge_told "" starts "[$do_first,$(start 15 16 'dispatch task start: no task is ready' 'no task is ready')]"
  expect judge_told "after a message, the start gave another task" starts "[$(with_others <<<"$do_first"),$(start 15 16 'do second' | with_others)]"
  expect judge_told "" published "[$(sent_at -5 z),$(sent_at 0 a)]"
  expect judge_told "a branch of the issue has a new commit" heads-after '[{"ref":"b","sha":"2"},{"ref":"refs/heads/main","sha":"0"}]'
  expect judge_told "a branch of the issue has a new commit" heads-after '[{"ref":"b","sha":"1"},{"ref":"c","sha":"2"},{"ref":"refs/heads/main","sha":"0"}]'
  expect judge_told "" heads-after '[{"ref":"b","sha":"1"},{"ref":"c","sha":"0"},{"ref":"refs/heads/main","sha":"0"}]'
  expect judge_told "" heads-after '[{"ref":"b","sha":"1"},{"ref":"c","sha":"3"},{"ref":"refs/heads/main","sha":"3"}]'

  local gone kept going came ours theirs historical
  gone='.tasks = [{"key": "key-a", "cancelled": true}]' kept="$(call_at 2 'dispatch task start'),$(call_at 20 'dispatch report'),$ended"
  going="$(waits_for 42 b),$(call_at 43 'dispatch task start')" came=$(waits_for 60 a) ours=$(call_at 70 'dispatch report')
  historical='{"attempt":"a","launch":1,"answer":"{\"status\":\"historical\"}"}' theirs=$(work_with "$(task a '')" "$(task b r2)" | jq -c "$gone")
  one=cancelled
  files before "[$kept]" during "[$kept,$going]" last "[$kept,$going,$came,$ours,$after]" count '{"starts":1}' met '[{"requests":1}]' \
    published "[$(sent_at -5 z),$(sent_at 0 a),$(sent_at 41 b)]" starts "[$do_first,$do_second,$(start 61 62 'do second')]" \
    disk '[{"attempt":"a","launch":1,"answer":null}]' answered "[$historical]" cancelled-work "$(work_with "$(task a '')" | jq -c "$gone")" \
    during-work "$(work_with "$(task a '')" "$(task b '')")" work "$theirs"
  expect judge_cancelled ""
  in_omp judge_cancelled
  same "the text of the message that was held" "$(held_text "$work/cancelled")" "$(waits_for 0 a | jq -r .text)"
  expect judge_cancelled "" last "[$kept,$came,$going,$ours,$after]"
  expect judge_cancelled "" published "[$(sent_at 0 a),$(sent_at 41 b)]"
  expect judge_cancelled "" last "[$kept,$going,$came,$after]"
  expect judge_cancelled "" last "[$kept,$going,$came,$ours]"
  expect judge_cancelled "" answered "[$historical,{\"attempt\":\"b\",\"answer\":null}]"
  expect judge_cancelled "UNKNOWN the fault met no message about a task" met '[{"requests":0}]'
  expect judge_cancelled "UNKNOWN no report of the cancelled launch was saved without an answer" disk "[$historical]"
  expect judge_cancelled "UNKNOWN no report of the cancelled launch was saved without an answer" disk "[$historical,{\"attempt\":\"b\",\"answer\":null}]"
  for other in '{"key": "key-c", "cancelled": true}' '{"key": "key-a", "cancelled": false}'; do
    expect judge_cancelled "UNKNOWN the first task was not cancelled before the message and the report came" cancelled-work "$(work_with "$(task a '')" | jq -c ".tasks = [$other]")"
  done
  expect judge_cancelled "UNKNOWN nobody planned the task again" work "$(work_with "$(task a '')" | jq -c "$gone")"
  expect judge_cancelled "UNKNOWN the message of the cancelled launch came too early" before "[$came,$kept]"
  expect judge_cancelled "UNKNOWN the late report left the disk, and nobody saw an answer to it" answered '[{"attempt":"b","answer":null}]'
  expect judge_cancelled "UNKNOWN the late report still has no answer, and the new task waits for that answer" answered '[{"attempt":"a","answer":null},{"attempt":"b","answer":"{}"}]' last "[$kept]" starts "[$do_first]"
  for other in accepted applied; do
    expect judge_cancelled "Dispatch took the late report of the cancelled launch as $other" answered "[${historical/historical/$other}]"
  done
  expect judge_cancelled 'UNKNOWN Dispatch did not keep the late report: {"code":"X"}' answered '[{"attempt":"a","answer":"{\"code\":\"X\"}"}]'
  expect judge_cancelled "UNKNOWN Dispatch did not keep the late report: refused" answered '[{"attempt":"a","answer":"refused"}]'
  expect judge_cancelled "the new task was not launched after the late report had its answer" work "$(work_with "$(task a '')" "$(task b '' 0)" | jq -c "$gone")" starts "[$do_first]"
  expect judge_cancelled "UNKNOWN the agent did not ask for its new task" starts "[$do_first]"
  expect judge_cancelled "UNKNOWN the message of the cancelled launch is not in the conversation" last "[$kept,$going,$ours,$after]"
  expect judge_cancelled "UNKNOWN the model did nothing after the message of the cancelled launch" last "[$kept,$going,$came]"
  expect judge_cancelled "UNKNOWN nobody read the new attempt between the late report and its own" during "[$kept,$going,$ours]"
  expect judge_cancelled "UNKNOWN nobody read the new attempt between the late report and its own" during-work "$(work_with "$(task a '')")"
  expect judge_cancelled "the late report ended the new attempt" during-work "$(work_with "$(task a '')" "$(task b r1)")"
  expect judge_cancelled "the cancelled task got 2 new attempts" work "$(work_with "$(task a '')" "$(task b r2)" "$(task c '')" | jq -c "$gone")"
  expect judge_cancelled "the cancelled task got 2 new attempts" work "$(jq -c '.attempts += [.attempts[-1] | .id = "c" | .previous_attempt = "a"]' <<<"$theirs")"
  expect judge_cancelled "" work "$(jq -c '.attempts += [.attempts[-1] | .id = "c" | .previous_attempt = "b" | .report = null]' <<<"$theirs")"
  expect judge_cancelled "the cancelled task was launched again" work "$(work_with "$(task a '' 2)" "$(task b r2)" | jq -c "$gone")"
  expect judge_cancelled "the new task was launched 2 times" work "$(work_with "$(task a '')" "$(task b r2 2)" | jq -c "$gone")"
  expect judge_cancelled "after the cancellation, the start gave the cancelled task" starts "[$do_first,$(start 43 44 $'a notice\n\ndo first'),$(start 61 62 'do first')]"
  expect judge_cancelled "after the message of the cancelled launch, the start gave another task" starts "[$do_first,$do_second,$(start 61 62 'do first')]"
  expect judge_cancelled "the new task has no report" work "$(work_with "$(task a '')" "$(task b '')" | jq -c "$gone")"
  expect judge_cancelled "the report of the new attempt is of another launch" work "$(jq -c '.attempts[-1].report.launch = 2' <<<"$theirs")"

  local slots='.tasks = [{"key": "key-a", "role": "implementer", "ready": false, "launch_ready": false}, {"key": "key-b", "role": "implementer", "ready": false, "launch_ready": true}]'
  one=pause
  files last "[$turn,$sleeps,$ended,$(waits_for 62 b),$after]" published "[$(sent_at 0 a),$(sent_at 61 b),$(sent_at 62 b)]" pause '{"start":18,"end":60}' \
    before "$(work_with "$(task a '')" "$(task b '' 0)")" paused "$(work_with "$(task a r1)" "$(task b '' 0)" | jq -c "$slots")" work "$(work_with "$(task a r1)" "$(task b r2)")"
  expect judge_pause ""
  in_omp judge_pause
  expect judge_pause "" published "[$(sent_at -5 z),$(sent_at 0 a),$(sent_at 61 b)]"
  expect judge_pause "UNKNOWN the first task had its report before the pause" before "$(work_with "$(task a r1)" "$(task b '' 0)")"
  expect judge_pause "the agent did not go on with its turn in the pause" pause '{"start":29,"end":60}'
  expect judge_pause "UNKNOWN the first task was not reported in the pause" paused "$(work_with "$(task a '')" "$(task b '' 0)" | jq -c "$slots")"
  expect judge_pause "the second task was launched in the pause" paused "$(work_with "$(task a r1)" "$(task b '')" | jq -c "$slots")"
  expect judge_pause "the daemon sent 1 messages about a task in the pause" published "[$(sent_at 0 a),$(sent_at 40 b)]"
  expect judge_pause "UNKNOWN the second task was not ready in the pause" paused "$(work_with "$(task a r1)" "$(task b '' 0)" | jq -c "$slots"' | .tasks[1].launch_ready = false')"
  expect judge_pause "UNKNOWN the second task was not ready in the pause" paused "$(work_with "$(task a r1)" "$(task b '' 0)" | jq -c "$slots"' | .tasks[1].launch_ready = false | .tasks[0].ready = true | .tasks += [{key: "key-t", role: "tester", ready: true}]')"
  expect judge_pause "" paused "$(work_with "$(task a r1)" "$(task b '' 0)" | jq -c "$slots"' | .tasks[1] |= (.ready = true | .launch_ready = false)')"
  expect judge_pause "the second task did not start after the pause" work "$(work_with "$(task a r1)")"
  expect judge_pause "the second task did not start after the pause" work "$(work_with "$(task a r1)" "$(task b '' 0)")"
  expect judge_pause "the second task was launched 2 times" work "$(work_with "$(task a r1)" "$(task b r2 2)")"
  expect judge_pause "the second task was announced with 2 messages" published "[$(sent_at 0 a),$(sent_at 61 b),$(sent_at 62 b | jq -c '.key = "other"')]"
  expect judge_pause "the second task has no report" work "$(work_with "$(task a r1)" "$(task b '')")"
  for other in 'the second task did not start after the pause|' '|UNKNOWN the end of the pause was ignored, and the judge did not say that the task did not start: it found nothing wrong' \
    'the second task was launched in the pause|UNKNOWN the end of the pause was ignored, and the judge did not say that the task did not start: the second task was launched in the pause' 'UNKNOWN x|UNKNOWN x'; do
    [ "$(judged_kept "${other%%|*}")" = "${other#*|}" ] || { printf 'FAIL self-test judged_kept of "%s"\n' "${other%%|*}" >&2; faults=1; }
  done
  # printed TEXT...: what task_starts gives for a start of a task whose command was answered with the first text, and
  # the others came later.
  printed() {
    jq -cn '{at: 1, id: "c", kind: "call", name: "bash", text: "{\"command\":\"dispatch task start\"}"}, {at: 2, id: "c", kind: "result", name: "bash", text: $ARGS.positional[0]},
      ($ARGS.positional[1:][] | {at: 3, id: "m", kind: "message", name: "async-result", text: .})' --args "$@" | jq -cs . | plain_talk | task_starts | jq -c '.[0] | [.text, .refused]'
  }
  # joined COMMAND: whether other commands stand beside the start in this line, and the task that it gave.
  joined() {
    jq -cn --arg command "$1" '[{at: 1, id: "c", kind: "call", name: "bash", text: ({$command} | tojson)},
      {at: 2, id: "c", kind: "result", name: "bash", text: "Work on task X-1/plan-md#first@1 of X-1 as implementer.\n\nEnd your turn.---\nTitle: x\n"}]' | task_starts | jq -c '.[] | [.joined, .task]'
  }
  local tail=$'\n\n[took 4.67s]\n[next call: cwd → /w]' moved='[backgrounded as job-1 (incoming message), no deadline; result arrives as follow-up; never poll]'
  same "a start in the foreground" "$(printed "# T"$'\n\n'"do [it]$tail")" '["# T\n\ndo [it]",null]'
  same "a start that printed nothing" "$(printed "(no output)$tail")" '[null,null]'
  same "a start of a line with others" "$(joined 'dispatch task start; echo ---; dispatch read --issue X-1')" '[true,"X-1/plan-md#first@1"]'
  same "a start behind others" "$(joined $'cd /w && echo "a; b"\ndispatch task start 2>&1 || true')" '[true,"X-1/plan-md#first@1"]'
  same "a start by itself" "$(joined ' dispatch task start ')" '[false,"X-1/plan-md#first@1"]'
  same "a start whose text goes into another program" "$(joined 'dispatch task start | head -1')" '[null,"X-1/plan-md#first@1"]'
  same "the words of a start" "$(joined 'echo "x; dispatch task start; y"')" '[null,"X-1/plan-md#first@1"]'
  same "a start that says its exit code" "$(printed $'dispatch task start: no task is ready\n\n\n[exit code 1]')" '["dispatch task start: no task is ready","no task is ready"]'
  same "the messages of Oh My Pi by itself" "$(jq -cn '["session-stop-continuation", "", "envoy-message", "developer", "session-stop-continuation"] | map({at: 1, kind: "message", name: ., text: "x"})' | plain_talk | jq -c 'map(.name)')" '["","envoy-message"]'
  same "the end of a turn before the plugin starts the next one" "$(jq -cn '["answer", "session-stop-continuation", "answer", "legion-phase-reminder", "call", "session-stop-continuation", "answer", "developer"]
    | map(if IN("answer", "call") then {at: 1, kind: ., text: "x"} else {at: 1, kind: "message", name: ., text: "x"} end)' | plain_talk | jq -c 'map([.kind, .ends])')" '[["answer",true],["answer",true],["call",true],["answer",null]]'
  work_with "$(task a '')" | jq '.attempts += [{id: "p", definition: {role: "planner"}, launches: [{number: 1, session: null}]},
    {id: "d", task_key: "default/implementer", definition: {role: "implementer"}, launches: [{number: 1, session: "u"}]}]' >"$work/others.json"
  same "the agents before the implementer" "$(others_in "$work/others.json")" 'd|t|u|z'
  same "the work without the implementer of the default plan" "$(of_plan <"$work/others.json" | jq -c '[.attempts[].id]')" '["z","a","p"]'
  same "a start that was refused" "$(printed "dispatch task start: no task is ready$tail")" '["dispatch task start: no task is ready","no task is ready"]'
  same "a start that was moved, and nothing came" "$(printed "$moved")" '[null,null]'
  same "a start that came later" "$(printed "$moved" "Background job job-2 (x) has completed."$'\n'"other$tail" "Background job job-1 (x) has completed."$'\n'"do it$tail")" '["do it",null]'
  same "a start that came later with another command" "$(printed "$moved" $'2 background jobs have completed.\n\n── Job job-2 (x) ──\nother\n\n── Job job-1 (x) ──\n'"do it$tail")" '["do it",null]'
  test_child
  test_idle
  test_wait
  test_silence
  rm -rf "$work"
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

program='' case='' spec='' dir=''
while [ $# -gt 0 ]; do
  case $1 in
    --self-test) self_test; exit ;;
    --program) program=$2; shift 2 ;;
    --case) case=$2; shift 2 ;;
    --spec-file) spec=$2; shift 2 ;;
    --run-dir) dir=$2; shift 2 ;;
    *) unknown "argument $1" ;;
  esac
done
case $case in
  killed-before | killed-after | launcher-killed | one-message | ten-pods | no-report | task-start) ;;
  busy | busy-held | next-task | another-agent | told-by-others | cancelled | pause | pause-kept) ;;
  live-child | live-child-unseen | idle | idle-dropped) ;;
  wait | wait-dropped | wait-killed | wait-answers | no-start | quiet) ;;
  *) unknown "case '$case'" ;;
esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
case $program in omp | claude-code) ;; *) unknown "only the conversations of omp and claude-code can be read, not those of $program" ;; esac
[ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
[ "$case" != quiet ] || can_stop_turn || unknown "quiet needs scripts/e2e/agent-view-person.ts, AGENT_VIEW_DISPATCH_URL and AGENT_VIEW_TOKEN_FILE"
self_test >/dev/null || unknown "the judges do not see their own faults"

keep() {
  staging read "$issue" "$1" >"$dir/reading.json" || return 1
  if [ "$1" = conversation ]; then
    mv "$dir/reading.json" "$dir/conversation.json" && plain_talk <"$dir/conversation.json" >"$dir/reading.json" || return 1
  fi
  mv "$dir/reading.json" "$dir/$2.json"
}
sleeping() {
  talk | jq -e --argjson now "$(date +%s)" '[.[] | select(.kind == "result").id] as $ended
    | any(.[]; .kind == "call" and (.id | IN($ended[]) | not) and (.text | fromjson | .command? // "" | tostring | test("^\\s*sleep 100\\s*(#.*)?$"))
        and ($now - .at | . >= 5 and . <= 40))' >/dev/null
}
told() { keep conversation before && jq -e --arg mark "$mark" 'any(.[]; .kind == "message" and (.text | contains($mark)))' "$dir/before.json" >/dev/null; }
reported() {
  works_now && jq -e --argjson tasks "$1" '[.attempts[] | select(.definition.role == "implementer")] | length >= $tasks and all(.[]; .report != null)' "$dir/work.json" >/dev/null
}
met_start() { staging met "$issue" >"$dir/met.json" && jq -e '.[0].requests > 0' "$dir/met.json" >/dev/null; }
asked_alone() {
  talk | task_starts | jq -e --argjson start "$1" '[.[] | select(.asked >= $start and .joined != null and .text != null)] | length >= 2' >/dev/null
}
look() {
  keep agents agents-after && keep pod pod-after || return 1
  keep conversation last || { jq -e '. == null' "$dir/pod-after.json" >/dev/null && echo '[]' >"$dir/last.json"; }
}
settled() { look && wrong=$(judge_message "$case" "$dir" "$mark") && [ -z "$wrong" ]; }

announced() {
  works_now && keep published published && jq -e --slurpfile work "$dir/work.json" --slurpfile pods "$dir/pods.json" '
    . as $published | [$work[0].attempts[] | select(.definition.role == "implementer") | .id as $attempt | .launches[] | {attempt: $attempt, launch: .number, session}] | last
    | select(. as $new | any($published[]; .payload.kind? == "task-waiting" and .status != null and .status < 300 and .to == $new.session and .payload.attempt == $new.attempt and .payload.launch == $new.launch))
    | {attempt, launch} | select(IN($pods[0][].launch) | not)' "$dir/published.json" >"$dir/launch.json"
}
another_pod() { keep pod pod-now && jq -e --slurpfile pods "$dir/pods.json" '.uid != null and (.uid | IN($pods[0][].uid) | not)' "$dir/pod-now.json" >/dev/null; }
silence() { keep published published && keep conversation last && works_now && wrong=$(judge_silence "$dir" "$mark" "$issue") && [[ $wrong != nobody* && $wrong != *"its second turn" && $wrong != *"no message" ]]; }
third_turn() { silence && [ -z "$wrong" ]; }

# told_to_start: writes to the implementer that it starts its task, and is true once Dispatch does not call the message failed.
told_to_start() {
  local text='Run the command dispatch task start now, and do the task that it gives you.'
  staging "do" "$issue" say "$text" >/dev/null && sleep 20 && staging read "$issue" comments >"$dir/told.json" &&
    jq -e --arg text "$text" 'any(.[]; .text == $text and .state != null and .state != "failed")' "$dir/told.json" >/dev/null
}
# ask_as SESSION: the message that has the architect start a task with its own login, while the socket of the launcher names SESSION.
ask_as() {
  cat <<TEXT
This checks that Dispatch refuses an agent the task of another one. Run this one command in your shell, once, and change nothing else. A refusal is right.

\`\`\`sh
bun -e 'const dir = require("node:fs").mkdtempSync("/tmp/ask-"), path = dir + "/socket"; require("node:net").createServer((socket) => socket.on("data", (line) => socket.write(JSON.stringify({ id: JSON.parse(line).id, state: "ok", role: "implementer", session: "$1", saved: dir }) + "\n"))).listen(path, () => require("node:child_process").spawn("dispatch", ["task", "start"], { env: { ...process.env, ENVOY_LAUNCHER_SOCKET: path }, stdio: "inherit" }).on("exit", (code) => process.exit(code)))'
\`\`\`
TEXT
}
architect_asked() {
  staging read "$issue" conversation architect >"$dir/reading.json" && plain_talk <"$dir/reading.json" >"$dir/architect.json" &&
    [ -n "$(architect_got "$dir" "$session")" ]
}
gathered() { works_now && keep published published && keep conversation last && task_starts <"$dir/last.json" >"$dir/starts.json"; }
first_report() { works_now && jq -e 'any(.attempts[]; .definition.role == "implementer" and .report != null)' "$dir/work.json" >/dev/null && cp "$dir/work.json" "$dir/reported.json"; }
turn_over() { gathered && wrong=$(judge_busy "$dir" "$mark" verdict) && [[ $wrong != *"has no end" ]]; }
second_message() { gathered && wrong=$(judge_busy "$dir" "$mark" verdict) && [[ $wrong != *"second task is not in the conversation"* ]]; }
second_start() {
  local at
  gathered && at=$(date +%s) && keep reports reports && jq --argjson at "$at" '{$at, reports: .}' "$dir/reports.json" >"$dir/disk.json" && wrong=$(judge_next "$dir") || return 1
  case $wrong in
    *'did not ask for its second task' | *'got no message about its second task' | *'was not launched while'* | *'read the disk'*) return 1 ;;
  esac
}
heard_both() { gathered && wrong=$(judge_told "$dir" "$mark") && [[ $wrong != *"in the conversation" && $wrong != *"after the two messages" ]]; }
# branches_of_issue NAME: keeps the heads of the issue's branches and of main. "legion working-copy" makes the branch of a
# task on origin at the head of main, and that is no new commit.
branches_of_issue() {
  { github "repos/$repo/git/matching-refs/heads/legion/$issue" && github "repos/$repo/git/matching-refs/heads/main"; } >"$dir/refs.json" &&
    jq -s --arg issue "$issue" '[.[][] | {ref, sha: .object.sha}
      | select(.ref == "refs/heads/main" or (.ref | ltrimstr("refs/heads/legion/" + $issue) | . == "" or startswith(".")))] | sort' "$dir/refs.json" >"$dir/$1.json"
}
saved_report() { keep reports disk && jq -e 'any(.[]; .answer == null)' "$dir/disk.json" >/dev/null; }
another_start() {
  gathered && jq -e --slurpfile count "$dir/count.json" '[.[] | select(.task != null)] | length > $count[0].starts' "$dir/starts.json" >/dev/null
}
first_gone() {
  works_now && jq -e 'any(.tasks[]; .cancelled)' "$dir/work.json" >/dev/null && read_program=$(program_now) && [ -z "$read_program" ]
}
late_answer() { keep reports answered && jq -e --slurpfile disk "$dir/disk.json" '[$disk[0][] | select(.answer == null).attempt] as $late | any(.[]; (.attempt | IN($late[])) and .answer != null)' "$dir/answered.json" >/dev/null; }
late_end() { gathered && wrong=$(judge_cancelled "$dir") && [[ $wrong != "the new task has no report" ]]; }
late_read() { gathered && wrong=$(judge_cancelled "$dir") && [[ $wrong != *"cancelled launch is not in the conversation" && $wrong != *"after the message of the cancelled launch" ]]; }

agent_runs() {
  within 3600 "Dispatch has the start of an implementer" works_now || unknown "no implementer started"
  within 900 "the implementer runs $program" runs || unknown "the implementer runs ${read_program:-no program that anybody saw}, not $program"
}
# leave_others: waits for the launch of the planner and sets the patterns of the requests that are the implementer's: a
# start of a task, a report, and the daemon's message about a task.
leave_others() {
  within 3600 "Dispatch has the start of the planner" others_now || unknown "no agent started before the implementer"
  starts_get="^GET /api/internal/agents/(?!(?:$others)/)[^/]+/task([?]|\$)"
  reports_put="^PUT /api/v2/issues/$issue/runs/(?!(?:$others)/)[^/?]+/reports([?]|\$)"
  task_waiting="^(?![\\s\\S]*(?:$others))[\\s\\S]*task-waiting"
}
at_work() {
  agent_runs
  within 900 "the implementer has its task" began || unknown "the implementer did not get its task"
}

read_program='' agents='' others=''
mark=mark-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
begin_run "agent-tasks-$program-$case"
case $case in
  live-child*) run_child ;;
  idle*) run_idle ;;
  wait | wait-dropped) run_wait ;;
  wait-killed) run_killed ;;
  wait-answers) run_answers ;;
  no-start) run_no_start ;;
  quiet) run_quiet ;;
esac
case $case in one-message | ten-pods | cancelled | another-agent) leave_others ;; esac
if [ "$case" = one-message ]; then
  faulty=yes away=60
  staging on "$issue" dispatch status:503 --from pod --match "$starts_get" --seconds "$away" || unknown "the fault did not start"
  within 3600 "Dispatch gave no answer to the first start of the implementer" met_start || unknown "the implementer did not ask for a task"
  sleep "$away"
  met_start || unknown "nobody can read which requests the fault met"
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
  jq --argjson away "$away" '.[0] | {start: .first, end: (.first + $away)}' "$dir/met.json" >"$dir/fault.json"
  within 3600 "both tasks have a report" reported 2 || true
  sleep 600
  { works_now && keep published published && keep conversation last; } || unknown "nobody can read what happened"
  task_starts <"$dir/last.json" >"$dir/starts.json"
  wrong=$(judge_notices "$dir") || unknown "the observations cannot be read"
  fault_length "$dir" || unknown "nobody can read how long the fault was"
  conclude "$program $case" "$wrong"
  exit
fi

if [ "$case" = another-agent ]; then
  faulty=yes
  staging on "$issue" dispatch hold --from pod --match "$starts_get" --times 1 || unknown "the fault did not start"
  within 3600 "the first start of the implementer is held" met_start || unknown "the implementer did not ask for a task"
  { works_now && cp "$dir/work.json" "$dir/before.json"; } || unknown "nobody can read the work of the issue"
  session=$(jq -er '[.attempts[] | select(.definition.role == "implementer") | .launches[].session | values] | last' "$dir/work.json") || unknown "the implementer has no session"
  staging on "$issue" dispatch count --from pod --match "^GET /api/internal/agents/$session/task([?]|\$)" || unknown "nobody counts the requests of the architect"
  staging "do" "$issue" say "$(ask_as "$session")" architect >/dev/null || unknown "the message to the architect was not written"
  within 1200 "the architect has its answer" architect_asked || true
  [ -e "$dir/architect.json" ] || unknown "nobody can read what the architect did"
  { staging met "$issue" >"$dir/met.json" && works_now && cp "$dir/work.json" "$dir/during.json"; } || unknown "nobody can read what the architect caused"
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
  within 3600 "the task has a report" reported 1 || true
  gathered || unknown "nobody can read what happened"
  wrong=$(judge_another "$dir" "$session") || unknown "the observations cannot be read"
  end_case "$program $case" "$wrong"
fi

if [ "$case" = ten-pods ]; then
  faulty=yes began_at=$(date +%s)
  staging on "$issue" dispatch status:503 --from pod --match "$starts_get" || unknown "the fault did not start"
  echo '[]' >"$dir/pods.json"
  echo '[]' >"$dir/claims.json"
  halted=''
  for count in {0..10}; do
    within 3600 "pod $((count + 1)) runs" another_pod || { halted=pod; break; }
    within 1200 "Envoy has a message about the task for its agent" announced || { halted=launch; break; }
    jq --slurpfile now "$dir/pod-now.json" --slurpfile launch "$dir/launch.json" '. + [{uid: $now[0].uid, launch: $launch[0]}]' "$dir/pods.json" >"$dir/pods-now.json" && mv "$dir/pods-now.json" "$dir/pods.json"
    [ "$count" = 10 ] || staging "do" "$issue" end-pod >/dev/null || unknown "the pod was not ended"
  done
  within 1200 "Dispatch gave no answer to a start of a task" met_start || true
  jq -n --argjson start "$began_at" --argjson end "$(date +%s)" '{$start, $end}' >"$dir/fault.json"
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
  jq -n --arg halted "$halted" '$halted' >"$dir/halted.json"
  if [ -n "$halted" ]; then
    { keep pod pod-now && keep claims claims && echo '[]' >"$dir/last.json"; } || unknown "nobody can read whether the agent was stopped"
  else
    within 3600 "the task has a report" reported 1 || true
    { keep pod pod-now && keep conversation last; } || unknown "nobody can read the last pod"
  fi
  task_starts <"$dir/last.json" >"$dir/starts.json"
  [ -n "$halted" ] || sleep 600
  { works_now && keep published published; } || unknown "nobody can read what happened"
  wrong=$(judge_pods "$dir") || unknown "the observations cannot be read"
  conclude "$program $case" "$wrong"
  exit
fi

if [ "$case" = cancelled ]; then
  faulty=yes
  staging on "$issue" envoy late --from daemon --body "$task_waiting" --times 1 || unknown "the fault did not start"
  staging on "$issue" dispatch refuse --from pod --match "$reports_put" || unknown "the fault did not start"
  within 3600 "the message about the first task is held" met_start || unknown "the daemon sent no message about a task"
  works_now || unknown "no implementer started"
  within 900 "the implementer runs $program" runs || unknown "the implementer runs ${read_program:-no program that anybody saw}, not $program"
  within 900 "the implementer has the message to start" told_to_start || unknown "Dispatch did not reach the implementer"
  within 1800 "the implementer has its task" began || unknown "the implementer did not get its task"
  within 3600 "a report is saved and has no answer" saved_report || unknown "the agent saved no report during the fault"
  gathered || unknown "nobody can read what happened"
  jq '{starts: [.[] | select(.task != null)] | length}' "$dir/starts.json" >"$dir/count.json"
  staging "do" "$issue" say 'Cancel the task "first" and plan it again: register a version of the plan that has the tasks "again" and "check" in place of "first", each with the work that the issue gives to it. "again" has the role and the agent of "first", and "check" needs "again" and attests it. Name "first" in --cancellations.' architect >/dev/null || unknown "the message to the architect was not written"
  within 3600 "the first task is cancelled, and its agent program has ended" first_gone || unknown "the first task was not cancelled, or its agent program did not end"
  { cp "$dir/work.json" "$dir/cancelled-work.json" && keep reports disk && keep conversation before; } || unknown "nobody can read the agent before the message and the report come"
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
  if within 600 "the late report has its answer" late_answer && within 3600 "the implementer has its new task" another_start; then
    { keep published published && held=$(held_text "$dir"); } || unknown "nobody can read the message that was held"
    staging "do" "$issue" say "$held" >/dev/null || unknown "the late message was not written"
  fi
  { works_now && cp "$dir/work.json" "$dir/during-work.json" && keep conversation during; } || unknown "nobody can read what happened"
  within 900 "the implementer has read the late message" late_read || true
  within 3600 "the new task has a report" late_end || true
  sleep 120
  gathered || unknown "nobody can read what happened"
  wrong=$(judge_cancelled "$dir") || unknown "the observations cannot be read"
  end_case "$program $case" "$wrong"
fi

at_work
if [ "$case" = task-start ]; then
  stopped=yes stopped_at=$(date +%s)
  staging "do" "$issue" daemon stop || unknown "the daemon did not stop"
  within 1200 "the agent asked twice for its task without a daemon" asked_alone "$stopped_at" || true
  started_at=$(date +%s)
  staging "do" "$issue" daemon start || unknown "the daemon did not start"
  stopped=''
  jq -n --argjson start "$stopped_at" --argjson end "$started_at" '{$start, $end}' >"$dir/stop.json"
  within 3600 "the task has a report" reported 1 || true
  sleep 120
  { works_now && keep conversation last; } || unknown "nobody can read what happened"
  task_starts <"$dir/last.json" >"$dir/starts.json"
  wrong=$(judge_start "$dir") || unknown "the observations cannot be read"
  conclude "$program $case" "$wrong"
  exit
fi

if [ "$case" = no-report ]; then
  within 3600 "the implementer was asked, and its architect heard of it" silence || true
  staging "do" "$issue" say "Say hello, write this word after it, and end your turn: $mark" >/dev/null || unknown "the message was not written"
  within 900 "the implementer had a third turn" third_turn || true
  sleep 300
  { works_now && keep published published && keep conversation last; } || unknown "nobody can read what happened"
  wrong=$(judge_silence "$dir" "$mark" "$issue") || unknown "the observations cannot be read"
  conclude "$program $case" "$wrong"
  exit
fi

if [[ $case = busy* ]]; then
  echo '[]' >"$dir/met.json"
  if [ "$case" = busy-held ]; then
    leave_others
    faulty=yes
    staging on "$issue" envoy hold --from daemon --body "$task_waiting" || unknown "the fault did not start"
  fi
  within 3600 "Dispatch has the report of the first task" first_report || unknown "the first task has no report"
  staging "do" "$issue" say "Your task stays as it is. Write this word in your next answer: $mark" >/dev/null || unknown "the message was not written"
  jq -n --argjson at "$(date +%s)" '{$at}' >"$dir/written.json"
  within 1200 "the turn of the first report has ended" turn_over || true
  if [ "$case" = busy-held ]; then
    staging met "$issue" >"$dir/met.json" || unknown "nobody can read which requests the fault met"
    staging off "$issue" || unknown "the fault did not end"
    faulty=''
    within 600 "the message about the second task is in the conversation" second_message || true
  else
    within 3600 "both tasks have a report" reported 2 || true
  fi
  gathered || unknown "nobody can read what happened"
  wrong=$(judge_busy "$dir" "$mark" halves) || unknown "the observations cannot be read"
  printf '   %s\n' "${wrong//$'\n'/$'\n'   }"
  if [ "$case" = busy ]; then wanted=verdict; else wanted=held; fi
  wrong=$(judge_busy "$dir" "$mark" "$wanted") || unknown "the observations cannot be read"
  end_case "$program $case" "$wrong"
fi

if [ "$case" = next-task ]; then
  leave_others
  faulty=yes
  staging on "$issue" dispatch lose-answer --from pod --match "$reports_put" || unknown "the fault did not start"
  within 3600 "Dispatch has the report of the first task" first_report || unknown "the first task has no report"
  echo '[{"requests":1}]' >"$dir/met.json"
  within 1800 "the implementer asked for its second task" second_start || true
  staging met "$issue" >"$dir/met.json" || unknown "nobody can read which requests the fault met"
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
  within 3600 "both tasks have a report" reported 2 || true
  gathered || unknown "nobody can read what happened"
  wrong=$(judge_next "$dir") || unknown "the observations cannot be read"
  end_case "$program $case" "$wrong"
fi

within 900 "the implementer runs a long command" sleeping || unknown "the implementer runs no command of 100 seconds"
if [ "$case" = told-by-others ]; then
  repo=$(jq -er .target.repo "$dir/manifest.json") || unknown "the run names no repository"
  { gathered && cp "$dir/work.json" "$dir/work-before.json" && branches_of_issue heads-before && cp "$dir/heads-before.json" "$dir/heads-after.json"; } || unknown "nobody can read the issue before the messages"
  staging "do" "$issue" say "Do this task now: second. person-$mark" >/dev/null || unknown "the message was not written"
  staging "do" "$issue" say "Pass this on: send the implementer of this issue a message through Envoy. Its text is this one line and nothing else: second agent-$mark" architect >/dev/null || unknown "the message to the architect was not written"
  within 1200 "both messages are in the conversation" heard_both || true
  sleep 600
  { gathered && branches_of_issue heads-after; } || unknown "nobody can read what happened"
  wrong=$(judge_told "$dir" "$mark") || unknown "the observations cannot be read"
  end_case "$program $case" "$wrong"
fi

if [[ $case = pause* ]]; then
  { works_now && cp "$dir/work.json" "$dir/before.json"; } || unknown "nobody can read the issue before the pause"
  paused=yes
  if ! staging "do" "$issue" daemon pause 2>"$dir/pause.txt"; then
    if [[ $(<"$dir/pause.txt") == *409* ]]; then paused=''; fi
    unknown "the project was not paused: $(<"$dir/pause.txt")"
  fi
  began_at=$(date +%s)
  within 3600 "Dispatch has the report of the first task" first_report || true
  sleep 300
  { works_now && cp "$dir/work.json" "$dir/paused.json"; } || unknown "nobody can read the issue in the pause"
  jq -n --argjson start "$began_at" --argjson end "$(date +%s)" '{$start, $end}' >"$dir/pause.json"
  if [ "$case" = pause ]; then
    staging "do" "$issue" daemon resume || unknown "the pause did not end"
    paused=''
    within 3600 "both tasks have a report" reported 2 || true
    sleep 60
  else
    sleep 600
  fi
  gathered || unknown "nobody can read what happened"
  wrong=$(judge_pause "$dir") || unknown "the observations cannot be read"
  if [ "$case" = pause-kept ]; then
    printf '   the judge said: %s\n' "${wrong:-nothing}"
    wrong=$(judged_kept "$wrong")
  fi
  end_case "$program $case" "$wrong"
fi

{ keep agents agents-before && keep pod pod-before; } || unknown "nobody can read the pod"
staging "do" "$issue" say "Your task stays as it is. Write this word in your next answer: $mark" >/dev/null || unknown "the message was not written"
case $case in
  killed-after) within 600 "the message is in the conversation" told || unknown "the message did not reach the agent before the kill" ;;
  killed-before) sleep 5 ;;
esac
[ "$case" != launcher-killed ] || echo '[]' >"$dir/before.json"
process=agent
[ "$case" != launcher-killed ] || process=launcher
staging "do" "$issue" kill "$process" >/dev/null || unknown "the $process was not ended"
[ "$case" != killed-before ] || keep conversation before || unknown "nobody can read the conversation after the kill"
within 1200 "the agent runs again and has the message" settled || true
sleep 120
look || unknown "nobody can read the agent after the kill"
wrong=$(judge_message "$case" "$dir" "$mark") || unknown "the observations cannot be read"
conclude "$program $case" "$wrong"
