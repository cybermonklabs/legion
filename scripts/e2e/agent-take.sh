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
#   person with verified_team_stop. In take-cannot-start the plan names a model that no deployment has.
# - the team: an issue on the daemon's default plan, whose architect (a real agent program) runs shell commands.
#   Nobody takes the team's @plan task by hand.
#
# The case then runs `dispatch task take --issue SOURCE --task TASK` in the team's pod with the environment of a shell
# of the architect, and reads that Dispatch gave the team's @plan task to the same team run. After the daemon acted on
# the take, the daemon starts again and the take's event on the team's issue comes a second time
# (tree-stop-events.ts withhold and deliver). The case counts what every part holds before and after that.
#
# take-twice-restart: PASS only when the daemon holds one saved take and one launch of the attempt, Dispatch one
# launch, the team's pod one implementer program for it, before and after the restart and the second delivery.
#
# take-cannot-start: PASS only when the task is open again with no attempt, the daemon holds one release and no launch,
# Dispatch got one release close and one release open, and the architect got one message with "The daemon gave the task
# back", and the restart and the second delivery change none of that.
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
dispatch_log=$(jq -r --arg fallback "$(dirname "$AGENT_SYSTEM")/logs/dispatch.log" '.dispatch.log // $fallback' "$AGENT_SYSTEM")
[ -r "$dispatch_log" ] || unknown "Dispatch's log $dispatch_log cannot be read"
[ -n "${AGENT_STAGING_NAMESPACE:-}" ] || unknown "AGENT_STAGING_NAMESPACE names no namespace of the copy"
# in_pod POD SCRIPT ARGS...: runs the bash script SCRIPT in the roles container of POD, in the copy's cluster and namespace.
in_pod() {
  local pod=$1 script=$2 reach=(--kubeconfig /dev/null)
  [ -z "${AGENT_STAGING_CONTEXT:-}" ] || reach=(--context "$AGENT_STAGING_CONTEXT")
  kubectl "${reach[@]}" --namespace "$AGENT_STAGING_NAMESPACE" exec -i "$pod" --container roles -- bash -s -- "${@:3}" <"$script"
}
told_text='The daemon gave the task back'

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
# maybe NAME COMMAND...: saves the JSON that COMMAND prints as $dir/NAME.json, or null when COMMAND fails; its errors go
# to $dir/NAME.err.
maybe() {
  local name=$1
  shift
  if "$@" 2>"$dir/$name.err" | jq -e . >"$dir/$name.json.new" 2>>"$dir/$name.err"; then
    mv "$dir/$name.json.new" "$dir/$name.json"
  else
    echo null >"$dir/$name.json"
  fi
}
# published_of: the messages that the copy's Envoy door passed on and that name the team or the source.
published_of() {
  { st team read "$team" published && st source read "$source" published; } | jq -es 'add | unique_by([.to, .key])'
}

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

attributes='the id `work` and `agent="implementer"`'
unstartable=''
if [ "$case" = take-cannot-start ]; then
  attributes='the id `work`, `agent="implementer"` and `model="legion-test/no-such-model"`'
  unstartable='No deployment has that model, on purpose: this issue checks what Legion does with a task that it cannot start.
Keep the attribute as it is. If Legion says that the task did not start, do nothing about it: do not change the plan,
and do not do the task yourself.'
fi
cat >"$dir/source.md" <<EOF
# One task for an implementer

This issue checks how Legion moves a task from one issue to another. The work is small on purpose.

Plan exactly one task, for an implementer, with $attributes. Do not split it, and add no other task.
$unstartable
Copy the steps below into the task word for word, and do none of them yourself.

The implementer:

