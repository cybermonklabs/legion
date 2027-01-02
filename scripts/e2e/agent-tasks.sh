#!/usr/bin/env bash
# One case of "a message and a task reach a real agent once" on staging.
#
#   agent-tasks.sh --program claude-code --case CASE --spec-file FILE --run-dir DIR
#   agent-tasks.sh --self-test
#
# CASE is killed-before, killed-after, launcher-killed, one-message, ten-pods, no-report or task-start; the guide
# scripts/e2e/docs/agent-tasks.md says what each does. The run of task-start stops the daemon of the project, so it must
# be the only one there. Only the conversations of Claude Code can be read.
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-run.sh
. "$root/scripts/e2e/lib/agent-run.sh"

judge_message() {
  local file files=()
  for file in before agents-before agents-after pod-before pod-after last; do files+=(--slurpfile "${file//-/_}" "$2/$file.json"); done
  jq -rn --arg case "$1" --arg mark "$3" "${files[@]}" '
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
    elif any($said[$at[0] + 1:][]; .kind == "answer" or .kind == "call") | not then "the model did nothing after the message"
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
    elif any($asked[]; .refused == null and .at != null and .at >= $fault[0].start) | not then "the start that Dispatch did not answer never gave the task"
    elif ($attempts | length) < 2 then "the implementer did not get its second task"
    elif any($attempts[]; .report == null) then "a task has no report"
    else "" end'
}

