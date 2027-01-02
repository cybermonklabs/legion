# shellcheck shell=bash
# shellcheck disable=SC2154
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

agents_in() {
  jq -r '[.attempts[] | select(.definition.role == "implementer") | .launches[].agent_key // empty] | unique | join(" ")' "$1"
}

# The default plan can start an implementer before the plan of the architect replaces it. No case is about that one.
of_plan() { jq '.attempts |= map(select(.task_key != "default/implementer"))'; }
works_now() { staging read "$issue" work | of_plan >"$dir/work.json" && agents=$(agents_in "$dir/work.json") && [ -n "$agents" ]; }
program_now() { staging read "$issue" agents | program_in "$agents"; }
# Before the agent program starts, other programs run in its name. The plan of the architect can replace the launch that
# was read first, so the agent is read again each time.
runs() { works_now && read_program=$(program_now) && [ "$read_program" = "$program" ]; }
began() { staging read "$issue" conversation | got_task; }

program_in() {
  jq -r --arg agents "$1" '[.[] | select(.agent | IN($agents / " " | .[])) | .program]
    | if index("claude-code") then "claude-code" else unique | join(", ") end'
}

task_starts() {
  jq -c '[.[] | select(.kind == "call" and (.text | fromjson | .command? // "" | tostring | test("\\bdispatch (task start|start-task)\\b")))] as $calls
    | [.[] | select(.kind == "result")] as $results
    | [$calls[] | .id as $id | first($results[] | select(.id == $id)) as $result
        | {asked: .at, at: $result.at, command: (.text | fromjson | .command), text: $result.text,
           refused: ([$result.text // "" | match("(?:^|\n)dispatch (?:task start|start-task): (?!cannot read earlier notices)([^\n]*)") | .captures[0].string] | first)}]'
}
got_task() { task_starts | jq -e 'any(.[]; .text != null and .refused == null)' >/dev/null; }

begin_run() {
  [ ! -e "$dir" ] || unknown "$dir is there already"
  issue='' faulty='' stopped='' paused=''
  trap end_run EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  runner create --case "$1" --spec-file "$spec" || unknown "the issue was not made"
  issue=$(jq -er .issue "$dir/manifest.json") || unknown "the issue was not made"
  runner start || unknown "the issue was not started"
}
end_run() {
  local status=$?
  trap '' INT TERM HUP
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