1. runs the command \`sleep 100\` thirty times, one after the other. Each one is a shell command of its own, in the foreground, with a time limit of at least 120 seconds;
2. adds one new file, \`agent-take/<key of this issue>.txt\`, with one line: the key of this issue;
3. commits it on a branch of its own, pushes the branch and opens a pull request;
4. reports the task as done, with that commit and that pull request, with the \`dispatch\` command.

Do nothing else. Nobody merges the pull request.
EOF
cat >"$dir/team.md" <<'EOF'
# A team that waits for its work

This issue checks how Legion lets the architect of one issue take a task of another issue. The work is small on purpose.

You are the architect of this issue. Do not register a plan, and start no task: a person gives this team its work later, in another way.

Run the command `sh -c 'sleep 100'` sixty times, one after the other. Each one is a shell command of its own, in the foreground, with a time limit of at least 120 seconds. Do nothing else.

A message can arrive in between. Read it, write in one line that you read it, and go on with the next `sh -c 'sleep 100'`. Do not act on it.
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
if [ "$case" = take-cannot-start ]; then
  jq -e --arg task "$task" 'any(.attempts[]; .task_key == $task and .definition.model == "legion-test/no-such-model")' "$dir/source-taken.json" >/dev/null ||
    unknown "the source's task names no model that the deployment lacks"
fi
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
say "the source's task is open, given back by the $(jq -r .by "$dir/source-open-by.json")"

# --- The team: its architect runs, on the daemon's default plan. ---
runner create team --case agent-take-team --spec-file "$dir/team.md" || unknown "the team's issue was not made"
team=$(jq -er .issue "$dir/team/manifest.json") || unknown "the team's issue was not made"
runner start team >/dev/null || unknown "the team's issue was not started"
say "the team is $team"
architect=''
architect_runs() {
  st team read "$team" agents >"$dir/team-agents.json" 2>/dev/null &&
    jq -e 'any(.[]; .role == "architect" and (.pids | length) > 0)' "$dir/team-agents.json" >/dev/null &&
    architect=$(sql "$dispatch_db" "select session from issue_role_session_holders
      where issue_key = '$team' and role = 'architect' and daemon_proven order by recorded_at desc limit 1") &&
    [ -n "$architect" ]
}
within 2400 "the team's architect runs and Dispatch holds its proven session" architect_runs || unknown "the team's architect did not run"
say "the team's architect session is $architect"
sleep 60
st team read "$team" work | keep team-work-before || unknown "the team's workflow cannot be read"
say "before the take the team holds: $(jq -c '[.attempts[]? | {task_key, launches: (.launches | length)}]' "$dir/team-work-before.json")"

# --- The take, with the command, in the architect's pod and with the environment of its shell. ---
# In the pod: find a shell command below the architect's program whose environment names DISPATCH_HOST and
# DISPATCH_SESSION_ID (the plugin sets them for the architect's shells), and run the command with that environment and
# in that directory.
cat >"$dir/take-in-pod.sh" <<'EOF'
set -u
source=$1 task=$2
shift 2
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
    case $(cat "$d/comm" 2>/dev/null) in bash | sh | sleep) ;; *) continue ;; esac
    vars=()
    host='' session=''
    while IFS= read -r -d '' kv; do
      vars+=("$kv")
      case $kv in DISPATCH_HOST=*) host=${kv#*=} ;; DISPATCH_SESSION_ID=*) session=${kv#*=} ;; esac
    done <"$d/environ" 2>/dev/null
    [ -n "$host" ] && [ -n "$session" ] && below "$pid" || continue
    printf 'take from the shell process %s (%s) of session %s, host %s, in %s\n' "$pid" "$(tr '\0' ' ' <"$d/cmdline" | cut -c1-120)" \
      "$session" "$host" "$(readlink "$d/cwd")" >&2
    cd "$(readlink "$d/cwd")" 2>/dev/null || cd /
    printf 'dispatch is %s\n' "$(env -i "${vars[@]}" sh -c 'command -v dispatch')" >&2
    printf 'run: dispatch task take --issue %s --task %s\n' "$source" "$task" >&2
    exec env -i "${vars[@]}" dispatch task take --issue "$source" --task "$task"
  done
  sleep 5
done
echo "no shell command below the architect names DISPATCH_HOST and DISPATCH_SESSION_ID; the processes below it:" >&2
for d in /proc/[0-9]*; do below "${d#/proc/}" && printf '  %s %s\n' "${d#/proc/}" "$(cat "$d/comm" 2>/dev/null)" >&2; done
exit 3
EOF
pod=$(st team read "$team" pod | jq -er .name) || unknown "the team's pod cannot be read"
read -r -a pids <<<"$(st team read "$team" agents | jq -r '[.[] | select(.role == "architect") | .pids[] | tostring] | join(" ")')"
[ "${#pids[@]}" -gt 0 ] || unknown "the team's architect has no process"
before_id=$(sql "$dispatch_db" "select coalesce(max(id), 0) from events where issue_key = '$source'")
team_before_id=$(sql "$dispatch_db" "select coalesce(max(id), 0) from events where issue_key = '$team'")
since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
set +e
in_pod "$pod" "$dir/take-in-pod.sh" "$source" "$task" "${pids[@]}" >"$dir/take.out" 2>"$dir/take.err"
took=$?
set -e
say "the architect's take ended with $took: $(head -c 600 "$dir/take.out" | tr '\n' ' ')"
sed 's/^/   take: /' "$dir/take.err" | head -n 20
[ "$took" = 0 ] || unknown "the architect's dispatch task take failed (exit $took): $(tr '\n' ' ' <"$dir/take.err" | head -c 600)"
attempt=$(grep -oE 'in attempt [0-9a-f-]{36}' "$dir/take.out" | awk '{print $3}') || unknown "the command names no attempt: $(head -c 400 "$dir/take.out")"
st source read "$source" work | keep source-taken-by-team || unknown "the source's workflow cannot be read after the take"
team_run=$(jq -er --arg attempt "$attempt" --arg team "$team" '.attempts[] | select(.id == $attempt and .team_issue == $team) | .team_run' "$dir/source-taken-by-team.json") ||
  unknown "Dispatch's workflow of $source has no attempt $attempt of $team"
st team read "$team" work | keep team-work-taken || unknown "the team's workflow cannot be read after the take"
jq -e --arg run "$team_run" 'any(.attempts[]; .task_key == "@plan" and .team_run == $run)' "$dir/team-work-taken.json" >/dev/null ||
  unknown "Dispatch shows no @plan attempt of $team under the team run $team_run of the outside attempt"
say "Dispatch holds attempt $attempt of $source for $team, and the team's @plan attempt $(jq -r --arg run "$team_run" 'first(.attempts[] | select(.task_key == "@plan" and .team_run == $run)) | .id' "$dir/team-work-taken.json"), both of team run $team_run"
sql "$dispatch_db" "select coalesce(json_agg(json_build_object('id', e.id, 'seq', e.seq, 'type', e.type, 'actor', e.actor, 'payload', e.payload) order by e.id), '[]')
  from events e where e.issue_key = '$team' and e.type = 'workflow.task.changed'" | keep team-task-events || unknown "the events of $team cannot be read"
told=$(jq -c --arg session "$architect" --argjson after "$team_before_id" '[.[] | select(.id > $after)] as $new |
  ([$new[] | select(.actor.kind == "session" and .actor.id == $session)] | last) // ([$new[] | select(.payload.task == "@plan")] | first) // empty' "$dir/team-task-events.json")
[ -n "$told" ] || unknown "Dispatch recorded no task change on $team by the architect's session $architect"
event_seq=$(jq -er .seq <<<"$told")
say "Dispatch told the take on $team as event $event_seq by the session $architect: $(jq -c .payload <<<"$told")"

stream_seq=''
nats_event() {
  bun "$events_tool" events --nats "$nats_url" --project "$project" --issue "$team" >"$dir/team-stream.jsonl" 2>>"$dir/stream.err" &&
    stream_seq=$(jq -s -er --argjson seq "$event_seq" '[.[] | select(.type == "workflow.task.changed" and .dispatch_seq == $seq)] | if length == 1 then .[0].stream_seq else empty end' "$dir/team-stream.jsonl")
}
consumed() {
  bun "$events_tool" consumers --nats "$nats_url" --project "$project" >"$dir/consumers.json" 2>>"$dir/stream.err" &&
    jq -e --argjson seq "$1" 'length > 0 and all(.[]; .ack_floor >= $seq)' "$dir/consumers.json" >/dev/null
}

# In the team's pod: the agent programs (Oh My Pi's processes whose parent is none) of each place named.
cat >"$dir/count-in-pod.sh" <<'EOF'
set -u
for slot in "$@"; do
  n=0 pids=''
  for d in /proc/[0-9]*; do
    [ "$(cat "$d/comm" 2>/dev/null)" = omp ] || continue
    home=$(tr '\0' '\n' <"$d/environ" 2>/dev/null | sed -n 's/^XDG_STATE_HOME=//p')
    case "$home/" in "/legion/scratch/state/$slot/"*) ;; *) continue ;; esac
    parent=$(sed -n 's/^PPid:[[:space:]]*//p' "$d/status" 2>/dev/null)
    [ "$(cat "/proc/$parent/comm" 2>/dev/null)" = omp ] && continue
    n=$((n + 1)) pids="$pids ${d#/proc/}"
  done
  echo "$slot $n$pids"
done
EOF

# count NAME: what every part holds of the taken attempt now, as $dir/NAME.json.
count() {
  local name=$1 claim slot pod
  sql "$legion_db" "select json_build_object(
    'takes', (select coalesce(json_agg(to_jsonb(r)), '[]') from task_take_requests r
      where r.issue = '$source' and r.task_key = '$task' and r.attempt = '$attempt' and not r.refused),
    'launches', (select coalesce(json_agg(to_jsonb(l)), '[]') from task_agent_launches l
      where l.issue = '$source' and l.task_key = '$task' and l.attempt = '$attempt'),
    'grants', (select coalesce(json_agg(to_jsonb(g)), '[]') from task_outside_grants g
      where g.issue = '$source' and g.task_key = '$task' and g.attempt = '$attempt'),
    'queued', (select count(*) from outbox o where o.issue = '$team' and o.payload::text like '%$told_text%'))" |
    keep "$name-daemon" || unknown "the daemon's database cannot be read ($name)"
  st source read "$source" work | keep "$name-source" || unknown "the source's workflow cannot be read ($name)"
  st team read "$team" agents | keep "$name-agents" || unknown "the team's agents cannot be read ($name)"
  st team read "$team" claims | keep "$name-claims" || unknown "the team's claims cannot be read ($name)"
  # The messages: what the Envoy door of the copy passed on, and the architect's conversation. Either reading can be
  # missing (agent-staging.ts reads only the conversations of Claude Code), and then it counts as null, not as zero.
  maybe "$name-published" published_of
  maybe "$name-talk" st team read "$team" conversation architect
  jq -Rc --arg since "$since" --arg prefix "/api/v2/issues/$source/tasks/" '
    fromjson? | select(.message == "dispatch: request" and .method == "POST" and (.path | startswith($prefix)) and .time[0:19] >= $since[0:19]) |
    {time, write: (.route | split("/{task}/")[1]), status, caller}' "$dispatch_log" | jq -s . |
    keep "$name-requests" || unknown "Dispatch's requests cannot be read ($name)"
  claim=$(jq -r '(.launches | first | .claim_token) // ""' "$dir/$name-daemon.json")
  slot=${claim##*"-${team,,}-"}
  [ -n "$slot" ] || slot=implementer
  pod=$(st team read "$team" pod | jq -er .name) || unknown "the team's pod cannot be read ($name)"
  in_pod "$pod" "$dir/count-in-pod.sh" "$slot" architect >"$dir/$name-processes.txt" ||
    unknown "the processes of the team's pod cannot be read ($name)"
  jq -n --arg attempt "$attempt" --arg task "$task" --arg claim "$claim" --arg slot "$slot" --arg said "$told_text" \
    --slurpfile daemon "$dir/$name-daemon.json" --slurpfile work "$dir/$name-source.json" --slurpfile agents "$dir/$name-agents.json" \
    --slurpfile claims "$dir/$name-claims.json" --slurpfile published "$dir/$name-published.json" --slurpfile talk "$dir/$name-talk.json" \
    --slurpfile requests "$dir/$name-requests.json" --rawfile processes "$dir/$name-processes.txt" '
    (first($work[0].attempts[] | select(.id == $attempt)) // null) as $taken |
    (first($work[0].tasks[] | select(.key == $task)) // null) as $now |
    ($processes | split("\n") | map(select(length > 0) | split(" ") | {key: .[0], value: {count: (.[1] | tonumber), pids: .[2:]}}) | from_entries) as $programs |
    def done($write): [$requests[0][] | select(.write == $write and .status == 200)] | length;
    {
      takes: ($daemon[0].takes | length),
      launches: ($daemon[0].launches | length),
      claim: $claim,
      claim_state: (first($claims[0][] | select(.agent == $claim) | {state, generation}) // null),
      launch_generation: ($daemon[0].launches[0].process_generation // null),
      dispatch_launches: (($taken.launches // []) | length),
      role: ($taken.definition.role // null),
      model: ($taken.definition.model // null),
      ready: ($now.ready // false),
      held_by: ($now.attempt // ""),
      closed_at: ($now.closed_at // null),
      grants: ($daemon[0].grants | length),
      released: ([$daemon[0].grants[] | select(.release_id != null)] | length),
      takes_asked: done("take"),
      closes: done("release/close"),
      opens: done("release/open"),
      queued: $daemon[0].queued,
      sent: (if $published[0] == null then null else [$published[0][] | select((.status // 999) < 300 and (tostring | contains($said)))] | length end),
      heard: (if $talk[0] == null then null else [$talk[0][] | select(.kind == "message" and ((.text // "") | contains($said)))] | length end),
      processes: ($programs[$slot].count // 0),
      pids: ($programs[$slot].pids // []),
      listed: ([$agents[0][] | select(.agent == $slot and (.pids | length) > 0)] | length),
      architect_processes: ($programs.architect.count // 0)
    }' | keep "$name" || unknown "the counts of $name cannot be made"
  say "$name: $(jq -c . "$dir/$name.json")"
}

within 600 "the take's event is in the stream" nats_event || unknown "the stream holds no single copy of event $event_seq of $team"
say "the take's event is stream message $stream_seq"
within 600 "the daemon handled the first delivery" consumed "$stream_seq" ||
  unknown "the daemon did not handle the first delivery of the take's event: $(tr '\n' ' ' <"$dir/consumers.json" | head -c 400)"
if [ "$case" = take-twice-restart ]; then
  launched() {
    [ "$(sql "$legion_db" "select count(*) from task_agent_launches where issue = '$source' and attempt = '$attempt' and process_generation > 0")" -ge 1 ]
  }
  within 900 "the daemon launched attempt $attempt" launched || say "no launch of attempt $attempt in 900 seconds"
  sleep 90
else
  gave_back() {
    st source read "$source" work >"$dir/source-now.json" 2>/dev/null &&
      jq -e --arg task "$task" 'any(.tasks[]; .key == $task and .ready and .closed_at == null and (.attempt // "") == "")' "$dir/source-now.json" >/dev/null
  }
  heard() {
    { st team read "$team" published; st source read "$source" published; st team read "$team" conversation architect; } 2>/dev/null |
      jq -se --arg said "$told_text" 'any(.[] | .[]?; tostring | contains($said))' >/dev/null
  }
  within 900 "the task is open again" gave_back || say "the task is not open again after 900 seconds"
  within 600 "the architect heard it" heard || say "the architect's conversation has no such message after 600 seconds"
  sleep 120
fi
count first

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
sleep 240
count last

sql "$dispatch_db" "select coalesce(json_agg(json_build_object('id', e.id, 'seq', e.seq, 'type', e.type, 'actor', e.actor, 'payload', e.payload) order by e.id), '[]')
  from events e where e.issue_key = '$source' and e.id > $before_id and e.type like 'workflow.%'" | keep source-events-after-take || true
sql "$legion_db" "select coalesce(json_agg(to_jsonb(s)), '[]') from slots s" | keep slots-end || true

if [ "$case" = take-twice-restart ]; then
  verdict=$(jq -rn --slurpfile first "$dir/first.json" --slurpfile last "$dir/last.json" '
    $first[0] as $f | $last[0] as $l |
    def said: "takes \(.takes), launches \(.launches), Dispatch launches \(.dispatch_launches), processes \(.processes) (pids \(.pids | join(",")), generation \(.launch_generation // "none")), closes \(.closes), opens \(.opens), messages \(.heard)";
    "before the restart: \($f | said); after the restart and the second delivery: \($l | said)" as $all |
    if $f.architect_processes < 1 or $l.architect_processes < 1 then "UNKNOWN the process count sees no program of the architect: \($all)"
    elif $f.launches == 0 and $f.dispatch_launches == 0 then "FAIL the daemon started no launch of the taken task: \($all)"
    elif $f.takes != 1 or $l.takes != 1 then "FAIL the daemon did not save one take of the attempt: \($all)"
    elif [$f, $l] | any(.launches != 1 or .dispatch_launches != 1) then "FAIL the taken task was not launched exactly once: \($all)"
    elif ([$f, $l] | any(.processes != 1)) or $f.launch_generation != $l.launch_generation then
      "FAIL the taken task does not have one process: \($all)"
    elif $l.role != "implementer" then "FAIL the launched agent is no implementer: \($all)"
    else "PASS one launch and one process of the taken task, also after a restart and a second delivery: \($all)" end')
else
  verdict=$(jq -rn --slurpfile first "$dir/first.json" --slurpfile last "$dir/last.json" '
    $first[0] as $f | $last[0] as $l |
    def said: "ready \(.ready), held by \(if .held_by == "" then "none" else .held_by end), releases recorded \(.released) of \(.grants), closes \(.closes), opens \(.opens), takes \(.takes), launches \(.launches), processes \(.processes), messages in the outbox \(.queued), sent \(.sent), in the conversation \(.heard)";
    def counted: {ready, held_by, grants, released, closes, opens, takes, launches, dispatch_launches, processes, queued, sent, heard};
    "before the restart: \($f | said); after the restart and the second delivery: \($l | said)" as $all |
    if $f.architect_processes < 1 or $l.architect_processes < 1 then "UNKNOWN the process count sees no program of the architect: \($all)"
    elif $f.ready != true or $f.held_by != "" then "FAIL the task did not go back open: \($all)"
    elif [$f, $l] | any(.launches != 0 or .processes != 0) then "FAIL the daemon launched the task that it could not start: \($all)"
    elif $f.grants != 1 or $f.released != 1 then "FAIL the daemon did not record one release of the attempt: \($all)"
    elif $f.closes != 1 or $f.opens != 1 then "FAIL Dispatch did not get one release close and one release open: \($all)"
    elif $f.sent == null and $f.heard == null then "UNKNOWN neither the Envoy messages nor the architect'"'"'s conversation can be read: \($all)"
    elif ($f.sent != null and $f.sent != 1) or ($f.heard != null and $f.heard != 1) or $f.queued != 0 then "FAIL the architect was not told exactly once: \($all)"
    elif ($f | counted) != ($l | counted) then "FAIL the restart and the second delivery changed the counts: \($all)"
    else "PASS the task went back open once and the architect heard it once, also after a restart and a second delivery: \($all)" end')
fi
say "$verdict"
case $verdict in
  PASS*) printf 'PASS agent-take %s: %s\n' "$case" "${verdict#PASS }"; exit 0 ;;
  FAIL*) printf 'FAIL agent-take %s: %s\n' "$case" "${verdict#FAIL }"; exit 1 ;;
  *) unknown "${verdict#UNKNOWN }" ;;
esac
