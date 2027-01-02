#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
agent-rollout.sh: on staging, a project moves to the launcher's agents, back, and forward again

  agent-rollout.sh --roles all|ROLE[,ROLE] --busy-spec FILE --report-spec FILE --run-dir DIR
                   [--control open-task|every-role]
  agent-rollout.sh --roles ROLE --old-pod FILE --run-dir DIR [--control conversation]
  agent-rollout.sh --self-test

The script sets acp_roles to the roles, to none, and to the roles again. At each of these moves one
agent is in a turn, one task is ready and not started, and one report waits for the answer of Dispatch.
  --busy-spec     asks for a plan with at least four tasks of the implementer, each 15 minutes of work
                  or more, with no order between them, so the next task is ready while the agent works
  --report-spec   asks for a plan with one short task after another, so at each move one of its agents
                  reports. For --roles all it has a task for each role that takes tasks
With --roles all every role moves. With fewer, one of the two issues must also merge, and agents of both
ways must have worked on it.

--old-pod makes one move, with the steps of a project that has old pods: the project is paused, acp_roles is
set and the daemon starts again, the pod of the issue ends, and the project goes on. FILE asks for a plan with
the tasks code and length of the agent first, the task wait of the agent second, and the task tell of first
after those three. Before the move code and length are done, and second has declared a wait in its task.

--control makes the run fail on purpose:
  open-task       the daemon loses the open tasks of the busy issue when it goes back
  conversation    for --old-pod: the stored conversations of the issue are deleted when its pod has ended
  every-role      the setting gets every role, whatever --roles says. It is UNKNOWN before anything is
                  made while the launcher cannot run the program of a role of the project

staging-run.ts makes, starts, reads and cleans up both issues, with its STAGING_RUN_* settings.
AGENT_ROLLOUT_SITE is an absolute executable of the staging environment, and agent-rollout-staging.ts
beside this script without that setting. It finds --run-dir in AGENT_ROLLOUT_DIR, and is called as
  SITE setting               prints acp_roles as it is now, a JSON list. At the end the script puts back
                             what it read at the start
  SITE roles [ROLE...]       writes acp_roles (the one word "all" is every role), starts the daemon
                             again, and returns when the new one serves
  SITE immovable ROLE...     prints those of the roles that the launcher cannot run in this project, a JSON
                             list, and writes nothing. The one word "all" is every role
  SITE hold on|off ISSUE     while on, a report of ISSUE gets no answer of Dispatch, neither from a pod
                             nor from the daemon, and every other request works
  SITE restart AGENT N       ends the program of start N of the agent between two turns, and the daemon
                             starts it again for its work. When the agent is in a turn, it waits up to
                             a minute for the end of the turn and acts before the next one. Exit 3:
                             nothing was ended, because the turn went on or the agent has another
                             start by now. The script asks again
  SITE records AGENT DIR     writes two files into DIR. older has the saved conversation of the agent
                             and the record file of the older Envoy plugin, as JSON lines. launcher has
                             the journal of the agent's launcher, its state.json
  SITE lose ISSUE [ROLE...]  for --control open-task: as SITE roles, but the daemon that then starts knows no
                             open task of ISSUE
  SITE pause on|off ISSUE    pauses the project of ISSUE, or lets it go on
  SITE end-pod ISSUE         ends the pod of ISSUE and its disk, so that the next start makes a new one, and
                             returns when the pod is gone
  SITE forget ISSUE          for --control conversation: deletes the stored conversations of the agents of ISSUE
  SITE conversation ISSUE AGENT  prints what the agent with this name in the plan got, called and said, a JSON
                             list of {"kind": "message"|"call"|"result"|"answer", "text": TEXT...}
  SITE work ISSUE            prints the answer of the staging Dispatch to
                             GET /api/v2/issues/ISSUE/workflow
  SITE agents ISSUE...       prints what the daemon and the pods say now:
    {"daemon": {"start": TEXT, "roles": [ROLE...]},
     "agents": [{"agent": CLAIM, "issue": ISSUE, "role": ROLE, "generation": N, "way": "v1"|"v2",
                 "living": BOOL, "turn": BOOL,
                 "conversation": {"id": ID, "first": TEXT, "entries": N} or null}...],
     "reports": [{"attempt": ID, "launch": N, "answer": TEXT or null}...]}
    start names this start of the daemon, and roles is the acp_roles that it read, each role by its name.
    agents has each start of an agent of the issues, and of the controller, since the run began. way is
    how this start was ordered, v2 by the launcher. first is the ID of the first entry of the stored
    conversation, and entries is their number. reports has each report that an agent of the issues saved.

AGENT_ROLLOUT_SCENE, _SETTLE, _END, _QUIET and _CALL are limits in seconds: for the three things before a
move (7200), for what comes after it (7200), for the last tasks (28800), for a task on which nobody works
before it is lost (900), and for one call of SITE or staging-run.ts (1800).
At its end, also after INT, TERM or HUP, the script puts acp_roles back before it reads and cleans up the
issues. It takes at most three minutes for that, and says so at once when it did not see it done.

Exit 0: nothing was lost in any move. Exit 1: something was. Exit 2: UNKNOWN, the run did not show it.
EOF
}

root=$(cd "$(dirname "$0")/../.." && pwd)
unknown() {
  printf 'UNKNOWN %s\n' "$*" >&2
  exit 2
}