judge_pods() {
  local file files=()
  for file in published work pods met fault starts pod-now; do files+=(--slurpfile "${file//-/_}" "$1/$file.json"); done
  jq -rn "${files[@]}" '
    [$work[0].attempts[] | select(.definition.role == "implementer")] as $attempts |
    [$published[0][] | select(.payload.kind? == "task-waiting")] as $notices |
    ($notices | group_by([.payload.attempt, .payload.launch]) | map({of: .[0].payload, keys: (map(.key) | unique | length)})) as $told |
    [$starts[0][] | select(.refused == null and .at != null)] as $given |
    ([$pods[0][].uid] | unique | length) as $count |
    if $count < 11 then "UNKNOWN the pod was replaced \($count - 1) times"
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
    [range($said | length) | select($said[.].kind == "message" and ($said[.].text | startswith("Your turn ended, and your task ")))] as $asked |
    ([$said | to_entries[] | select(.value.kind == "message" and (.value.text | contains($mark))) | .key] | first) as $third |
    [$published[0][] | select(.payload.reason? // "" | contains("it ended that turn without an answer too"))] as $told |
    def saves: .kind == "call" and (.text | fromjson | .command? // "" | tostring | test("\\bdispatch (report|declare-wait)\\b"));
    def ended: last.kind? == "answer";
    if any($attempts[]; .report != null) or any($said[]; saves) then "UNKNOWN the implementer sent a report or declared a wait"
    elif $asked == [] then "nobody asked the implementer for its report"
    elif $said[:$asked[0]] | ended | not then "UNKNOWN the implementer was asked, and its turn before that has no end"
    elif $said[$asked[0]].at - $said[$asked[0] - 1].at > 5 then "the implementer was asked \($said[$asked[0]].at - $said[$asked[0] - 1].at | floor) seconds after its turn"
    elif ($asked | length) > 1 then "the implementer was asked \($asked | length) times"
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
    [$starts[0][] | select((.command | test("^\\s*dispatch (task start|start-task)\\s*$")) and .text != null)] as $plain |
    (first($plain[] | select(.refused == null)) // null) as $first |
    [$plain[] | select(.asked >= $stop[0].start and .at <= $stop[0].end)] as $alone |
    [$last[0][] | select(.kind == "call" and (.text | fromjson | .command? // "" | tostring | test("\\bdispatch report\\b(?!.*--help)"))) | .at] as $reports |
    [$plain[] | select(.asked >= ($reports | max))] as $later |
    if $first == null or $first.at >= $stop[0].start then "UNKNOWN the task was not read before the daemon stopped"
    elif ($alone | length) < 2 then "UNKNOWN the agent asked \($alone | length) times for its task while the daemon was stopped"
    elif any($alone[]; .refused != null) then "while the daemon was stopped, the start said: \(first($alone[] | .refused | values))"
    elif any($alone[]; . as $start | ($start.text | rtrimstr("\n") | endswith($first.text | rtrimstr("\n"))) | not) then "while the daemon was stopped, the start gave another text"
    elif any($work[0].attempts[]; .definition.role == "implementer" and .report != null) | not then "the task has no report"
    elif $reports == [] or $later == [] then "UNKNOWN the agent did not ask for a task after its report"
    elif any($later[]; .refused != "no task is ready") then "after the report, the start did not say that no task is ready"
    else "" end'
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
      judge_silence) said=$(judge_silence "$work/run" mark-1 X-1) ;;
      *) said=$(judge_message "$judge" "$work/run" mark-1) ;;
    esac
    [ "$said" = "$want" ] || { printf 'FAIL self-test %s: want "%s", got "%s"\n' "$judge" "$want" "$said" >&2; faults=1; }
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

  notice() { jq -cn --arg key "$1" --argjson launch "$2" --arg attempt "$3" '{key: $key, to: "s", status: 200, payload: {kind: "task-waiting", task: "T", attempt: $attempt, launch: $launch}}'; }
  start() { jq -cn --argjson asked "$1" --argjson at "$2" --arg text "$3" --arg refused "${4:-}" '{$asked, $at, command: "dispatch task start", $text, refused: (if $refused == "" then null else $refused end)}'; }
  local implementer='{"definition":{"role":"implementer"},"report":{"id":"r"}}'
  one=notices
  files met '[{"requests":3}]' fault '{"start":100,"end":170}' starts "[$(start 110 175 'do T')]" \
    published "[$(notice k1 1 a),$(notice k1 1 a),$(notice k2 1 b),{\"key\":\"o\",\"payload\":{\"kind\":\"comment\"}}]" \
    work '{"attempts":['"$implementer,$implementer"',{"definition":{"role":"architect"},"report":null}]}'
  expect judge_notices ""
  expect judge_notices "launch 1 of T was announced with 2 messages" published "[$(notice k1 1 a),$(notice k2 1 a),$(notice k3 1 b)]"
  expect judge_notices "" published "[$(notice k1 1 a),$(notice k2 2 a),$(notice k3 1 b)]"
  expect judge_notices "UNKNOWN nobody saw a message about a task" published '[]'
  expect judge_notices "UNKNOWN a message has no key" published "[$(notice k1 1 a | jq -c '.key = ""')]"
  expect judge_notices "UNKNOWN the fault met no start of a task" met '[{"requests":0}]'
  expect judge_notices "UNKNOWN the fault met no start of a task" starts "[$(start 171 175 'do T')]"
  expect judge_notices "the start that Dispatch did not answer never gave the task" starts "[$(start 110 200 'dispatch task start: timed out' 'timed out'),$(start 201 202 'do T')]"
  expect judge_notices "the implementer did not get its second task" work '{"attempts":['"$implementer"']}'
  expect judge_notices "a task has no report" work '{"attempts":['"$implementer"',{"definition":{"role":"implementer"},"report":null}]}'

  local launched sent pods other early='{"asked":50,"at":51,"refused":"status 503","text":"x"}' late='{"asked":110,"at":111,"refused":null,"text":"do T"}'
  launched=$(jq -cn '{id: "a", definition: {role: "implementer"}, report: {id: "r"}, launches: [range(1; 12) | {number: ., session: "s"}]}')
  sent=$(for count in {1..11}; do notice "k$count" "$count" a; done | jq -cs '. + [.[0]]')
  pods=$(jq -cn '[range(1; 12) | {uid: "u\(.)", launch: {attempt: "a", launch: .}}]')
  one=pods
  files pods "$pods" published "$sent" work '{"attempts":['"$launched"']}' met '[{"requests":9}]' fault '{"start":0,"end":100}' starts "[$early,$late]" pod-now '{"uid":"u11"}'
  expect judge_pods ""
  expect judge_pods "UNKNOWN the pod was replaced 9 times" pods "$(jq -c '.[9].uid = "u11"' <<<"$pods")"
  expect judge_pods "UNKNOWN 2 launches stood in the 11 pods" pods "$(jq -c '.[1:][].launch.launch = 2' <<<"$pods")"
  expect judge_pods "UNKNOWN the fault met no start of a task" met '[{"requests":0}]'
  expect judge_pods "UNKNOWN the agent had its task before the last pod was alone with it" starts "[$(jq -c '.refused = null' <<<"$early"),$late]"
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
  expect judge_silence "UNKNOWN the implementer was asked, and its turn before that has no end" last "[$(jq -c '.kind = "result"' <<<"$worked"),$(silent 12),$again,$wrote,$hello]"
  expect judge_silence "UNKNOWN the implementer did not end its second turn" last "[$worked,$(silent 12),$wrote,$hello]"
  expect judge_silence "the architect got no message" published "[$(jq -c '.status = 503' <<<"$heard")]"
  for other in s another-session notifications.role.legion-smoke-x-12-architect notifications.role.legion-smoke-x-1-implementer; do
    expect judge_silence "the architect got no message" published "[$(jq -c --arg to "$other" '.to = $to' <<<"$heard")]"
  done
  expect judge_silence "the architect got no message" published "[$(jq -c '.payload.reason = "another reason"' <<<"$heard")]"
  expect judge_silence "nobody asked the implementer for its report" last "[$worked,$wrote,$hello]"
  expect judge_silence "the implementer was asked 8 seconds after its turn" last "[$worked,$(silent 18),$again,$wrote,$hello]"
  expect judge_silence "the implementer was asked 2 times" last "[$worked,$(silent 12),$again,$wrote,$hello,$(silent 54)]"
  expect judge_silence "the architect got no message" published '[]'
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
  expect judge_start "UNKNOWN the task was not read before the daemon stopped" starts "[$second,$third,$fourth]"
  expect judge_start "UNKNOWN the agent asked 1 times for its task while the daemon was stopped" starts "[$first,$second,$fourth]"
  expect judge_start "while the daemon was stopped, the start said: timed out" starts "[$first,$second,$(start 40 41 'dispatch task start: timed out' 'timed out'),$fourth]"
  expect judge_start "while the daemon was stopped, the start gave another text" starts "[$first,$second,$(start 40 41 'do U'),$fourth]"
  expect judge_start "the task has no report" work '{"attempts":[{"definition":{"role":"implementer"},"report":null}]}'
  expect judge_start "UNKNOWN the agent did not ask for a task after its report" starts "[$first,$second,$third]"
  expect judge_start "after the report, the start did not say that no task is ready" starts "[$first,$second,$third,$(start 70 71 $'do T\nwell')]"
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
  *) unknown "case '$case'" ;;
esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
[ "$program" = claude-code ] || unknown "only the conversations of claude-code can be read, not those of $program"
[ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
self_test >/dev/null || unknown "the judges do not see their own faults"

keep() {
  staging read "$issue" "$1" >"$dir/reading.json" && mv "$dir/reading.json" "$dir/$2.json"
}
sleeping() {
  staging read "$issue" conversation | jq -e --argjson now "$(date +%s)" '[.[] | select(.kind == "result").id] as $ended
    | any(.[]; .kind == "call" and (.id | IN($ended[]) | not) and (.text | fromjson | .command? // "" | tostring | test("^\\s*sleep 100\\s*$"))
        and ($now - .at | . >= 5 and . <= 40))' >/dev/null
}
told() { keep conversation before && jq -e --arg mark "$mark" 'any(.[]; .kind == "message" and (.text | contains($mark)))' "$dir/before.json" >/dev/null; }
reported() {
  works_now && jq -e --argjson tasks "$1" '[.attempts[] | select(.definition.role == "implementer")] | length >= $tasks and all(.[]; .report != null)' "$dir/work.json" >/dev/null
}
met_start() { staging met "$issue" >"$dir/met.json" && jq -e '.[0].requests > 0' "$dir/met.json" >/dev/null; }
asked_alone() {
  staging read "$issue" conversation | task_starts | jq -e --argjson start "$1" '[.[] | select(.asked >= $start and .text != null)] | length >= 2' >/dev/null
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

read_program='' agents=''
mark=mark-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
begin_run "agent-tasks-$program-$case"
if [ "$case" = one-message ]; then
  faulty=yes began_at=$(date +%s)
  staging on "$issue" dispatch status:503 --from pod --match '^GET /api/internal/agents/[^/]+/task([?]|$)' || unknown "the fault did not start"
  within 3600 "Dispatch gave no answer to a start of a task" met_start || unknown "no agent asked for a task"
  sleep 60
  met_start || unknown "nobody can read which requests the fault met"
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
  jq -n --argjson start "$began_at" --argjson end "$(date +%s)" '{$start, $end}' >"$dir/fault.json"
  within 3600 "both tasks have a report" reported 2 || true
  sleep 600
  { works_now && keep published published && keep conversation last; } || unknown "nobody can read what happened"
  task_starts <"$dir/last.json" >"$dir/starts.json"
  wrong=$(judge_notices "$dir") || unknown "the observations cannot be read"
  conclude "$program $case" "$wrong"
  exit
fi

if [ "$case" = ten-pods ]; then
  faulty=yes began_at=$(date +%s)
  staging on "$issue" dispatch status:503 --from pod --match '^GET /api/internal/agents/[^/]+/task([?]|$)' || unknown "the fault did not start"
  echo '[]' >"$dir/pods.json"
  for count in {0..10}; do
    within 3600 "pod $((count + 1)) runs" another_pod || break
    within 1200 "Envoy has a message about the task for its agent" announced || break
    jq --slurpfile now "$dir/pod-now.json" --slurpfile launch "$dir/launch.json" '. + [{uid: $now[0].uid, launch: $launch[0]}]' "$dir/pods.json" >"$dir/pods-now.json" && mv "$dir/pods-now.json" "$dir/pods.json"
    [ "$count" = 10 ] || staging "do" "$issue" end-pod >/dev/null || unknown "the pod was not ended"
  done
  within 1200 "Dispatch gave no answer to a start of a task" met_start || true
  jq -n --argjson start "$began_at" --argjson end "$(date +%s)" '{$start, $end}' >"$dir/fault.json"
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
  within 3600 "the task has a report" reported 1 || true
  { keep pod pod-now && keep conversation last; } || unknown "nobody can read the last pod"
  task_starts <"$dir/last.json" >"$dir/starts.json"
  sleep 600
  { works_now && keep published published; } || unknown "nobody can read what happened"
  wrong=$(judge_pods "$dir") || unknown "the observations cannot be read"
  conclude "$program $case" "$wrong"
  exit
fi

within 3600 "Dispatch has the start of an implementer" works_now || unknown "no implementer started"
within 900 "the implementer runs $program" runs || unknown "the implementer runs ${read_program:-no program that anybody saw}, not $program"
within 900 "the implementer has its task" began || unknown "the implementer did not get its task"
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

within 900 "the implementer runs a long command" sleeping || unknown "the implementer runs no command of 100 seconds"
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
