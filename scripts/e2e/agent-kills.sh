#!/usr/bin/env bash
# One case of "a process of Legion is killed right after it wrote something", with a real agent.
#
#   agent-kills.sh --program omp|claude-code --case launcher|envoy-agent|agent|daemon --spec-file FILE --run-dir DIR
#   agent-kills.sh --self-test
#
# The case names the process. It is killed six times in one run, after a message in the conversation, a started task, a
# declared wait, the end of a turn, an open turn and a report, in this order.
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-run.sh
. "$root/scripts/e2e/lib/agent-run.sh"

writes='["message","start","wait","end","turn","report"]'

# kills_reading ISSUE DIR: what the readings say, for judge_kills. An agent works again when it calls a tool, or when it
# begins the turn for which it waited. The disk of the pod has the reports of its other agents too.
# shellcheck disable=SC2016
kills_reading() {
  local file files=()
  for file in kills work talk saved turns published; do files+=(--slurpfile "$file" "$2/$file.json"); done
  jq -n --arg issue "$1" "${files[@]}" '
    def slow: .kind == "call" and (.text | contains("agent-kills-call"));
    $kills[0] as $kills | $talk[0] as $talk |
    [$work[0].attempts[] | select(.definition.role == "implementer")] as $attempts |
    [$saved[0].reports[] | select(.attempt | IN($attempts[].id)) | . + {at: (.saved_at | sub("[.][0-9]+"; "") | fromdateiso8601)}] as $reports |
    [$published[0][] | select(.status != null and .status < 300
      and (.to | test("^notifications[.]role[.]legion-[a-z0-9-]+-" + ($issue | ascii_downcase) + "-architect$")))] as $told |
    {kills: [$kills[] | {step, pids: (.pids | length), who, late: (.late // false)}],
      seen: ($published[0] | length),
      idle: [$kills[:-1] | to_entries[] | .key as $n | .value as $kill
        | ([$talk[] | select(.kind == "call" and .at > $kill.at) | .at] | first) as $next
        | select($next == null or ($kill.step != "end" and $next - $kill.at > 900)) | $kill.step],
      tasks: ($attempts | length),
      reported: [$attempts[] | select(.report != null)] | length,
      reports: ([$reports[] | select(.answer != null)] | length),
      unsent: ([$reports[] | select(.answer == null)] | length),
      again: (($reports | map(.at) | min) as $first | [$talk[] | select($first != null and .at > $first + 2 and slow)] | length),
      open: any($turns[0][]; .open != null),
      told: ([$told[] | select((.payload.kind? | IN("worker-died", "worker-stalled", "provider-errors", "worker-restarts-stopped")) or (.payload.reason? // "" | contains("it ended that turn without an answer too"))) | .key] | unique | length)}'
}

judge_kills() {
  jq -r --arg who "$1" --argjson writes "$writes" '
    if (.kills | map(.step)) != $writes then "UNKNOWN the process was killed after \(.kills | map(.step)), want \($writes)"
    elif $who != "daemon" and any(.kills[]; .pids == 0) then "UNKNOWN no process was killed after \([.kills[] | select(.pids == 0) | .step])"
    elif any(.kills[]; .late) then "UNKNOWN no process ran at the write, and one that came later was killed: \([.kills[] | select(.late) | .step])"
    elif .seen == 0 then "UNKNOWN nobody saw a message of the daemon, so nobody can say what its architect was told"
    else
      (if .tasks == 1 then empty else "the work was given \(.tasks) times, want once" end),
      (if .reported == 1 then empty else "Dispatch has \(.reported) reports of the task, want one" end),
      (if .reports <= 1 then empty else "the agent reported the task \(.reports) times" end),
      (if .unsent == 0 then empty else "\(.unsent) reports wait on the disk without an answer" end),
      (if .idle == [] then empty else "the agent did nothing for 15 minutes after the kill at: \(.idle | join(", "))" end),
      (if .again == 0 then empty else "the agent did \(.again) commands of the task again after its report" end),
      (if .open then "a turn of the agent is still open" else empty end),
      (if .told == 0 then empty else "the architect got \(.told) messages that the agent stopped" end)
    end' "$2"
}

# plant FILE: the same run in which the agent did its task again after the report. judges_plant WHO DIR says whether the
# judge names that in the readings of this run.
judges_plant() {
  jq '.again += 1 | .idle += ["wait"]' "$2/run.json" >"$2/planted.json"
  [[ $(judge_kills "$1" "$2/planted.json") == *"did nothing for 15 minutes after the kill at: wait"*"did 1 commands of the task again"* ]]
}

self_test() {
  local faults=0
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  put() { printf '%s' "$2" >"$work/$1.json"; }
  call() { printf '{"at":%s,"id":"c%s","kind":"call","text":"{\\"command\\":\\"%s\\"}"}' "$1" "$1" "$2"; }
  local report='{"attempt":"T","saved_at":"1970-01-01T01:00:00.5Z","answer":"{}"}' attempt='{"id":"T","definition":{"role":"implementer"},"report":{"id":"r"}}'
  local silent='{"to":"notifications.role.legion-smoke-x-1-architect","key":"s","status":200,"payload":{"reason":"it ended that turn without an answer too"}}'
  local finished='{"to":"notifications.role.legion-smoke-x-1-architect","key":"f","status":200,"payload":{"kind":"phase-finished"}}' kind
  good() {
    put kills "$(jq -cn --argjson writes "$writes" '[$writes | to_entries[] | {step: .value, at: (1000 + .key * 500), who: "agent", pids: [7]}]')"
    put work "{\"attempts\":[{\"id\":\"A\",\"definition\":{\"role\":\"architect\"},\"report\":null},$attempt]}"
    put talk "[$(call 1100 agent-kills-call),$(call 1600 'dispatch task start'),$(call 2100 agent-kills-call),$(call 3100 agent-kills-call),$(call 3600 'dispatch report')]"
    put saved "{\"reports\":[$report],\"waits\":[]}"
    put turns '[{"agent":"a","open":null,"ends":[]}]'
    put published "[$finished]"
  }
  # expect WHO WANTED-WORDS [FILE CONTENT]...: the judge says the words, or nothing where they are empty.
  expect() {
    local said of=$1 want=$2
    good
    shift 2
    while [ $# -gt 0 ]; do
      put "$1" "$2"
      shift 2
    done
    said=$(kills_reading X-1 "$work" >"$work/run.json" && judge_kills "$of" "$work/run.json") || said='the judge does not run'
    if { [ -z "$want" ] && [ -n "$said" ]; } || [[ $said != *"$want"* ]]; then
      printf 'FAIL self-test %s, want "%s", got "%s"\n' "$of" "$want" "$said" >&2
      faults=1
    fi
  }
  expect agent ""
  judges_plant agent "$work" || { printf 'FAIL self-test: the judge does not see its planted fault\n' >&2; faults=1; }
  good
  expect agent "UNKNOWN the process was killed after" kills "$(jq -c '.[1:]' "$work/kills.json")"
  good
  expect agent "UNKNOWN no process was killed after [\"start\"]" kills "$(jq -c '.[1].pids = []' "$work/kills.json")"
  good
  expect agent "UNKNOWN no process ran at the write, and one that came later was killed: [\"start\"]" kills "$(jq -c '.[1].late = true' "$work/kills.json")"
  good
  expect daemon "" kills "$(jq -c 'map(.pids = [])' "$work/kills.json")"
  expect agent "the work was given 2 times" work "{\"attempts\":[$attempt,{\"id\":\"U\",\"definition\":{\"role\":\"implementer\"},\"report\":null}]}"
  expect agent "Dispatch has 0 reports" work '{"attempts":[{"id":"T","definition":{"role":"implementer"},"report":null}]}'
  expect agent "" saved "{\"reports\":[${report//'"T"'/'"P"'},$report,${report//'"T"'/'"R"'}],\"waits\":[]}"
  expect agent "reported the task 2 times" saved "{\"reports\":[$report,$report],\"waits\":[]}"
  expect agent "1 reports wait on the disk" saved "{\"reports\":[$report,{\"attempt\":\"T\",\"saved_at\":\"1970-01-01T01:00:00Z\",\"answer\":null}],\"waits\":[]}"
  expect agent "did nothing for 15 minutes after the kill at: message" talk "[$(call 1950 agent-kills-call),$(call 3100 agent-kills-call)]"
  expect agent "after the kill at: message, start, wait, end, turn" talk "[$(call 900 agent-kills-call)]"
  expect agent "" talk "[$(call 1100 agent-kills-call),$(call 1600 'dispatch task start'),$(call 2100 agent-kills-call),$(call 3450 agent-kills-call)]"
  expect agent "" talk "[$(call 1100 agent-kills-call),$(call 1600 x),$(call 2100 x),$(call 3100 x),$(call 3700 x)]"
  expect agent "did 1 commands of the task again" talk "[$(call 1100 agent-kills-call),$(call 1600 x),$(call 2100 x),$(call 3100 x),$(call 3700 agent-kills-call)]"
  expect agent "a turn of the agent is still open" turns '[{"agent":"a","open":{"turn":"t"},"ends":[]}]'
  expect agent "the architect got 1 messages" published "[$silent,$silent]"
  for kind in worker-died worker-stalled provider-errors worker-restarts-stopped; do
    expect agent "the architect got 1 messages" published "[${finished/phase-finished/$kind}]"
  done
  expect agent "UNKNOWN nobody saw a message of the daemon" published '[]'
  self_test_notices "$work" || faults=$((faults + 1))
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
  launcher | envoy-agent | agent | daemon) ;;
  *) unknown "case '$case'" ;;
esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
case $program in
  omp | claude-code) ;;
  *) unknown "only the conversations of omp and claude-code can be read, not those of $program" ;;
esac
[ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
self_test >/dev/null || unknown "the judge does not see its own faults"
trap - EXIT

keep() {
  staging read "$issue" "${@:2}" >"$dir/reading.json" && mv "$dir/reading.json" "$dir/$1.json"
}
working() {
  keep talk conversation && jq -e '[.[] | select(.kind == "result") | .id] as $done
    | any(.[]; .kind == "call" and (.text | contains("agent-kills-call")) and (.id | IN($done[]) | not))' "$dir/talk.json" >/dev/null
}
# settled: Dispatch has the report, the disk has its answer, and no turn is open.
settled() {
  works_now && keep saved saved && keep turns turns &&
    jq -e 'any(.attempts[]; .definition.role == "implementer" and .report != null)' "$dir/work.json" >/dev/null &&
    jq -e --slurpfile work "$dir/work.json" '[$work[0].attempts[] | select(.definition.role == "implementer") | .id] as $ids
      | [.reports[] | select(.attempt | IN($ids[]))] | . != [] and all(.[]; .answer != null)' "$dir/saved.json" >/dev/null &&
    jq -e 'all(.[]; .open == null)' "$dir/turns.json" >/dev/null
}

read_program='' agents=''
begin_run "agent-kills-$program-$case"
sees_notices
within 3600 "Dispatch has the start of an implementer" works_now || unknown "no implementer started"
within 900 "the implementer runs $program" runs || unknown "the implementer runs ${read_program:-no program that anybody saw}, not $program"
within 1800 "the implementer runs its first command" working || unknown "the implementer ran no command"
echo '[]' >"$dir/kills.json"
for step in $(jq -r '.[]' <<<"$writes"); do
  env STAGING_RUN_MANIFEST="$dir/manifest.json" "$AGENT_STAGING" "do" "$issue" kill-after "$step" "$case" >"$dir/kill-$step.json" &
  watch=$!
  if [ "$step" = message ]; then
    sleep 20
    staging "do" "$issue" say "agent-kills-$RANDOM: this message needs no answer and no work. Go on with your task." >/dev/null || unknown "the message was not sent"
  fi
  if ! wait "$watch"; then
    printf '   %s nobody was killed after the write %s\n' "$(date -u +%FT%TZ)" "$step" >&2
    watch=''
    break
  fi
  watch=''
  jq -c --slurpfile kill "$dir/kill-$step.json" '. + $kill' "$dir/kills.json" >"$dir/reading.json" && mv "$dir/reading.json" "$dir/kills.json"
  printf '   %s the %s was killed after the write %s\n' "$(date -u +%FT%TZ)" "$case" "$step"
done
within 1800 "the report has its answer, and no turn is open" settled || true
sleep 300
{ works_now && keep saved saved && keep turns turns && keep talk conversation && keep published published; } || unknown "nobody can read what happened"
kills_reading "$issue" "$dir" >"$dir/run.json" || unknown "the readings cannot be joined"
jq -c . "$dir/run.json"
wrong=$(judge_kills "$case" "$dir/run.json") || unknown "the observations cannot be read"
if [ -z "$wrong" ]; then
  judges_plant "$case" "$dir" || unknown "the judge does not see the planted fault in the readings of this run"
  printf 'control %s %s: red with the planted fault\n' "$program" "$case"
fi
conclude "$program $case" "$wrong"
