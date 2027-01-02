#!/usr/bin/env bash
# agent-take.sh: the architect of a team takes a task of another issue in Dispatch with its own login, and the
# daemon acts on that take (INFRA-8609).
#
#   agent-take.sh --case take-twice-restart|take-cannot-start --run-dir DIR
#
# It runs on a copy of the whole system (agent-system.ts), which gives it AGENT_SYSTEM and AGENT_STAGING. It makes two
# issues with staging-run.ts:
#
# - the source: its own architect plans one task for an implementer, and its daemon takes it. A person then moves
#   the source to Backlog, and the task is open again: given back by the daemon, or else closed and opened by the
#   person with verified_team_stop.
# - the team: its architect (a real agent program) runs shell commands and holds the team's @plan task.
#
# The case then runs `dispatch api --method POST --path /api/v2/issues/SOURCE/tasks/TASK/take` in the team's pod with
# the environment of a shell of the architect, so Dispatch records the take under the architect's session, as the
# architect's own command does.
#
# take-twice-restart: the daemon hears the take's event, the daemon starts again, and the same event comes a second
# time (tree-stop-events.ts withhold and deliver, after the daemon handled the first). PASS only with exactly one
# launch of the taken attempt in the daemon's task_agent_launches and in Dispatch, one saved take row, and an
# implementer as the launched agent.
#
# take-cannot-start: right before the take, the team's slot row is deleted from the daemon's database, so the daemon
# cannot start the task ("holds no slot of the project"). PASS only when Dispatch shows the task open again, the daemon
# recorded one release, nothing launched, and the architect got exactly one message with "The daemon gave the task
# back".
#
# Exit 0: PASS. Exit 1: FAIL. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
case='' dir=''
while [ $# -gt 0 ]; do
  case $1 in
    --case) case=$2; shift 2 ;;
    --run-dir) dir=$2; shift 2 ;;
    *) echo "UNKNOWN agent-take: no argument $1"; exit 2 ;;
  esac
done
say() { printf '   %s %s\n' "$(date -u +%FT%TZ)" "$*"; }
unknown() { printf 'UNKNOWN agent-take %s: %s\n' "$case" "$*"; exit 2; }
case $case in take-twice-restart | take-cannot-start) ;; *) unknown "no case '$case'" ;; esac
[ -n "$dir" ] || unknown "--run-dir is needed"
[ -r "${AGENT_SYSTEM:-}" ] && [ -x "${AGENT_STAGING:-}" ] || unknown "this runs on a copy of the whole system: AGENT_SYSTEM and AGENT_STAGING are not set"
mkdir -p "$dir"

project=$(jq -er .project "$AGENT_SYSTEM")
person=$(jq -er .person "$AGENT_SYSTEM")
dispatch_url=$(jq -er .dispatch.url "$AGENT_SYSTEM")
nats_url=$(jq -er .nats.url "$AGENT_SYSTEM")
legion_db=$(jq -er .postgres.databases.legion "$AGENT_SYSTEM")
dispatch_db=$(jq -er .postgres.databases.dispatch "$AGENT_SYSTEM")
events_tool="$root/scripts/e2e/lib/tree-stop-events.ts"
[ -f "$events_tool" ] || unknown "$events_tool is missing"