work_of() {
  jq --arg issue "$1" '{
    merged: (if .status == "done" and any(.pull_requests[]?; .state == "merged") then [$issue] else [] end),
    tasks: [.tasks[] | {issue: $issue, id, key, role, ready, cancelled}],
    attempts: [.attempts[] | {issue: $issue, id, task, agent: ([.launches[].agent_key // empty] | last),
      launches: (.launches | length), open: ([.launches[] | select(.ended_at == null and (.retired | not))] | length),
      report: (.report.id // null), from: (.report.launch // null), counts: (.report.status // "" | IN("accepted", "applied")),
      inputs: ([.inputs[]?.attempt] | sort), decision: (.decision // null)}],
    waits: [.people.waits[]? | .task_wait | objects | {issue: $issue, attempt, wake: .wake_at, ended: (.ended_at // null)}]}'
}

shown_twice() {
  [ -s "$1/older" ] && [ -s "$1/launcher" ] || return 1
  jq -cn --slurpfile older "$1/older" --slurpfile launcher "$1/launcher" '
    def version: sub("\\+00:00$"; "Z") | if test("\\.[0-9]+Z$") then sub("\\.?0*Z$"; "Z") else . end;
    def post: if .edited_at == null then .id else "\(.id)@\(.edited_at | version)" end;
    def ids: .eventId, .moreEventIds[]?, (.person | objects | post);
    def shown:
      (objects | select(.kind? == "completion" and .payload?.outcome?.shown? == true) | .payload.identity | ids),
      (objects | select(.customType? == "envoy-message") | .details?.envoyIdentity? | objects | ids),
      (strings | select(test("^(The [^\n]* plugin sent a message:\n)?envoy:\n")) | capture("\n  id: (?<id>[^\n]+)").id);
    [$older[] | .. | shown | select(. != null)] as $before
    | if ($launcher | length) != 1 or $launcher[0].v != 1 then error("no journal") else $launcher[0].messages // {} end
    | [to_entries[] | select(.value.proof != null) | .key | select(IN($before[]))] | unique' 2>/dev/null || return 1
}

defs='
  def waiting: . as $look | .tasks[] | select(.ready and (.cancelled | not)) | .id as $id
    | select(any($look.attempts[]; .task == $id and .launches > 0) | not);
  def busy: .agents[] | select(.living and .turn);
  def unanswered: .reports[] | select(.answer == null);
  def newest($agent): [.agents[] | select(.agent == $agent)] | max_by(.generation);
  def unreported($agent): . as $look | .attempts[] | select(.agent == $agent and .launches > 0 and .report == null) | .id
    | select(. as $id | any($look | unanswered; .attempt == $id) | not);
  def answered($before): . as $now | all($before | unanswered; . as $r | any($now.attempts[]; .id == $r.attempt and .report != null));
  def done: . as $now | [.attempts[] | select(.counts) | .task] + [.tasks[] | select(.cancelled) | .id];
  def at_work($task): . as $now
    | any(busy; .agent as $agent | (.issue == $task.issue and .role == $task.role) or any($now.attempts[]; .task == $task.id and .agent == $agent));
  def begun($one): .agent == $one.agent and .generation == $one.generation;
  def every_role: ["architect", "planner", "implementer", "tester", "reviewer", "merger", "controller"];
  def forward($move): $move % 2 == 1;
  def want($roles; $move; $role): if forward($move) and ($roles == "all" or ($role | IN($roles | split(",")[]))) then "v2" else "v1" end;
'

judge() {
  jq -r --arg roles "$1" "$defs"'
    . as $run | .end as $end | .restarts as $restarts |
    [range(1; 4) as $n | select($run | has("before-\($n)") and has("during-\($n)") and has("after-\($n)"))
      | {n: $n, before: $run["before-\($n)"], during: $run["during-\($n)"], after: $run["after-\($n)"], next: ($run["before-\($n + 1)"] // $end)}] as $moves |
    [$moves[] | .before, .during, .after] as $looks |
    [($looks[], $end).agents[]] as $starts |
    def same($one): .attempt == $one.attempt and .launch == $one.launch;
    def set_for($move): if forward($move) | not then . == []
      elif $roles == "all" then every_role - . == [] else sort == ($roles | split(",") | sort) end;
    def read: .conversation | select(.id != null and .first != null and .entries != null);
    def talk($generation): [.[] | select(.generation == $generation) | read];
    def breaks($was): .id != $was.id or .first != $was.first or .entries < $was.entries;
    def worked: group_by([.agent, .generation])[] | select(any(.[]; .turn) or (map(select(.living) | .conversation.entries // 0) | unique | length > 1)) | .[0];

    (range(1; 4) as $n | select(any($moves[]; .n == $n) | not) | "UNKNOWN move \($n): it was not made"),
    ($moves[] | .n as $n | .before as $b | .during as $d | .after as $a | "UNKNOWN move \($n): " as $at |
      (if [$b | busy] == [] then $at + "no agent was in a turn" else empty end),
      (if [$b | waiting] == [] then $at + "no task was ready and not started" else empty end),
      (if [$b | unanswered] == [] then $at + "no report waited for its answer" else empty end),
      (if any($b, $d; (.daemon.start // "") == "") or $b.daemon.start == $d.daemon.start then $at + "the daemon did not start again" else empty end),
      (if ($b.daemon.roles | set_for($n - 1)) and ($d.daemon.roles | set_for($n)) and ($a.daemon.roles | set_for($n)) then empty
        else $at + "acp_roles was \($b.daemon.roles | tojson), then \($d.daemon.roles | tojson), then \($a.daemon.roles | tojson)" end),
      (if any($b | unanswered; . as $r | any($d.reports[]; same($r) and .answer != null)) then $at + "the report got its answer too early" else empty end)),

    ($moves[] | .n as $n | .before as $b | .during as $d | .after as $a | .next as $next | "move \($n): " as $at |
      ($b | busy | . as $one
        | (any($d.agents[]; begun($one) and .living) | not) as $gone
        | any($d.agents[], $a.agents[]; .agent == $one.agent and .generation > $one.generation) as $newer
        | if $gone or ($newer and (any($restarts[]; begun($one)) | not)) then $at + "\(.agent) was stopped in its turn"
          elif $newer | not then "UNKNOWN " + $at + "\(.agent) was in a turn and did not start again" else empty end),
      ($b.agents[] | select(.living and (.turn | not) and .way != want($roles; $n; .role)) | . as $one
        | select(any($next.agents[]; begun($one) and .living)) | "UNKNOWN " + $at + "\(.agent) still runs its program from before the move"),
      ([($d, $a, $next).agents[] | . as $one | select(any($b.agents[]; begun($one)) | not)] | unique_by([.agent, .generation])[] | . as $one
        | want($roles; $n; .role) as $want | select(.way != $want)
        | (if any($d.agents[]; begun($one)) and .way == want($roles; $n - 1; .role) then "UNKNOWN " else "" end)
          + $at + "\(.agent) started as \(.way), want \($want)")),

    ([$looks[], $end] | to_entries | map(.key as $look | .value.agents[] | {$look, agent, generation, conversation}) | group_by(.agent)[]
      | . as $seen | (map(.generation) | unique) as $lives | range(1; $lives | length) as $life
      | ([$seen[] | select(.generation == $lives[$life]) | .look] | min) as $look
      | "move \([($look + 2) / 3 | floor, 1] | max): " as $at | $seen[0].agent as $agent
      | (($seen | map(select(.look < $look)) | talk($lives[$life - 1]) | last) // ($seen | talk($lives[$life - 1]) | first)) as $was
      | ($seen | talk($lives[$life]) | first) as $is
      | if $was == null or $is == null then "UNKNOWN " + $at + "the conversation of \($agent) cannot be compared"
        elif $is | breaks($was) then $at + "\($agent) does not go on in its conversation"
        else empty end),
    ([[$looks[], $end] | to_entries | map(.key as $look | .value.agents[] | {$look, agent, generation, read: read}) | group_by([.agent, .generation])[]
        | . as $seen | range(1; length) as $at | .[$at] | select(.read | breaks($seen[$at - 1].read)) | .agent] | unique[]
      | "\(.) does not go on in the conversation of one start"),

    ([($looks[], $end) | .agents | map(select(.living)) | group_by(.agent)[] | select(length > 1) | .[0].agent] | unique[]
      | "two programs of \(.) lived at once"),
    (($end | done) as $done
      | [$looks[] | . as $look | (waiting, (.tasks[] | select(.id as $id | any($look.attempts[]; .task == $id and .launches > 0))))]
      | unique_by(.id)[] | select(.id | IN($done[]) | not) | . as $task
      | if any($end.tasks[]; .id == $task.id) | not then "the task \(.key) of \(.issue) is lost: Dispatch no longer has it"
        elif $end | at_work($task) then "UNKNOWN an agent still works on the task \(.key) of \(.issue)"
        else "the task \(.key) of \(.issue) is lost: nobody works on it and no report of it counts" end),
    ($end.attempts[] | .id as $id | (1 + ([$restarts[] | select(any(.attempts[]; . == $id)) | [.agent, .generation]] | unique | length)) as $most
      | select(.launches > $most) | "the attempt \(.id) of \(.issue) was started \(.launches) times, want \($most)"),
    ([($looks[], $end).attempts | group_by(.task)[] | select((map(.open) | add) > 1) | .[0].task] | unique[] | "two agents worked on the task \(.) at once"),
    ($end.attempts | group_by([.task, .inputs])[] | map(select(.counts and (.decision // "pass") == "pass")) | select(length > 1)
      | "the task \(.[0].task) was done \(length) times: \(map(.id) | join(" and "))"),
    ([$looks[] | unanswered | {attempt, launch}] | unique[] | . as $r | ([$end.attempts[] | select(.id == $r.attempt)] | first)
      | if .report == null then "the report of launch \($r.launch) of the attempt \($r.attempt) is lost"
        elif .from != $r.launch then "the attempt \($r.attempt) counts the report of launch \(.from), want \($r.launch)"
        elif .counts | not then "the report of launch \($r.launch) of the attempt \($r.attempt) does not count" else empty end),
    ([($looks[], $end).attempts[] | select(.report != null) | {id, report}] | unique | group_by(.id)[] | select(length > 1)
      | "the attempt \(.[0].id) has \(length) reports"),

    (if $roles == "all"
      then every_role - [$starts[] | select(.way == "v2") | .role]
        | select(. != []) | "UNKNOWN no agent of these roles started as v2: \(join(", "))"
      elif $end.merged == [] then "UNKNOWN no issue merged"
      elif any($end.merged[]; . as $issue | [$starts | worked | select(.issue == $issue) | .way] | unique | length > 1) then empty
      else "\($end.merged | join(" and ")) merged without work by agents of both ways" end),

    (if $run.shown == [] then "UNKNOWN no agent changed its way, so no records of messages were compared" else empty end),
    ($run.shown[] | if .ids == null then "UNKNOWN the records of the messages of \(.agent) cannot be read"
      elif .ids != [] then "\(.agent) got \(.ids | length) messages from both programs: \(.ids | join(" "))" else empty end)
  '
}

one_move='
  def tries($key): first(.tasks[] | select((.key // .id) | test("(^|#)\($key)(@[0-9]+)?$")) | .id) as $id | .attempts[] | select(.task == $id);
  def counts($key): any(tries($key); .counts);
  def named($who): [{first: ["code", "length", "tell"], second: ["wait"]}[$who][] as $key | tries($key) | .agent] as $names
    | .agents[] | select(.agent | IN($names[]));
  def between: . as $look | [busy] == [] and all("first", "second"; . as $who | any($look | named($who); .living and .way == "v1"))
    and counts("code") and counts("length") and [tries("tell")] == [] and ([tries("wait") | [.launches > 0, .report]] == [[true, null]])
    and any(tries("wait") as $try | .waits[]? | select(.attempt == $try.id); .ended == null);
  def secs: sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601;
  def told: . as $look | all("tell", "wait"; . as $key | $look | counts($key));
'
judge_old_pod() {
  jq -r --arg roles "$1" "$defs$one_move"'
    .before as $b | .during as $d | .end as $e | .talks as $talks | .answer as $answer |
    def since($who): $talks[$who] | .end[(.before | length):][];
    (if $b.daemon.start == $d.daemon.start then "UNKNOWN the daemon did not start again" else empty end),
    (if $b.daemon.roles == [] and ($d.daemon.roles | sort) == ($roles | split(",") | sort) then empty
      else "UNKNOWN acp_roles was \($b.daemon.roles | tojson), then \($d.daemon.roles | tojson)" end),
    (if $b | between then empty
      else "UNKNOWN when the pod ended, first was not done with its two tasks, or second did not wait in its task, both the old way" end),

    ("first", "second" | . as $who
      | ([$b | named($who)] | max_by(.generation)) as $was
      | [$e.agents[] | select([.agent, .generation, .way] | IN($b.agents[] | [.agent, .generation, .way]) | not)] as $new
      | [$e | named($who) | select(IN($new[]))] as $starts
      | ($starts | last | .conversation) as $is
      | if $was.conversation == null then "UNKNOWN the conversation of \($who) before the move was not read"
        elif $starts == [] and any($new[]; .conversation == null) then "UNKNOWN the conversation of \($who) after the move was not read"
        elif $starts == [] then "\($who) did not start again"
        elif any($starts[]; .way != "v2") then "\($who) started as v1, want v2"
        elif $is == null then "UNKNOWN the conversation of \($who) after the move was not read"
        elif $is.id != $was.conversation.id or $is.first != $was.conversation.first or $is.entries <= $was.conversation.entries
          then "\($who) does not go on in its conversation"
        elif any(since($who); .kind == "call" and (.text | contains("dispatch task start"))) then empty
        else "\($who) did not get its task with dispatch task start" end),

    ([$talks.first.before[] | select(.kind == "result") | .text | scan("code-[0-9a-f]{8}")] | unique) as $words
      | if ($words | length) != 1 then "UNKNOWN the conversation of first before the move has \($words | length) words, want 1"
        elif $answer | tostring | contains($words[0]) then "UNKNOWN the word stands in Dispatch, so first can read it there"
        elif any(since("first"); (.kind | IN("call", "answer")) and (.text | contains($words[0]))) then empty
        else "first does not name the word from before the move" end,

    (if $e | counts("tell") then empty else "the task tell has no report that counts" end),
    ([$e | tries("wait")] | if any(.counts) | not then "the task wait has no report that counts"
      elif length > 1 then "the task wait was tried \(length) times, want 1"
      elif .[0].launches > 2 then "the task wait was started \(.[0].launches) times, want 2 at most" else empty end),
    ($e | tries("wait") as $try | .waits[]? | select(.attempt == $try.id and .ended != null and (.ended | secs) < (.wake | secs))
      | "the task wait came again \((.wake | secs) - (.ended | secs)) seconds before its wait ended")
  '
}

stands() { jq -e "$defs"'[busy] != [] and [waiting] != [] and [unanswered] != []' "$1" >/dev/null; }

due() {
  jq -r --slurpfile during "$1" "$defs"'
    . as $now | .agents[] | select(.living) | . as $one
    | select(any($during[0].agents[]; begun($one)))
    | select(any($now | unanswered; .attempt as $id | any($now.attempts[]; .id == $id and .agent == $one.agent)) | not)
    | [.agent, .generation] | @tsv' "$2"
}

moved() {
  jq -e --arg roles "$roles" --argjson move "$move" --slurpfile before "$1" "$defs"'
    . as $now | answered($before[0]) and all($before[0] | busy; . as $old | ($now | newest($old.agent))
      | .generation > $old.generation and .conversation.entries > $old.conversation.entries)
    and all($before[0].agents[] | select(.living and .way != want($roles; $move; .role)); . as $old
      | any($now.agents[]; begun($old) and .living) | not)' "$2" >/dev/null
}

each_at_work() {
  jq -e --slurpfile before "$1" "$defs"'
    . as $now | done as $done | answered($before[0]) and all($before[0].tasks[], .tasks[]; . as $task
      | (.id | IN($done[])) or ($now | at_work($task)) or ((.ready or any($now.attempts[]; .task == $task.id)) | not))' "$2" >/dev/null
}

finished() {
  jq -e --arg roles "$1" "$defs"'
    . as $now | done as $done | ($roles == "all" or .merged != []) and all(.tasks[]; (.id | IN($done[])) or (.issue | IN($now.merged[])))' "$2" >/dev/null
}

call_limit=${AGENT_ROLLOUT_CALL:-1800}
site() { timeout --foreground -k 5 "$call_limit" env AGENT_ROLLOUT_DIR="$dir" "$AGENT_ROLLOUT_SITE" "$@"; }
runner() { timeout --foreground -k 30 "$call_limit" bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir/$2" "${@:3}"; }
issue_of() { jq -er .issue "$dir/$1/manifest.json"; }

look() {
  local issue
  site agents "$busy_issue" ${report_issue:+"$report_issue"} >"$dir/look-agents.json" || return 1
  for issue in "$busy_issue" ${report_issue:+"$report_issue"}; do
    site work "$issue" >"$dir/look-answer.json" && work_of "$issue" <"$dir/look-answer.json" || return 1
  done | jq -s '{merged: map(.merged) | add, tasks: map(.tasks) | add, attempts: map(.attempts) | add, waits: map(.waits) | add}' >"$dir/look-work.json" || return 1
  jq -s '.[0] + .[1]' "$dir/look-agents.json" "$dir/look-work.json" >"$1.new" && mv "$1.new" "$1"
}

last_look() {
  jq -rs '(.[0] + .[1]) as $look | [
      ($look.agents[] | "\(.agent) \(.generation) \(.way) \(if .living | not then "ended" elif .turn then "in a turn" else "idle" end)"),
      ($look.tasks[] | . as $task | "task \(.key // .id): " +
        ([$look.attempts[] | select(.task == $task.id) | "\(.launches) starts of \(.agent), \(if .counts then "done" elif .report then "reported" else "open" end)"] | join("; ")))
    ] | join(" | ")' "$dir/look-agents.json" "$dir/look-work.json" 2>/dev/null || echo "nothing was read"
}
within() {
  local until=$((SECONDS + $1)) what=$2 tell=$((SECONDS + 120))
  shift 2
  until "$@"; do
    [ "$SECONDS" -lt "$until" ] || return 1
    if [ -n "$what" ] && [ "$SECONDS" -ge "$tell" ]; then
      printf '   %s not yet: %s. Last seen: %s\n' "$(date -u +%FT%TZ)" "$what" "$(last_look)"
      tell=$((SECONDS + 120))
    fi
    sleep 10
  done
  [ -z "$what" ] || printf '   %s %s\n' "$(date -u +%FT%TZ)" "$what"
}

restart_old() {
  local agent generation code
  due "$dir/during-$move.json" "$dir/after-$move.json" >"$dir/restart-now.tsv" || return 1
  while IFS=$'\t' read -r agent generation; do
    code=0
    site restart "$agent" "$generation" </dev/null || code=$?
    [ "$code" != 3 ] || continue
    { [ "$code" = 0 ] && look "$dir/restarted.json" </dev/null; } || cp "$dir/after-$move.json" "$dir/restarted.json"
    jq --arg agent "$agent" --argjson generation "$generation" --argjson move "$move" --slurpfile look "$dir/restarted.json" "$defs"'
      . + [{$move, $agent, $generation, attempts: [$look[0] | unreported($agent)]}]' "$dir/restarts.json" >"$dir/restarts.new" &&
      mv "$dir/restarts.new" "$dir/restarts.json" && [ "$code" = 0 ] || return 1
  done <"$dir/restart-now.tsv"
}

stands_now() { look "$dir/before-$move.json" && stands "$dir/before-$move.json"; }
moved_now() { look "$dir/after-$move.json" && restart_old && moved "$dir/before-$move.json" "$dir/after-$move.json"; }
at_work_now() { look "$dir/end.json" && each_at_work "$dir/before-$move.json" "$dir/end.json"; }
finished_now() { look "$dir/end.json" && finished "$roles" "$dir/end.json"; }

compare_records() {
  local agent agents ids
  agents=$(jq -rn '[inputs | .agents[]] | group_by(.agent)[] | select(map(.way) | unique | length > 1) | .[0].agent' "$@") || return 1
  echo '[]' >"$dir/shown.json"
  for agent in $agents; do
    mkdir -p "$dir/records/$agent"
    within "$retry_limit" '' site records "$agent" "$dir/records/$agent" || rm -f "$dir/records/$agent/older"
    ids=$(shown_twice "$dir/records/$agent") || ids=null
    jq --arg agent "$agent" --argjson ids "${ids:-null}" '. + [{$agent, $ids}]' "$dir/shown.json" >"$dir/shown.new" && mv "$dir/shown.new" "$dir/shown.json" || return 1
  done
  jq -r '"   messages that both programs showed to one agent: " +
    (if . == [] or any(.[]; .ids == null) then "UNKNOWN" else (map(.ids | length) | add | tostring) end)' "$dir/shown.json"
}

between_now() { look "$dir/before.json" && jq -e "$defs$one_move between" "$dir/before.json" >/dev/null; }
told_now() { look "$dir/end.json" && jq -e "$defs$one_move told" "$dir/end.json" >/dev/null; }
talks_now() {
  local who
  for who in first second; do site conversation "$busy_issue" "$who" >"$dir/$1-$who.json" || return 1; done
}

move_old_pod() {
  local said who
  runner create busy --case "agent-rollout-old-pod" --spec-file "$old_pod" && busy_issue=$(issue_of busy) && runner start busy || unknown "the issue was not made"
  within "$scene_limit" "first is done with two tasks, and second waits in its task" between_now || unknown "the run never stood ready for the move"
  paused=yes
  site pause on "$busy_issue" || unknown "the project was not paused"
  within "$retry_limit" "the project is paused, and no agent is in a turn" between_now && within "$retry_limit" '' talks_now before ||
    unknown "the agents did not stand between two turns in the pause"
  cp "$dir/look-answer.json" "$dir/answer.json"
  site roles "${forward[@]}" || unknown "the daemon did not start again"
  within "$retry_limit" "the daemon runs with acp_roles $roles" look "$dir/during.json" || unknown "nobody can read what the daemon says"
  site end-pod "$busy_issue" || unknown "the pod did not end"
  printf '   %s the old pod and its disk are gone\n' "$(date -u +%FT%TZ)"
  [ -z "$control" ] || site forget "$busy_issue" || unknown "the control did not delete the stored conversations"
  site pause off "$busy_issue" || unknown "the project did not go on"
  paused=''
  within "$settle_limit" "the agents reported the two tasks" told_now || [ -e "$dir/end.json" ] || unknown "nobody can read what came after the move"
  within "$retry_limit" '' talks_now end || {
    ! jq -e "$defs$one_move told" "$dir/end.json" >/dev/null || unknown "the conversations after the move cannot be read"
    for who in first second; do [ -s "$dir/end-$who.json" ] || echo '[]' >"$dir/end-$who.json"; done
  }
  said=$(jq -n '[inputs | {key: (input_filename | split("/") | last | rtrimstr(".json")), value: .}] | from_entries
    | {before, during, end, answer, talks: {first: {before: ."before-first", end: ."end-first"}, second: {before: ."before-second", end: ."end-second"}}}' \
    "$dir"/{before,during,end,answer,before-first,end-first,before-second,end-second}.json | judge_old_pod "$roles") || unknown "the observations cannot be read"
  ends_with "old-pod $roles" "$said"
}

good=''
conclude() {
  local said looks=()
  for ((move = 1; move <= $1; move++)); do looks+=("$dir/before-$move.json" "$dir/during-$move.json" "$dir/after-$move.json"); done
  compare_records "${looks[@]}" "$dir/end.json" || unknown "the observations cannot be read"
  said=$(jq -n '[inputs | {key: (input_filename | split("/") | last | rtrimstr(".json")), value: .}] | from_entries' \
    "$dir/restarts.json" "$dir/shown.json" "$dir/end.json" "${looks[@]}" | judge "$roles") || unknown "the observations cannot be read"
  said+=${2:+${said:+$'\n'}UNKNOWN $2}
  ends_with "$roles" "$said"
}
ends_with() {
  [ -n "$2" ] || {
    good="ok $1"
    exit 0
  }
  printf '%s\n' "$2" >&2
  [ -z "$(sed '/^UNKNOWN/d' <<<"$2")" ] || {
    printf 'FAIL %s\n' "$1" >&2
    exit 1
  }
  exit 2
}

put_back() {
  local roles_before until=$((SECONDS + back_limit))
  mapfile -t roles_before < <(jq -r '.[]' "$dir/setting.json")
  until call_limit=$((until - SECONDS)) site roles "${roles_before[@]}"; do
    [ $((until - SECONDS)) -gt 10 ] || return 1
    sleep 5
  done
  call_limit=15 site setting | jq -e --slurpfile before "$dir/setting.json" 'sort == ($before[0] | sort)' >/dev/null
}

busy_issue='' report_issue='' held='' changed='' paused=''
finish() {
  local status=$? left='' name
  trap '' INT TERM HUP
  remains() {
    left=yes
    printf '%s\n' "$1" >&2
  }
  if [ -n "$held" ] && call_limit=20 site hold off "$report_issue"; then held=''; fi
  [ -z "$paused" ] || call_limit=60 site pause off "$busy_issue" || remains "the project is still paused"
  if [ -n "$changed" ] && ! put_back; then
    remains "acp_roles must be $(jq -c . "$dir/setting.json") again, as before the run: it was not written, or no daemon served with it within $back_limit seconds"
  fi
  if [ -n "$held" ] && ! call_limit=20 site hold off "$report_issue"; then remains "the reports of $report_issue still get no answer"; fi
  for name in busy report; do
    [ -e "$dir/$name/manifest.json" ] || continue
    runner capture "$name" --label end >/dev/null || true
    runner cleanup "$name" --abort || remains "the issue in $dir/$name/manifest.json was not cleaned up"
  done
  if [ -n "$left" ]; then
    [ "$status" != 0 ] || status=2
    [ "$status" != 2 ] || echo "UNKNOWN the run was not cleaned up" >&2
  elif [ "$status" = 0 ]; then
    printf '%s\n' "$good"
  fi
  exit "$status"
}

self_test() {
  local faults=0 work
  work=$(mktemp -d)
  good_run() {
    jq -n --arg roles "$1" "$defs"'
      def talk($id; $n): {id: $id, first: "entry-\($id)", entries: $n};
      def start($agent; $issue; $role; $generation; $way; $living; $turn; $n):
        {agent: $agent, issue: $issue, role: $role, generation: $generation, way: $way, living: $living, turn: $turn, conversation: talk($agent; $n)};
      def starts($to; $turn):
        [range(1; $to + 1) as $g | ("i", "t") as $who |
          if $who == "i" then start("legion-x-1-implementer"; "X-1"; "implementer"; $g; want($roles; $g - 1; "implementer"); $g == $to; $turn and $g == $to; 10 * $to)
          else start("legion-x-2-tester"; "X-2"; "tester"; $g; want($roles; $g - 1; "tester"); $g == $to; false; 5 * $to) end];
      def attempt($issue; $task; $agent; $launches; $done):
        {issue: $issue, id: "a-\($task)", task: $task, agent: $agent, launches: $launches, open: (if $done then 0 else $launches end),
         report: (if $done then "r-\($task)" else null end), from: (if $done then 1 else null end), counts: $done, inputs: [], decision: null};
      def look($n; $gen; $turn; $boot; $answered):
        {daemon: {start: "boot-\($boot)", roles: (if forward($boot) | not then [] elif $roles == "all" then every_role else $roles | split(",") end)},
         agents: starts($gen; $turn), merged: [],
         reports: [{attempt: "a-x2t\($n)", launch: 1, answer: (if $answered then "{}" else null end)}],
         tasks: [range(1; 5) as $t | ({issue: "X-1", role: "implementer", id: "x1t\($t)"}, {issue: "X-2", role: "tester", id: "x2t\($t)"})
           | . + {key: .id, ready: ($t == $n + 1), cancelled: false}],
         attempts: [range(1; $n + 1) as $t | attempt("X-1"; "x1t\($t)"; "legion-x-1-implementer"; 1; $t < $n),
           attempt("X-2"; "x2t\($t)"; "legion-x-2-tester"; 1; $t < $n or $answered)]};
      {restarts: [range(1; 4) as $n | ("legion-x-1-implementer", "legion-x-2-tester") | {move: $n, agent: ., generation: $n, attempts: []}],
       shown: [{agent: "legion-x-1-implementer", ids: []}],
       "before-1": look(1; 1; true; 0; false), "during-1": look(1; 1; true; 1; false), "after-1": look(2; 2; true; 1; true),
       "before-2": look(2; 2; true; 1; false), "during-2": look(2; 2; true; 2; false), "after-2": look(3; 3; true; 2; true),
       "before-3": look(3; 3; true; 2; false), "during-3": look(3; 3; true; 3; false), "after-3": look(4; 4; true; 3; true),
       end: (look(5; 4; false; 3; true) | .attempts |= map(select(.task | test("t5$") | not)) | .merged = ["X-1"]
         | .agents |= [if $roles == "all" then every_role[] | select(IN("implementer", "tester") | not) | start("legion-x-0-\(.)"; "X-0"; .; 1; "v2"; false; false; 1) else empty end] + .)}'
  }
  wrong() {
    printf 'FAIL self-test, %s\n' "$*" >&2
    faults=1
  }
  expect() {
    local said
    said=$(jq "${3:-.}" "$work/$2.json" | case $2 in old-pod) judge_old_pod implementer ;; *) judge "$2" ;; esac)
    case $1 in
      '') [ -z "$said" ] ;;
      UNKNOWN*) [[ $'\n'$said == *$'\n'"$1"* ]] && ! grep -qv '^UNKNOWN' <<<"$said" ;;
      *) [[ $'\n'$said == *$'\n'"$1"* ]] ;;
    esac || wrong "${3:-a good run}, want '$1', got '$said'"
  }
  good_run all >"$work/all.json"
  good_run implementer >"$work/implementer.json"
  expect "" all
  expect "" implementer
  expect "" all '.end.merged = []'
  expect "" implementer '.end.attempts[0].launches = 2 | .restarts[0].attempts = ["a-x1t1"]'
  expect "" implementer '."after-1".tasks[1].cancelled = true | .end.tasks[1].cancelled = true'
  expect "" all '."after-1".agents[].conversation = null'
  expect "" all '.end.attempts += [.end.attempts[0] | .id = "a-again" | .report = "r-again" | .inputs = ["other"]]'
  expect "" all '.end.attempts[0].decision = "fail" | .end.attempts += [.end.attempts[0] | .id = "a-again" | .report = "r-again" | .decision = "pass"]'

  expect "UNKNOWN move 2: no agent was in a turn" all '."before-2".agents[].turn = false'
  expect "UNKNOWN move 1: no task was ready and not started" all '."before-1".tasks[].ready = false'
  expect "UNKNOWN move 3: no report waited" all '."before-3".reports = []'
  expect "UNKNOWN move 2: the daemon did not start again" all '."during-2".daemon.start = "boot-1"'
  expect "UNKNOWN move 2: the report got its answer too early" all '."during-2".reports[].answer = "{}"'
  expect "UNKNOWN move 3: it was not made" all 'del(."before-3", ."during-3", ."after-3") | .end = ."after-2" | .end.agents[].turn = true'
  expect "UNKNOWN move 3: it was not made" all 'del(."during-3")'
  expect "UNKNOWN move 1: acp_roles was [], then [], then" all '."during-1".daemon.roles = []'
  expect "UNKNOWN move 3: acp_roles was []" all '."after-3".daemon.roles = ["implementer"]'
  expect "UNKNOWN move 1: acp_roles was [\"implementer\"]" implementer '."before-1".daemon.roles = ["implementer"]'
  expect "UNKNOWN move 1: acp_roles was [], then [\"implementer\",\"merger\"], then" implementer '."during-1".daemon.roles += ["merger"]'
  expect "UNKNOWN no agent of these roles started as v2: reviewer, merger" all '.end.agents |= map(select(.role | IN("merger", "reviewer") | not))'
  expect "UNKNOWN move 1: acp_roles was []" all '."during-1".daemon.roles -= ["controller"]'
  expect "UNKNOWN move 3: legion-x-1-implementer-2 still runs its program from before the move" all \
    '."before-1".agents[0] as $one | (.[] | objects | select(has("agents")) | .agents) += [$one | .agent = "legion-x-1-implementer-2" | .turn = false]'

  expect "move 1: legion-x-1-implementer was stopped in its turn" all '."during-1".agents[0].living = false'
  expect "move 2: legion-x-1-implementer was stopped in its turn" all '."during-2".agents |= map(.generation += 1)'
  expect "move 1: legion-x-1-implementer was stopped in its turn" all '.restarts |= map(select(.move != 1 or .agent != "legion-x-1-implementer"))'
  expect "move 1: legion-x-1-implementer was stopped in its turn" all '."during-1".agents[0].living = false | ."before-3".tasks[].ready = false'
  expect "two programs of legion-x-1-implementer lived at once" all '(."after-2".agents[] | select(.role == "implementer")).living = true'
  expect "two programs of legion-x-1-implementer lived at once" all '."after-2".agents |= . + [.[] | select(.role == "implementer" and .living)]'
  expect "move 1: legion-x-2-tester started as v1, want v2" all '(.[] | objects | .agents[]? | select(.role == "tester" and .generation == 2)).way = "v1"'
  expect "move 1: legion-x-2-tester started as v2, want v1" implementer '(.[] | objects | .agents[]?).way = "v2"'
  expect "move 2: legion-x-1-implementer started as v2, want v1" all '(.[] | objects | .agents[]? | select(.role == "implementer" and .generation == 3)).way = "v2"'
  expect "UNKNOWN move 1: legion-x-2-merger started as v1, want v2" all '."during-1".agents += [."during-1".agents[1] | .agent = "legion-x-2-merger" | .way = "v1"]'
  expect "move 1: legion-x-2-merger started as v2, want v1" implementer '."during-1".agents += [."during-1".agents[1] | .agent = "legion-x-2-merger" | .role = "merger" | .way = "v2"]'
  expect "move 2: legion-x-1-implementer does not go on in its conversation" all '(."after-2".agents[] | select(.role == "implementer" and .generation == 3)).conversation.id = "new"'
  expect "move 1: legion-x-2-tester does not go on in its conversation" all '(."after-1".agents[] | select(.role == "tester" and .generation == 2)).conversation.first = "other"'
  expect "move 1: legion-x-2-tester does not go on in its conversation" all '."after-1".agents |= map(select(.role != "tester" or .generation == 1))
    | (."before-2".agents[] | select(.role == "tester" and .generation == 2)).conversation.id = "new"'
  expect "move 3: legion-x-1-implementer does not go on in its conversation" all '(."after-3".agents[] | select(.role == "implementer" and .generation == 4)).conversation.entries = 2'
  expect "move 1: legion-x-2-tester does not go on in its conversation" all '."during-1".agents[1].conversation.entries = 9
    | (."after-1".agents[] | select(.role == "tester" and .generation == 2)).conversation.entries = 7'
  expect "move 1: legion-x-2-reviewer does not go on in its conversation" all \
    '."during-1".agents[1] as $one | def start($n; $id): $one | .agent = "legion-x-2-reviewer" | .role = "reviewer" | .way = "v2" | .generation = $n | .conversation.id = $id;
     ."during-1".agents += [start(1; "old")] | ."after-1".agents += [(start(1; "old") | .living = false), start(2; "new")]'
  expect "legion-x-2-tester does not go on in the conversation of one start" all '(.[] | objects | select(has("agents")) | .agents[] | select(.role == "tester")).conversation.id = "new"
    | (."before-1".agents[] | select(.role == "tester")).conversation.id = "old"'
  expect "legion-x-2-tester does not go on in the conversation of one start" all '(."before-1".agents[] | select(.role == "tester")).conversation.entries = 99'
  expect "legion-x-1-implementer does not go on in the conversation of one start" all '(."during-3".agents[] | select(.role == "implementer" and .generation == 3)).conversation.first = "other"'
  expect "the task x1t3 of X-1 is lost: nobody works on it" all '.end.attempts |= map(select(.task != "x1t3"))'
  expect "the task x1t3 of X-1 is lost: nobody works on it" all '(.end.attempts[] | select(.task == "x1t3")) |= (.counts = false | .report = null)'
  expect "the task x1t3 of X-1 is lost: nobody works on it" all '.end.attempts |= map(select(.task != "x1t3")) | ."before-2".reports = []'
  expect "the task x1t4 of X-1 is lost: Dispatch no longer has it" all '.end.attempts |= map(select(.task != "x1t4")) | .end.tasks |= map(select(.id != "x1t4"))'
  expect "the task x1t3 of X-1 is lost: nobody works on it" all \
    'del(."before-3", ."during-3", ."after-3") | .end = ."after-2" | .end.agents[].turn = false'
  expect "the attempt a-x1t2 of X-1 was started 2 times, want 1" all '(.end.attempts[] | select(.id == "a-x1t2")).launches = 2'
  expect "the attempt a-x1t1 of X-1 was started 3 times, want 2" all '.end.attempts[0].launches = 3 | .restarts[0].attempts = ["a-x1t1"]'
  expect "two agents worked on the task x1t2 at once" all '(."after-2".attempts[] | select(.id == "a-x1t2")).open = 2'
  expect "two agents worked on the task x1t3 at once" all '."after-2".attempts += [."after-2".attempts[] | select(.id == "a-x1t3") | .id = "a-again"]'
  expect "the task x1t1 was done 2 times: a-x1t1 and a-again" all '.end.attempts += [.end.attempts[0] | .id = "a-again" | .report = "r-again"]'
  expect "the report of launch 1 of the attempt a-x2t2 is lost" all '(.end.attempts[] | select(.id == "a-x2t2")).report = null'
  expect "the report of launch 1 of the attempt a-x2t2 does not count" all '(.end.attempts[] | select(.id == "a-x2t2")).counts = false
    | .end.attempts += [.end.attempts[] | select(.id == "a-x2t2") | .id = "a-again" | .counts = true]'
  expect "the attempt a-x2t2 counts the report of launch 2, want 1" all '(.end.attempts[] | select(.id == "a-x2t2")).from = 2'
  expect "the attempt a-x2t1 has 2 reports" all '(.end.attempts[] | select(.id == "a-x2t1")).report = "again"'
  expect "X-2 merged without work by agents of both ways" implementer '.end.merged = ["X-2"]'
  expect "X-1 merged without work by agents of both ways" implementer '(.[] | objects | .agents[]? | select(.way == "v2")) |= (.turn = false | .conversation.entries = 20)'
  expect "legion-x-1-implementer got 2 messages from both programs: m-1 m-2" all '.shown[0].ids = ["m-1", "m-2"]'

  expect "UNKNOWN move 3: legion-x-1-implementer was in a turn and did not start again" all '."after-3".agents |= map(select(.generation < 4))'
  expect "UNKNOWN move 2: legion-x-controller was in a turn and did not start again" all \
    '(."before-2", ."during-2", ."after-2").agents += [."before-2".agents[2] | .agent = "legion-x-controller" | .generation = 1 | .living = true | .turn = true]'
  expect "UNKNOWN move 1: the conversation of legion-x-1-implementer cannot be compared" all '(.[] | objects | .agents[]? | select(.role == "implementer" and .generation == 2)).conversation = null'
  expect "UNKNOWN move 1: the conversation of legion-x-2-tester cannot be compared" all '(.[] | objects | .agents[]? | select(.role == "tester" and .generation == 1)).conversation = null'
  expect "UNKNOWN an agent still works on the task x1t4 of X-1" all '(.end.attempts[] | select(.task == "x1t4")) |= (.counts = false | .report = null) | (.end.agents[] | select(.living)).turn = true'
  expect "UNKNOWN no issue merged" implementer '.end.merged = []'
  expect "UNKNOWN the records of the messages of legion-x-1-implementer cannot be read" all '.shown[0].ids = null'
  expect "UNKNOWN no agent changed its way" all '.shown = []'

  jq -n '
    def start($who; $slot; $generation; $way; $entries): {agent: "legion-x-1-\($slot)", issue: "X-1", role: "implementer", $generation, $way, living: true, turn: false,
      conversation: {id: $who, first: "e", $entries}};
    def attempt($key; $slot; $launches; $done): {issue: "X-1", id: "a-\($key)", task: "X-1/plan#\($key)@1", agent: "legion-x-1-\($slot)", $launches, report: (if $done then "r-\($key)" else null end), counts: $done};
    def line($kind; $text): {$kind, $text};
    {daemon: {start: "s1", roles: []}, agents: [start("first"; "place-2"; 1; "v1"; 9), start("second"; "place-3"; 1; "v1"; 5)],
      tasks: [("code", "length", "wait", "tell") | {issue: "X-1", id: "X-1/plan#\(.)@1", key: "X-1/plan#\(.)@1"}],
      attempts: [attempt("code"; "place-2"; 1; true), attempt("length"; "place-2"; 1; true), attempt("wait"; "place-3"; 1; false)],
      waits: [{attempt: "a-wait", wake: "2027-01-01T00:20:00Z", ended: null}]} as $before
    | [line("call"; "echo code-$(head)"), line("result"; "code-0a1b2c3d\n")] as $first | [line("call"; "date -u")] as $second
    | {$before, during: ($before | .daemon = {start: "s2", roles: ["implementer"]}), answer: {tasks: []},
      end: ($before | .daemon = {start: "s2", roles: ["implementer"]} | .agents += [start("first"; "place-2"; 2; "v2"; 15), start("second"; "second"; 1; "v2"; 12)]
        | .attempts = (.attempts[:2] + [attempt("wait"; "second"; 2; true), attempt("tell"; "place-2"; 1; true)])
        | .waits[0].ended = "2027-01-01T00:20:00.25Z"),
      talks: {first: {before: $first, end: ($first + [line("call"; "dispatch task start"), line("call"; "dispatch report code-0a1b2c3d")])},
        second: {before: $second, end: ($second + [line("call"; "dispatch task start")])}}}' >"$work/old-pod.json"
  expect "" old-pod
  expect "UNKNOWN the daemon did not start again" old-pod '.during.daemon.start = "s1"'
  expect "UNKNOWN acp_roles was [], then []" old-pod '.during.daemon.roles = []'
  expect "UNKNOWN when the pod ended" old-pod '.before.agents[1].turn = true'
  expect "UNKNOWN when the pod ended" old-pod '(.before, .end).agents[0].way = "v2"'
  expect "UNKNOWN when the pod ended" old-pod '.before.attempts[1].counts = false'
  expect "UNKNOWN when the pod ended" old-pod '.before.attempts[2].report = "r-wait"'
  expect "UNKNOWN when the pod ended" old-pod '.before.attempts += [.end.attempts[3]]'
  expect "UNKNOWN the conversation of second before the move was not read" old-pod '.before.agents[1].conversation = null'
  expect "UNKNOWN the conversation of first after the move was not read" old-pod '.end.agents[2].conversation = null'
  expect "UNKNOWN the conversation of first before the move has 0 words, want 1" old-pod '.talks.first.before[1].text = ""'
  expect "UNKNOWN the word stands in Dispatch" old-pod '.answer.tasks = ["code-0a1b2c3d"]'
  expect "first did not start again" old-pod '.end.agents |= map(select(.way == "v1"))'
  expect "first did not start again" old-pod 'del(.end.agents[2])'
  expect "UNKNOWN when the pod ended" old-pod '.before.attempts[].agent |= sub("place-.*"; "first")'
  expect "second started as v1, want v2" old-pod '.end.agents[3].way = "v1"'
  expect "first does not go on in its conversation" old-pod '.end.agents[2].conversation.id = "new"'
  expect "second does not go on in its conversation" old-pod '.end.agents[3].conversation.entries = 5'
  expect "second did not get its task with dispatch task start" old-pod '.talks.second.end |= .[:1]'
  expect "first does not name the word from before the move" old-pod '.talks.first.end[3].text = "dispatch report: I do not know the code."'
  expect "the task tell has no report that counts" old-pod '.end.attempts |= .[:3]'
  expect "the task tell has no report that counts" old-pod '.end.attempts |= .[:3] | .end.agents |= .[:2] | .talks[].end = []'
  expect "the task wait has no report that counts" old-pod '.end.attempts[2].counts = false'
  expect "the task wait was tried 2 times, want 1" old-pod '.end.attempts += [.end.attempts[2] | .id = "a-again"]'
  expect "the task wait was started 3 times, want 2 at most" old-pod '.end.attempts[2].launches = 3'
  expect "the task wait came again 1020 seconds before its wait ended" old-pod '.end.waits[0].ended = "2027-01-01T00:03:00.9Z"'
  expect "UNKNOWN when the pod ended" old-pod '.before.waits = []'

  for look in before-1 during-1 after-1 before-2 after-3 end; do jq --arg look "$look" '.[$look]' "$work/all.json" >"$work/$look.json"; done
  says() {
    local want=$1 name=$2 said
    shift 2
    said=$(
      case $name in
        moved) moved "$@" ;;
        due_now) due_now "$@" ;;
        finished) finished "$@" ;;
        each_at_work) each_at_work "$@" ;;
        shown_twice) shown_twice "$@" ;;
        recorded) recorded ;;
        *) echo "says runs no $name" ;;
      esac
    ) || said="exit $?"
    [ "$said" = "$want" ] || wrong "$name $*, want '$want', got '$said'"
  }
  change() { jq "$2" "$work/$1.json" >"$work/changed.json"; }
  due_now() { due "$work/$1.json" "$work/changed.json" | tr '\t\n' ' ;'; }
  recorded() { work_of X-1 <"$work/answer.json" | jq -c '[.merged, .attempts]'; }
  roles=all move=1
  says "" moved "$work/before-1.json" "$work/after-1.json"
  says "exit 1" moved "$work/before-1.json" "$work/during-1.json"
  change after-1 '(.agents[] | select(.role == "tester" and .generation == 1)).living = true'
  says "exit 1" moved "$work/before-1.json" "$work/changed.json"
  move=2
  says "exit 1" moved "$work/before-1.json" "$work/during-1.json"
  change during-1 .
  says "legion-x-1-implementer 1;" due_now changed
  change during-1 '.reports[].answer = "{}" | .agents += [.agents[0] | .agent = "legion-x-controller"]'
  says "legion-x-1-implementer 1;legion-x-2-tester 1;legion-x-controller 1;" due_now changed
  change after-3 .
  says "" due_now during-1
  says "exit 1" finished all "$work/changed.json"
  change after-3 '.tasks[].ready = false'
  says "exit 1" finished all "$work/changed.json"
  change end .
  says "" finished implementer "$work/changed.json"
  change end '.merged = []'
  says "exit 1" finished implementer "$work/changed.json"
  change end '.attempts |= map(select(.task != "x1t3"))'
  says "exit 1" each_at_work "$work/before-2.json" "$work/changed.json"
  change end '.attempts |= map(select(.task != "x1t3")) | .agents[-2].turn = true'
  says "" each_at_work "$work/before-2.json" "$work/changed.json"

  mkdir "$work/records"
  records() {
    printf '%s\n' "$2" >"$work/records/older"
    printf '%s' "$3" >"$work/records/launcher"
    says "$1" shown_twice "$work/records"
  }
  local journal='{"v": 1, "messages": {"m-1": {"proof": "typed"}, "m-2": {}, "p-1@2030-01-01T00:00:00.12Z": {"proof": "typed"}}}'
  local completion='"kind": "completion", "payload": {"outcome": {"shown": true}, "identity"'
  records '["m-1"]' "{\"kind\": \"x\"}"$'\n'"{$completion: {\"eventId\": \"m-1\"}}}" "$journal"
  records '["m-1"]' "{\"type\": \"custom\", \"data\": {\"records\": [{$completion: {\"eventId\": \"m-0\", \"moreEventIds\": [\"m-1\"]}}}]}}" "$journal"
  records '["p-1@2030-01-01T00:00:00.12Z"]' "{$completion: {\"eventId\": \"m-3\", \"person\": {\"id\": \"p-1\", \"edited_at\": \"2030-01-01T00:00:00.120+00:00\"}}}}" "$journal"
  records '["m-1"]' '{"customType": "envoy-message", "details": {"envoyIdentity": {"eventId": "m-1"}}}' "$journal"
  records '["m-1"]' '{"content": "The one plugin sent a message:\nenvoy:\n  from: x\n  id: m-1\nText"}' "$journal"
  records '[]' "{$completion: {\"eventId\": \"m-2\"}}}"$'\n''{"content": "It says envoy:\n  id: m-1"}' "$journal"
  records '[]' "{${completion/true/false}: {\"eventId\": \"m-1\"}}}" "$journal"
  records '[]' "{$completion: {\"eventId\": \"m-1\"}}}" '{"v": 1}'
  records 'exit 1' "{$completion: {\"eventId\": \"m-1\"}}}" '{"v": 2, "messages": {}}'
  records 'exit 1' "{$completion: {\"eventId\": \"m-1\"}}}" ''
  records 'exit 1' '{"kind": "compl' "$journal"
  : >"$work/records/older"
  says "exit 1" shown_twice "$work/records"

  ends() {
    local want=$1 fault=$2 said
    said=$(
      back_limit=0 dir=$work/end-run good='ok all' changed=yes held=yes busy_issue=X-1 report_issue=X-2
      rm -rf "$dir"
      mkdir -p "$dir/busy"
      echo '["reviewer"]' >"$dir/setting.json"
      echo '["implementer"]' >"$dir/now.json"
      echo '{"issue": "X-1"}' >"$dir/busy/manifest.json"
      site() {
        echo "$*" >>"$dir/calls"
        [ "$fault" != "$1" ] || return 1
        case $1 in
          roles)
            if [ "$fault" = other ]; then
              echo '["implementer"]'
            else
              printf '%s\n' "${@:2}" | jq -Rnc '[inputs | select(. != "")]'
            fi >"$dir/now.json"
            ;;
          setting) cat "$dir/now.json" ;;
        esac
      }
      runner() {
        echo "$1 $2" >>"$dir/calls"
        [ "$fault" != cleanup ] || [ "$1" != cleanup ]
      }
      (trap finish EXIT && exit "$3") 2>"$dir/said" || code=$?
      printf 'exit %s, acp_roles %s' "${code:-0}" "$(<"$dir/now.json")"
      grep -o '^acp_roles must be [^ ]* again' "$dir/said" | sed 's/^/, /' || true
      paste -sd, "$dir/calls" | sed 's/^/, /'
    )
    [ "$said" = "$want" ] || wrong "the end of a run with the fault '$fault' and exit $3, want '$want', got '$said'"
  }
  local calls=$', hold off X-2,roles reviewer,setting,capture busy,cleanup busy'
  local lost=$', acp_roles must be ["reviewer"] again\n'
  ends "ok all"$'\n'"exit 0, acp_roles [\"reviewer\"]$calls" none 0
  ends "exit 2, acp_roles [\"reviewer\"]$calls" cleanup 0
  ends "exit 1, acp_roles [\"reviewer\"]$calls" cleanup 1
  ends "exit 130, acp_roles [\"reviewer\"]$calls" none 130
  ends "exit 2, acp_roles [\"implementer\"]$lost$calls" other 0
  ends "exit 2, acp_roles [\"implementer\"]$lost${calls/,setting/}" roles 0
  ends "exit 2, acp_roles [\"reviewer\"]${calls/,capture/,hold off X-2,capture}" hold 0

  printf '%s' '{"status": "done", "pull_requests": [{"state": "merged"}],
    "tasks": [{"id": "t", "key": "k", "role": "tester", "ready": true, "cancelled": false}],
    "attempts": [{"id": "a", "task": "t", "decision": "pass", "inputs": [{"attempt": "z"}, {"attempt": "y"}],
      "launches": [{"number": 1, "agent_key": "one", "ended_at": "2030-01-01T00:00:00Z", "retired": false},
      {"number": 2, "agent_key": "two", "retired": false}, {"number": 3, "retired": true}], "report": {"id": "r", "launch": 2, "status": "accepted"}}]}' >"$work/answer.json"
  says '[["X-1"],[{"issue":"X-1","id":"a","task":"t","agent":"two","launches":3,"open":1,"report":"r","from":2,"counts":true,"inputs":["y","z"],"decision":"pass"}]]' \
    recorded
  rm -rf "$work"
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

roles='' busy='' reporting='' old_pod='' dir='' control=''
while [ $# -gt 0 ]; do
  case $1 in
    --self-test)
      self_test
      exit
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    --roles | --busy-spec | --report-spec | --old-pod | --run-dir | --control) [ $# -ge 2 ] || unknown "$1 has no value" ;;&
    --roles) roles=$2 ;;
    --busy-spec) busy=$2 ;;
    --report-spec) reporting=$2 ;;
    --old-pod) old_pod=$2 ;;
    --run-dir) dir=$2 ;;
    --control) control=$2 ;;
    *) unknown "argument $1" ;;
  esac
  shift 2
done
case $control in '' | open-task | every-role | conversation) ;; *) unknown "control '$control'" ;; esac
[ -n "$roles" ] && [ -n "$dir" ] && { [ -r "$old_pod" ] || { [ -r "$busy" ] && [ -r "$reporting" ]; }; } ||
  unknown "--roles and --run-dir are needed, with --old-pod or with --busy-spec and --report-spec"
[ -z "$old_pod" ] || { [ "$roles" != all ] && [[ "$control" =~ ^(conversation)?$ ]]; } || unknown "--old-pod takes the roles by name, and the control conversation alone"
[ -n "$old_pod" ] || [ "$control" != conversation ] || unknown "the control conversation needs --old-pod"
AGENT_ROLLOUT_SITE=${AGENT_ROLLOUT_SITE:-$root/scripts/e2e/agent-rollout-staging.ts}
[ -x "$AGENT_ROLLOUT_SITE" ] || unknown "AGENT_ROLLOUT_SITE names no executable"
scene_limit=${AGENT_ROLLOUT_SCENE:-7200} settle_limit=${AGENT_ROLLOUT_SETTLE:-7200}
end_limit=${AGENT_ROLLOUT_END:-28800} quiet_limit=${AGENT_ROLLOUT_QUIET:-900} retry_limit=120 back_limit=120

(self_test) >/dev/null || unknown "the judge does not see its own faults"
[ ! -e "$dir" ] || unknown "$dir is there already"
mkdir -p "$dir"
echo '[]' >"$dir/restarts.json"
site setting >"$dir/setting.json" && jq -e 'type == "array"' "$dir/setting.json" >/dev/null || unknown "nobody can read acp_roles"
IFS=, read -ra forward <<<"$roles"
[ "$control" != every-role ] || forward=(all)
immovable=$(site immovable "${forward[@]}" | jq -r 'join(", ")') || unknown "nobody can read which program each role of the project runs"
[ -z "$immovable" ] ||
  unknown "${control:+control $control: }the project cannot give these roles to the launcher, because they run neither Oh My Pi nor Claude Code: $immovable"

trap finish EXIT
trap 'trap "" INT TERM HUP; exit 130' INT TERM HUP

changed=yes
site roles || unknown "the daemon does not start without acp_roles"
[ -z "$old_pod" ] || move_old_pod
runner create busy --case "agent-rollout-busy" --spec-file "$busy" || unknown "the busy issue was not made"
runner create report --case "agent-rollout-report" --spec-file "$reporting" || unknown "the issue that reports was not made"
busy_issue=$(issue_of busy) && report_issue=$(issue_of report) || unknown "the issues were not made"
runner start busy && runner start report || unknown "the issues were not started"

let_go() {
  within "$retry_limit" '' site hold off "$report_issue" || unknown "the reports are still held"
  held=''
}
rest() {
  within "$quiet_limit" "each open task has an agent at work" at_work_now || [ -e "$dir/end.json" ] || unknown "nobody can read the end of the run"
}

for move in 1 2 3; do
  held=yes
  within "$retry_limit" '' site hold on "$report_issue" || unknown "the reports cannot be held"
  if ! within "$scene_limit" "move $move: an agent works, a task is ready and a report waits" stands_now; then
    [ -e "$dir/before-$move.json" ] && [ "$move" -gt 1 ] || unknown "move $move: the run never stood ready for it"
    let_go
    rest
    conclude $((move - 1)) "move $move: the run never stood ready for it"
  fi
  if [ "$move" = 2 ] && [ "$control" = open-task ]; then
    site lose "$busy_issue" || unknown "the control did not take the open task, or the daemon did not start again"
  elif [ "$move" = 2 ]; then site roles; else site roles "${forward[@]}"; fi || unknown "move $move: the daemon did not start again"
  within "$retry_limit" '' look "$dir/during-$move.json" || unknown "move $move: nobody can read what the daemon or Dispatch says"
  let_go
  within "$settle_limit" "move $move: the agents that were in a turn started again" moved_now || [ -e "$dir/after-$move.json" ] ||
    unknown "move $move: nobody can read what came after it"
done
within "$end_limit" "the tasks are finished" finished_now || rest
conclude 3 ''
