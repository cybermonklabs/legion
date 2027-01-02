# shellcheck shell=bash
# shellcheck disable=SC2154
# shellcheck source=scripts/e2e/lib/agent-target.sh
. "${BASH_SOURCE[0]%/*}/agent-target.sh"
unknown() { printf 'UNKNOWN %s\n' "$*" >&2; exit 2; }
runner() { bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir" "${@:2}"; }
staging() { env STAGING_RUN_MANIFEST="$dir/manifest.json" "$AGENT_STAGING" "$@"; }

within() {
  local until=$((SECONDS + $1)) what=$2
  shift 2
  until "$@"; do
    [ "$SECONDS" -lt "$until" ] || return 1
    sleep 5
  done
  printf '   %s %s\n' "$(date -u +%FT%TZ)" "$what"
}

# rests SECONDS: sleeps in short pieces, because a trap runs only after the command that it interrupts.
rests() {
  local end=$((SECONDS + $1))
  while [ "$SECONDS" -lt "$end" ]; do sleep $((end - SECONDS < 5 ? end - SECONDS : 5)); done
}

# With role_service, the daemon sends its notices over NATS, past the door at which the readings see them.
sees_notices() {
  staging read "$issue" setting >"$dir/setting.json" || unknown "the daemon's setting cannot be read"
  jq -e '.role_service != true' "$dir/setting.json" >/dev/null || unknown "role_service is true, so nobody sees the daemon's notices"
}
self_test_notices() {
  local issue=TEST-1 dir=$1 set want got
  for set in '{"role_service":true}:2' '{"role_service":false}:0' '{}:0' ':2'; do
    want=${set##*:} got=0
    (staging() { printf '%s' "${set%:*}"; }; sees_notices) 2>/dev/null || got=$?
    [ "$got" = "$want" ] || { printf 'with the setting %s the run ends %s, want %s\n' "${set%:*}" "$got" "$want" >&2; return 1; }
  done
}

agents_in() {
  jq -r '[.attempts[] | select(.definition.role == "implementer") | .launches[].agent_key // empty] | unique | join(" ")' "$1"
}

# others_now: sets "others" to the sessions and the attempts of the agents that had a launch before the implementer, such
# as the planner, as a pattern. A fault that is meant for the implementer leaves them out.
others_now() {
  staging read "$issue" work >"$dir/work.json" && others=$(others_in "$dir/work.json") && [ -n "$others" ]
}
others_in() {
  jq -r '[.attempts[] | select(.definition.role != "implementer" or .task_key == "default/implementer") | .id as $id | .launches[].session | values | ., $id] | unique | join("|")' "$1"
}

# of_plan: gives the work of an issue without the implementer of the default plan. That one can start between the report of
# the planner and the plan of the issue's text, and Dispatch then cancels its task.
of_plan() { jq '.attempts |= map(select(.task_key != "default/implementer"))'; }
works_now() { staging read "$issue" work | of_plan >"$dir/work.json" && agents=$(agents_in "$dir/work.json") && [ -n "$agents" ]; }
program_now() { staging read "$issue" agents | program_in "$agents"; }
# Before the agent program starts, other programs run in its name. The plan of the architect can replace the launch that
# was read first, so the agent is read again each time.
runs() { works_now && read_program=$(program_now) && [ "$read_program" = "$program" ]; }
talk() { staging read "$issue" conversation | with_late_results; }
began() { talk | got_task; }

# with_late_results: gives each command that Oh My Pi moved to the background the output that came later, in a message of
# the type async-result or from its tool "wait", and only the part of that command. What never came stays null.
with_late_results() {
  jq -c '
    def notice: "(?:^|\n)\\[?backgrounded as (?:job )?(?<job>[A-Za-z0-9_-]+)[^\n]*";
    def moved: if .kind == "result" then [.text | strings | capture(notice; "i").job] | first else null end;
    def waited: .kind == "result" and (.text // "" | startswith("## ") and test("\n### [A-Za-z0-9_-]+ \\["));
    def outputs:
      if waited then ("\n" + .text) / "\n### " | .[1:][] | {job: split(" ")[0], text: .}
      elif .kind == "message" and .name == "async-result" then
        ("\n" + .text) / "\n── Job " | if length > 1 then .[1:][] | {job: split(" ")[0], text: .}
          else .[0][1:] | {job: capture("Background job (?<job>[A-Za-z0-9_-]+) [(]").job, text: .} end
      else empty end;
    . as $all | [range(length) as $n | $all[$n] | moved as $job |
      if waited then .text = null
      elif $job == null then .
      else
        (first(range($n + 1; $all | length) | select($all[.] | moved == $job)) // ($all | length)) as $again |
        .text = (first($all[$n + 1:$again][] | outputs | select(.job == $job) | .text)
          // (.text | sub(notice; ""; "i") | if . == "" then null else . end))
      end]'
}

# plain_talk: gives a conversation in one form for both programs: with the late results, and without the messages that
# Oh My Pi writes into it by itself. They have a name, and one that came through Envoy has the name envoy-message. With two
# of them Legion's plugin starts a turn for an open task, so the answer before such a message gets "ends", as its turn is over.
plain_talk() {
  with_late_results | jq -c 'reduce .[] as $row ([]; if $row.kind != "message" or ($row.name // "" | IN("", "envoy-message")) then . + [$row]
    elif ($row.name | IN("session-stop-continuation", "legion-phase-reminder")) and last.kind? == "answer" then .[-1].ends = true else . end)'
}

program_in() {
  jq -r --arg agents "$1" '[.[] | select(.agent | IN($agents / " " | .[])) | .program]
    | if index("claude-code") then "claude-code" else unique | join(", ") end'
}

# task_starts: gives each start of a task with what it printed, without the lines that the shell tool of Oh My Pi puts
# before and behind it. "task" is the key of the task that it gave, from the first line of the task's text. "joined" says
# whether other commands stand in the same line, so that the text can hold their output too. It is null when the start is
# not a command of the line by itself. The text is null when nobody saw any.
task_starts() {
  jq -c 'def printed: sub("^(?:<system-notice>\n)?Background job [^\n]*\n+"; "") | sub("^[A-Za-z0-9_-]+ [(][^\n]*[)] ─+\n"; "")
      | sub("^[A-Za-z0-9_-]+ \\[[^\n]*\n(?:(?:Intent|Label|Delivery): [^\n]*\n)*(?:`{3}[^\n]*\n)?"; "") | . / "\n"
      | until(length == 0 or (last | test("^\\s*(?:\\[.*\\]|Wall time: .*|`{3}|</system-notice>|[(]no output[^)]*[)])?\\s*$") | not); .[:-1]) | join("\n");
    def commands: reduce (match("[<>]&|&>|\\\\[\\s\\S]|\"(?:\\\\[\\s\\S]|[^\"\\\\])*\"|\u0027[^\u0027]*\u0027|[|][|]|&&|[;&\n]|[^;&|<>\\\\\"\u0027\n]+|[\\s\\S]"; "g").string) as $part
        ([""]; if $part | IN("||", "&&", ";", "&", "\n") then . + [""] else .[-1] += $part end) | map(select(test("\\S")));
    def joined: commands | if any(.[]; test("^\\s*dispatch (?:task start|start-task)\\s*(?:2>&1\\s*)?$")) then length > 1 else null end;
    [.[] | select(.kind == "call" and (.text | fromjson | .command? // "" | tostring | test("\\bdispatch (task start|start-task)\\b")))] as $calls
    | [.[] | select(.kind == "result")] as $results
    | [$calls[] | .id as $id | first($results[] | select(.id == $id)) as $result
        | {asked: .at, at: $result.at, command: (.text | fromjson | .command), text: (($result.text | values | printed | select(. != "")) // null),
           refused: ([$result.text // "" | match("(?:^|\n)dispatch (?:task start|start-task): (?!cannot read earlier notices)([^\n]*)") | .captures[0].string] | first)}
        | .joined = (.command | joined) | .task = ([.text // "" | match("(?:^|\n)Work on task (\\S+) of \\S+ as ") | .captures[0].string] | first)]'
}
got_task() { task_starts | jq -e 'any(.[]; .task != null)' >/dev/null; }

begin_run() {
  [ ! -e "$dir" ] || unknown "$dir is there already"
  issue='' faulty='' stopped='' paused='' watch=''
  trap 'end_run $?' EXIT
  trap 'end_run 129' HUP
  trap 'end_run 130' INT
  trap 'end_run 143' TERM
  local planned=()
  [ "${STAGING_RUN_TARGET:-}" != scratch ] || planned=(--plan-file "$root/scripts/e2e/agent-restart-texts/plan.md")
  runner create --case "$1" --spec-file "$spec" "${planned[@]}" || unknown "the issue was not made"
  issue=$(jq -er .issue "$dir/manifest.json") || unknown "the issue was not made"
  runner start || unknown "the issue was not started"
}
end_run() {
  trap '' INT TERM HUP
  trap - EXIT
  local status=$1
  [ -z "$watch" ] || kill "$watch" 2>/dev/null || true
  if [ -n "$stopped" ] && ! staging "do" "$issue" daemon start; then printf 'the daemon is still stopped\n' >&2; fi
  if [ -n "$paused" ] && ! staging "do" "$issue" daemon resume; then printf 'the pause of the project did not end\n' >&2; fi
  if [ -n "$faulty" ] && ! staging off "$issue"; then printf 'the fault is still on for %s\n' "$issue" >&2; fi
  if [ -e "$dir/manifest.json" ]; then
    rmdir "$dir/.lock" 2>/dev/null || true
    timeout --signal=KILL 120 bun "$root/scripts/e2e/staging-run.ts" capture --run-dir "$dir" --label end >/dev/null ||
      rmdir "$dir/.lock" 2>/dev/null || true
    runner cleanup --abort || printf 'cleanup of the issue in %s failed\n' "$dir/manifest.json" >&2
  fi
  exit "$status"
}
conclude() {
  case $2 in
    '') printf 'ok %s\n' "$1" ;;
    UNKNOWN*) unknown "$1: ${2#UNKNOWN }" ;;
    *)
      printf 'FAIL %s\n%s\n' "$1" "$2" >&2
      exit 1
      ;;
  esac
}