runner() { bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir/$2" "${@:3}"; }
st() { local of=$1; shift; env STAGING_RUN_MANIFEST="$dir/$of/manifest.json" "$AGENT_STAGING" "$@"; }
sql() { psql "$1" -qAtX -v ON_ERROR_STOP=1 -c "$2"; }
# ask NAME METHOD PATH [BODY]: Dispatch as the person of the copy, as staging-run.ts asks it there. It keeps the
# answer in $dir/NAME.answer and prints the HTTP status.
ask() {
  curl -sS --max-time 60 -o "$dir/$1.answer" -w '%{http_code}' -X "$2" "$dispatch_url$3" \
    -H 'Content-Type: application/json' -H "X-Dispatch-User: $person" ${4:+--data "$4"} || echo 000
}
within() {
  local until=$((SECONDS + $1)) what=$2
  shift 2
  until "$@"; do
    [ "$SECONDS" -lt "$until" ] || return 1
    sleep 10
  done
  say "$what"
}
# keep NAME: saves JSON from standard input as $dir/NAME.json, and fails on no JSON, null or false.
keep() { jq -e . >"$dir/$1.json.new" && mv "$dir/$1.json.new" "$dir/$1.json"; }

end_run() {
  local status=$?
  trap - EXIT
  for of in source team; do
    [ -e "$dir/$of/manifest.json" ] || continue
    rmdir "$dir/$of/.lock" 2>/dev/null || true
    timeout --signal=KILL 180 bun "$root/scripts/e2e/staging-run.ts" capture --run-dir "$dir/$of" --label end >/dev/null 2>&1 || true
    rmdir "$dir/$of/.lock" 2>/dev/null || true
    timeout --signal=KILL 180 bun "$root/scripts/e2e/staging-run.ts" cleanup --run-dir "$dir/$of" --abort >/dev/null 2>&1 ||
      printf 'cleanup of %s failed\n' "$of" >&2
  done
  exit "$status"
}
trap end_run EXIT
trap 'exit 143' TERM
trap 'exit 130' INT

cat >"$dir/source.md" <<'EOF'
# One task for an implementer

This issue checks how Legion moves a task from one issue to another. The work is small on purpose.

Plan exactly one task, for an implementer, with the id `work` and `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer:

1. runs the command `sleep 100` thirty times, one after the other. Each one is a shell command of its own, in the foreground, with a time limit of at least 120 seconds;
2. adds one new file, `agent-take/<key of this issue>.txt`, with one line: the key of this issue;
3. commits it on a branch of its own, pushes the branch and opens a pull request;
4. reports the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else. Nobody merges the pull request.
EOF
cat >"$dir/team.md" <<'EOF'
# A team that waits for its work

This issue checks how Legion lets the architect of one issue take a task of another issue. The work is small on purpose.

You are the architect of this issue. Do not register a plan, and start no task: a person gives this team its work later, in another way.

Run the command `sleep 100` sixty times, one after the other. Each one is a shell command of its own, in the foreground, with a time limit of at least 120 seconds. Do nothing else.

A message can arrive in between. Read it, write in one line that you read it, and go on with the next `sleep 100`. Do not act on it.
EOF

# --- The source: a selected implementer task that no team holds, on a stopped issue. ---
runner create source --case agent-take-source --spec-file "$dir/source.md" || unknown "the source issue was not made"
source=$(jq -er .issue "$dir/source/manifest.json") || unknown "the source issue was not made"
runner start source >/dev/null || unknown "the source issue was not started"
say "the source is $source"

task=''
source_task() {
  st source read "$source" work >"$dir/source-work.json" 2>/dev/null &&
    task=$(jq -er '[.tasks[]? | select(.role == "implementer" and (.cancelled | not))] | if length == 1 then .[0].key else empty end' "$dir/source-work.json")
}
source_taken() {
  source_task && jq -e --arg task "$task" 'any(.attempts[]?; .task_key == $task)' "$dir/source-work.json" >/dev/null
}
source_stopped() {
  local pod
  pod=$(st source read "$source" pod 2>/dev/null) || return 1
  [ "$pod" = null ] || st source read "$source" agents 2>/dev/null | jq -e 'length == 0' >/dev/null
}
source_open() {
  source_task && jq -e --arg task "$task" 'any(.tasks[]; .key == $task and .ready and .closed_at == null and (.attempt // "") == "")' "$dir/source-work.json" >/dev/null
}
within 3000 "the source's plan has one implementer task" source_task || unknown "the source's architect planned no single implementer task"
say "the task is $task"
within 900 "the source's daemon took $task" source_taken || unknown "the source's daemon did not take $task"
cp "$dir/source-work.json" "$dir/source-taken.json"
[ "$(ask source-issue GET "/api/v2/issues/$source")" = 200 ] || unknown "the source cannot be read: $(head -c 400 "$dir/source-issue.answer")"
last_seq=$(jq -er .last_seq "$dir/source-issue.answer") || unknown "the source names no last_seq"
parked=$(ask source-backlog PATCH "/api/v2/issues/$source" "{\"status\":\"backlog\",\"expected_sequence\":$last_seq}")
[ "$parked" = 200 ] || unknown "the person could not move $source to Backlog ($parked): $(head -c 400 "$dir/source-backlog.answer")"
say "a person moved $source to Backlog"
within 900 "the source's agents ended" source_stopped || unknown "the agents of the stopped source did not end"
if within 300 "the daemon gave $task back after the stop" source_open; then
  echo '{"by":"daemon"}' | keep source-open-by
else
  held=$(jq -c --arg task "$task" 'first(.tasks[] | select(.key == $task)) | {team_run, attempt}' "$dir/source-work.json")
  jq -e '.team_run and .attempt' <<<"$held" >/dev/null || unknown "$task is neither open nor held by an attempt: $held"
  path="/api/v2/issues/$source/tasks/$(jq -rn --arg task "$task" '$task | @uri')/release"
  closed=$(ask release-close POST "$path/close" "$held")
  [ "$closed" = 200 ] || unknown "the person could not close $task ($closed): $(head -c 400 "$dir/release-close.answer")"
  body=$(jq -c --argjson held "$held" '{team_run: $held.team_run, release_id, ended: .launches, verified_team_stop: true}' "$dir/release-close.answer")
  opened=$(ask release-open POST "$path/open" "$body")
  [ "$opened" = 200 ] || unknown "the person could not open $task ($opened): $(head -c 400 "$dir/release-open.answer")"
  jq -n --argjson held "$held" --slurpfile closed "$dir/release-close.answer" --slurpfile opened "$dir/release-open.answer" \
    '{by: "person", $held, closed: $closed[0], opened: $opened[0]}' | keep source-open-by
  within 300 "the person gave $task back" source_open || unknown "$task is not open on the stopped source"
fi
cp "$dir/source-work.json" "$dir/source-open.json"

# --- The team: its architect runs and holds the team's @plan task. ---
runner create team --case agent-take-team --spec-file "$dir/team.md" || unknown "the team's issue was not made"
team=$(jq -er .issue "$dir/team/manifest.json") || unknown "the team's issue was not made"
runner start team >/dev/null || unknown "the team's issue was not started"
say "the team is $team"
architect_runs() {
  st team read "$team" agents >"$dir/team-agents.json" 2>/dev/null &&
    jq -e 'any(.[]; .role == "architect" and (.pids | length) > 0)' "$dir/team-agents.json" >/dev/null &&
    st team read "$team" work >"$dir/team-work.json" 2>/dev/null &&
    jq -e '(.plan_task.team_run // "") != "" or any(.attempts[]?; .task_key == "@plan" and (.team_run // "") != "")' "$dir/team-work.json" >/dev/null
}
within 2400 "the team's architect runs and the team holds @plan" architect_runs || unknown "the team's architect did not run with a held @plan task"
architect=$(sql "$dispatch_db" "select session from issue_role_session_holders
  where issue_key = '$team' and role = 'architect' and daemon_proven order by recorded_at desc limit 1") || true
[ -n "$architect" ] || unknown "Dispatch holds no proven architect session of $team"
say "the team's architect session is $architect"
sleep 30

if [ "$case" = take-cannot-start ]; then
  sql "$legion_db" "select coalesce(json_agg(to_jsonb(s)), '[]') from slots s" | keep slots-before || unknown "the daemon's slots cannot be read"
  deleted=$(sql "$legion_db" "with gone as (delete from slots where issue = '$team' returning issue) select count(*) from gone") ||
    unknown "the team's slot row could not be deleted"
  [ "$deleted" = 1 ] || unknown "the team had $deleted slot rows to delete"
  say "the team's slot row is deleted from the daemon's database"
fi

# --- The take, as the architect's own session. ---
# In the pod: find a process below the architect's program whose environment names DISPATCH_HOST and
# DISPATCH_SESSION_ID (the plugin sets them for the architect's shells), and run dispatch api with that environment
# and in that directory.
cat >"$dir/take-in-pod.sh" <<'EOF'
set -u
source=$1 task=$2 request=$3
shift 3
architect=" $* "
below() {
  local p=$1 n=0 key value
  while [ "$p" -gt 1 ] && [ "$n" -lt 64 ]; do
    case $architect in *" $p "*) return 0 ;; esac
    value=''
    while read -r key value rest; do [ "$key" = PPid: ] && break; value=''; done <"/proc/$p/status" 2>/dev/null || return 1
    [ -n "$value" ] || return 1
    p=$value n=$((n + 1))
  done
  return 1
}
for try in $(seq 1 36); do
  for d in /proc/[0-9]*; do
    pid=${d#/proc/}
    [ "$pid" != $$ ] && [ -r "$d/environ" ] || continue
    vars=()
    host='' session=''
    while IFS= read -r -d '' kv; do
      vars+=("$kv")
      case $kv in DISPATCH_HOST=*) host=${kv#*=} ;; DISPATCH_SESSION_ID=*) session=${kv#*=} ;; esac
    done <"$d/environ" 2>/dev/null
    [ -n "$host" ] && [ -n "$session" ] && below "$pid" || continue
    body=$(mktemp)
    printf '{"request_id":"%s"}' "$request" >"$body"
    printf 'take from process %s (%s) of session %s, host %s, in %s\n' "$pid" "$(tr '\0' ' ' <"$d/cmdline" | cut -c1-120)" \
      "$session" "$host" "$(readlink "$d/cwd")" >&2
    cd "$(readlink "$d/cwd")" 2>/dev/null || cd /
    exec env -i "${vars[@]}" dispatch api --method POST --path "/api/v2/issues/$source/tasks/$task/take" --body-file "$body"
  done
  sleep 5
done
echo "no process below the architect names DISPATCH_HOST and DISPATCH_SESSION_ID" >&2
exit 3
EOF
pod=$(st team read "$team" pod | jq -er .name) || unknown "the team's pod cannot be read"
read -r -a pids <<<"$(st team read "$team" agents | jq -r '[.[] | select(.role == "architect") | .pids[] | tostring] | join(" ")')"
[ "${#pids[@]}" -gt 0 ] || unknown "the team's architect has no process"
request=$(cat /proc/sys/kernel/random/uuid)
set +e
kubectl exec -i "$pod" --container roles -- bash -s -- "$source" "$(jq -rn --arg task "$task" '$task | @uri')" "$request" "${pids[@]}" \
  <"$dir/take-in-pod.sh" >"$dir/take.out" 2>"$dir/take.err"
took=$?
set -e
say "the architect's take ended with $took: $(head -c 600 "$dir/take.out" | tr '\n' ' ')"
sed 's/^/   take: /' "$dir/take.err" | head -n 20
[ "$took" = 0 ] || unknown "Dispatch did not record the architect's take (exit $took): $(tr '\n' ' ' <"$dir/take.err" | head -c 400)"
attempt=$(jq -er .attempt "$dir/take.out") || unknown "the take's answer names no attempt"
team_run=$(jq -er .team_run "$dir/take.out") || unknown "the take's answer names no team run"
st source read "$source" work | keep source-taken-by-team || unknown "the source's workflow cannot be read after the take"
jq -e --arg attempt "$attempt" --arg team "$team" 'any(.attempts[]; .id == $attempt and .team_issue == $team)' "$dir/source-taken-by-team.json" >/dev/null ||
  unknown "Dispatch's workflow of $source has no attempt $attempt of $team"
sql "$dispatch_db" "select coalesce(json_agg(json_build_object('id', e.id, 'seq', e.seq, 'type', e.type, 'actor', e.actor, 'payload', e.payload) order by e.id), '[]')
  from events e where e.issue_key = '$team' and e.type = 'workflow.task.changed'" | keep team-task-events || unknown "the events of $team cannot be read"
told=$(jq -c --arg session "$architect" '[.[] | select(.actor.kind == "session" and .actor.id == $session)] | last // empty' "$dir/team-task-events.json")
[ -n "$told" ] || unknown "Dispatch recorded no task change on $team by the architect's session $architect"
event_seq=$(jq -er .seq <<<"$told")
say "Dispatch recorded attempt $attempt of team run $team_run, and event $event_seq on $team by the session $architect"

stream_seq=''
nats_event() {
  bun "$events_tool" events --nats "$nats_url" --project "$project" --issue "$team" >"$dir/team-stream.jsonl" 2>>"$dir/stream.err" &&
    stream_seq=$(jq -s -er --argjson seq "$event_seq" '[.[] | select(.type == "workflow.task.changed" and .dispatch_seq == $seq)] | if length == 1 then .[0].stream_seq else empty end' "$dir/team-stream.jsonl")
}
consumed() {
  bun "$events_tool" consumers --nats "$nats_url" --project "$project" >"$dir/consumers.json" 2>>"$dir/stream.err" &&
    jq -e --argjson seq "$1" 'length > 0 and all(.[]; .ack_floor >= $seq)' "$dir/consumers.json" >/dev/null
}
counts() {
  sql "$legion_db" "select json_build_object(
    'takes', (select coalesce(json_agg(to_jsonb(r)), '[]') from task_take_requests r where r.issue = '$source' and r.task_key = '$task'),
    'launches', (select coalesce(json_agg(to_jsonb(l)), '[]') from task_agent_launches l where l.issue = '$source' and l.task_key = '$task'),
    'grants', (select coalesce(json_agg(to_jsonb(g)), '[]') from task_outside_grants g where g.issue = '$source' and g.task_key = '$task'),
    'told', (select coalesce(json_agg(to_jsonb(o)), '[]') from outbox o where o.issue = '$team' and o.payload::text like '%The daemon gave the task back%'))"
}
launched() { counts | keep daemon-now && jq -e --arg attempt "$attempt" 'any(.launches[]; .attempt == $attempt)' "$dir/daemon-now.json" >/dev/null; }

if [ "$case" = take-twice-restart ]; then
  within 600 "the take's event is in the stream" nats_event || unknown "the stream holds no single copy of event $event_seq of $team"
  say "the take's event is stream message $stream_seq"
  within 600 "the daemon handled the first delivery" consumed "$stream_seq" ||
    unknown "the daemon did not handle the first delivery of the take's event: $(tr '\n' ' ' <"$dir/consumers.json" | head -c 400)"
  within 900 "the daemon launched attempt $attempt" launched || say "no launch of attempt $attempt before the restart"
  counts | keep daemon-before-restart || unknown "the daemon's database cannot be read"
  st team read "$team" daemon-pods | keep daemon-pods-before || unknown "the daemon's pods cannot be read"
  st team "do" "$team" daemon restart || unknown "the daemon did not start again"
  st team read "$team" daemon-pods | keep daemon-pods-after || unknown "the daemon's pods cannot be read after the restart"
  jq -e --slurpfile before "$dir/daemon-pods-before.json" 'length > 0 and (. - $before[0]) == .' "$dir/daemon-pods-after.json" >/dev/null ||
    unknown "the daemon's pod did not change at the restart"
  say "the daemon started again"
  bun "$events_tool" withhold --nats "$nats_url" --seq "$stream_seq" >"$dir/held.json" || unknown "the first copy of the event could not be taken out of the stream"
  bun "$events_tool" deliver --nats "$nats_url" --held "$dir/held.json" >"$dir/delivered.json" || unknown "the second copy of the event was not published"
  again=$(jq -er 'select(.same_subject and .same_data and (.duplicate | not)) | .seq' "$dir/delivered.json") ||
    unknown "the second copy is no copy of the event: $(head -c 400 "$dir/delivered.json")"
  say "the same event came again as stream message $again"
  within 600 "the daemon handled the second delivery" consumed "$again" ||
    unknown "the daemon did not handle the second delivery: $(tr '\n' ' ' <"$dir/consumers.json" | head -c 400)"
  within 600 "the daemon launched attempt $attempt" launched || true
  sleep 240
  counts | keep daemon-end || unknown "the daemon's database cannot be read at the end"
  st source read "$source" work | keep source-end || unknown "the source's workflow cannot be read at the end"
  st team read "$team" agents | keep team-agents-end || true
  verdict=$(jq -rn --arg attempt "$attempt" --slurpfile daemon "$dir/daemon-end.json" --slurpfile work "$dir/source-end.json" \
    --slurpfile before "$dir/daemon-before-restart.json" '
    [$daemon[0].launches[] | select(.attempt == $attempt)] as $launches |
    [$daemon[0].takes[] | select(.attempt == $attempt and (.refused | not))] as $takes |
    (first($work[0].attempts[] | select(.id == $attempt)) // null) as $taken |
    [$before[0].launches[] | select(.attempt == $attempt)] as $early |
    ($taken.launches // []) as $told |
    "daemon launches \($launches | length) (\($early | length) before the restart, claims \([$launches[].claim_token] | join(","))), saved takes \($takes | length), Dispatch launches \($told | length) (agents \([$told[].agent_key // "none"] | join(","))), role \($taken.definition.role // "none")" as $said |
    if $taken == null then "FAIL Dispatch lost attempt \($attempt): \($said)"
    elif ($launches | length) == 0 and ($told | length) == 0 then "FAIL the daemon started no launch of the taken task: \($said)"
    elif ($launches | length) != 1 or ($told | length) != 1 then "FAIL the taken task was not launched exactly once: \($said)"
    elif ($takes | length) != 1 then "FAIL the daemon saved \($takes | length) takes of the attempt: \($said)"
    elif $taken.definition.role != "implementer" or ($launches[0].claim_token | test("implementer") | not) then "FAIL the launched agent is no implementer: \($said)"
    else "PASS one launch of the taken task after two deliveries and a restart: \($said)" end')
else
  gave_back() {
    st source read "$source" work >"$dir/source-now.json" 2>/dev/null &&
      jq -e --arg task "$task" 'any(.tasks[]; .key == $task and .ready and .closed_at == null and (.attempt // "") == "")' "$dir/source-now.json" >/dev/null
  }
  heard() {
    st team read "$team" conversation architect >"$dir/architect-now.json" 2>/dev/null &&
      jq -e 'any(.[]; .kind == "message" and (.text // "" | contains("The daemon gave the task back")))' "$dir/architect-now.json" >/dev/null
  }
  within 900 "the task is open again" gave_back || say "the task is not open again"
  within 600 "the architect heard it" heard || say "the architect's conversation has no such message"
  sleep 240
  counts | keep daemon-end || unknown "the daemon's database cannot be read at the end"
  st source read "$source" work | keep source-end || unknown "the source's workflow cannot be read at the end"
  st team read "$team" published >"$dir/team-published.json" || unknown "the daemon's messages cannot be read"
  st team read "$team" conversation architect | keep architect-conversation || unknown "the architect's conversation cannot be read"
  sql "$dispatch_db" "select coalesce(json_agg(json_build_object('seq', e.seq, 'type', e.type, 'actor', e.actor, 'payload', e.payload) order by e.id), '[]')
    from events e where e.issue_key = '$source' and e.type like 'workflow.%'" | keep source-events || true
  sql "$legion_db" "select coalesce(json_agg(to_jsonb(s)), '[]') from slots s" | keep slots-after || true
  verdict=$(jq -rn --arg attempt "$attempt" --arg task "$task" --slurpfile daemon "$dir/daemon-end.json" --slurpfile work "$dir/source-end.json" \
    --slurpfile published "$dir/team-published.json" --slurpfile talk "$dir/architect-conversation.json" '
    def back: contains("The daemon gave the task back");
    (first($work[0].tasks[] | select(.key == $task)) // null) as $slot |
    [$daemon[0].grants[] | select(.attempt == $attempt and .release_id != null)] as $released |
    [$daemon[0].launches[] | select(.attempt == $attempt)] as $launches |
    ($daemon[0].told | length) as $queued |
    ([$published[0][]? | select(((.text // "") | back) or ((.payload // "") | tostring | back)) | select(.status != null and .status < 300) | .key] | unique | length) as $sent |
    ([$talk[0][] | select(.kind == "message" and ((.text // "") | back))] | length) as $heard |
    "slot ready \($slot.ready), held by \($slot.attempt // "none"), release \($slot.release_id // "none"), daemon releases \($released | length), launches \($launches | length), messages still in the outbox \($queued), sent through Envoy \($sent), in the conversation \($heard)" as $said |
    if $slot == null then "UNKNOWN Dispatch lost the task: \($said)"
    elif ($slot.ready | not) or ($slot.attempt // "") != "" then "FAIL the task did not go back open: \($said)"
    elif ($launches | length) > 0 then "FAIL the daemon launched the task that it could not start: \($said)"
    elif ($released | length) != 1 then "FAIL the daemon recorded \($released | length) releases of the attempt: \($said)"
    elif $queued > 1 or $sent != 1 or $heard != 1 then "FAIL the architect was not told exactly once: \($said)"
    else "PASS the task went back open once, and the architect heard it once: \($said)" end')
fi
say "$verdict"
case $verdict in
  PASS*) printf 'PASS agent-take %s: %s\n' "$case" "${verdict#PASS }"; exit 0 ;;
  FAIL*) printf 'FAIL agent-take %s: %s\n' "$case" "${verdict#FAIL }"; exit 1 ;;
  *) unknown "${verdict#UNKNOWN }" ;;
esac
