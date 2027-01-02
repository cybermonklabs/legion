#!/usr/bin/env bash
# One case of "the daemon was away while an agent ended its turn", with a real agent.
#
#   agent-daemon-down.sh --program omp|claude-code --case CASE --spec-file FILE --run-dir DIR
#   agent-daemon-down.sh --self-test
#
# CASE is lost-answer, hour-report, hour-silent or hour-errors; the guide scripts/e2e/docs/agent-daemon-down.md says what
# each does.
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-run.sh
. "$root/scripts/e2e/lib/agent-run.sh"

# shellcheck disable=SC2016
talk='
  def said: .kind == "message" and (.name // "") == "";
  def asked: said and (.text | startswith("Your turn ended, and your task "));
  def open_calls: [.[] | select(.kind == "result") | .id] as $done
    | [.[] | select(.kind == "call" and (.text | contains("agent-daemon-down-call")) and (.id | IN($done[]) | not))];'
# The end of a turn that the case is about, in the turns that the launcher has saved.
# shellcheck disable=SC2016
ends='
  def wanted($case): if $case == "hour-errors" then .last_try elif $case == "hour-report" then (.silent or .last_try | not) else .silent end;'

# away_reading CASE ISSUE DIR: what the readings say, for judge_away. turns-down and the log are from before the daemon came
# back, and saved-down has the reports on the disk of the pod then.
away_reading() {
  local file files=()
  for file in turns-down turns-after saved-down stored talk published down; do
    files+=(--slurpfile "${file//-/_}" "$3/$file.json")
  done
  jq -n --arg case "$1" --arg issue "$2" "${files[@]}" "$talk$ends"'
    $down[0] as $down |
    ([$saved_down[0].reports[] | .saved_at | sub("[.][0-9]+"; "") | fromdateiso8601 | select(. >= $down.from)] | first) as $reported |
    ([$turns_down[0][].ends[] | select(wanted($case) and (.confirmed | not) and .at >= $down.from and .at <= $down.to)
      | select($case != "hour-report" or ($reported != null and .at >= $reported))] | last) as $end |
    [$published[0][] | select(.status != null and .status < 300
      and (.to | test("^notifications[.]role[.]legion-[a-z0-9-]+-" + ($issue | ascii_downcase) + "-architect$")))] as $told |
    {turn: $end.turn,
      stored: ($case != "lost-answer" or any($stored[0][]; .turn == $end.turn)),
      seconds: ($down.to - $down.from),
      confirmed: any($turns_after[0][].ends[]; .turn == $end.turn and .confirmed),
      asked: ([$talk[0][] | select(asked)] | length),
      heard: [$talk[0][] | select(said and .at > $down.to) | .text],
      silent: [$told[] | select(.payload.reason? // "" | contains("it ended that turn without an answer too")) | .key],
      died: [$told[] | select(.payload.kind? == "worker-died") | .key],
      stopped: [$told[] | select(.payload.kind? | IN("worker-stalled", "provider-errors", "worker-restarts-stopped")) | .key],
      seen: ($published[0] | length)}'
}

judge_away() {
  jq -r --arg case "$1" --argjson down "$2" '
    (.silent + .died + .stopped | unique | length) as $told |
    if .turn == null then "UNKNOWN no turn of the agent ended in this way while the daemon was away"
    elif .stored | not then "UNKNOWN the daemon ended before it had the end of the turn"
    elif $case != "lost-answer" and .seconds < $down then "UNKNOWN the daemon was away for \(.seconds) seconds, want \($down)"
    elif any((.silent + .died + .stopped)[]; . == "" or . == null) then "UNKNOWN a message to the architect has no key"
    elif $case == "hour-report" and .seen == 0 then "UNKNOWN nobody saw a message of the daemon, so nobody can say what its architect was told"
    else
      (if .confirmed then empty else "the launcher has no answer about the end of the turn after the daemon came back" end),
      (if $case == "hour-report" then
        (if .heard == [] then empty else "the agent had reported, and got \(.heard | length) messages after the daemon came back: \(.heard | map(.[:80]))" end),
        (if $told == 0 then empty else "the agent had reported, and its architect got \($told) messages that it did not" end)
      else
        (if $told == 1 then empty else "the architect got \($told) messages about the agent, want one" end),
        (if $case == "hour-errors" then (if .died == [] then "the architect was not told that the agent ended" else empty end)
          elif .silent == [] then "the architect was not told that the agent says nothing"
          elif .asked == 1 then empty else "the agent was asked \(.asked) times for its report, want once" end)
      end)
    end' "$3"
}

# plant CASE: the same run in which Legion forgot what it had done: it told the architect again, or it sent the agent that
# had reported a message. judges_plant CASE DOWN DIR says whether the judge names that in the readings of this run.
plant() {
  jq --arg case "$1" 'if $case == "hour-report" then .heard += ["Your turn ended, and your task is still open."]
    elif $case == "hour-errors" then .died += ["planted"] else .silent += ["planted"] end'
}
judges_plant() {
  local said
  plant "$1" <"$3/run.json" >"$3/planted.json" && said=$(judge_away "$1" "$2" "$3/planted.json") || return 1
  case $1 in
    hour-report) [[ $said == *"had reported, and got 1 messages"* ]] ;;
    *) [[ $said == *"the architect got 2 messages about the agent"* ]] ;;
  esac
}

self_test() {
  local faults=0 each
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  put() { printf '%s' "$2" >"$work/$1.json"; }
  # turn ID AT CONFIRMED SILENT LAST-TRY
  turn() { printf '{"turn":"%s","number":1,"at":%s,"reason":"completed","confirmed":%s,"silent":%s,"last_try":%s}' "$@"; }
  local question='{"at":1100,"kind":"message","text":"Your turn ended, and your task a of X-1 is still open: there is no report"}'
  local silent='{"at":5000,"to":"notifications.role.legion-smoke-x-1-architect","key":"s","status":200,"payload":{"kind":"message-refused","reason":"Legion asked it, and it ended that turn without an answer too. Look."}}'
  local died='{"at":5000,"to":"notifications.role.legion-smoke-x-1-architect","key":"d","status":200,"payload":{"kind":"worker-died","reason":"ran out"}}'
  local finished='{"at":5000,"to":"notifications.role.legion-smoke-x-1-architect","key":"f","status":200,"payload":{"kind":"phase-finished"}}' kind
  good() {
    local is_silent=true is_last=false
    put down '{"from":1000,"to":4600}'
    put saved-down '{"reports":[]}'
    put stored '[{"turn":"t2"}]'
    put talk "[{\"at\":900,\"kind\":\"message\",\"text\":\"a task waits\"},$question]"
    put published "[$silent,$silent]"
    case $1 in
      hour-report)
        is_silent=false
        put saved-down '{"reports":[{"saved_at":"1970-01-01T00:20:00.123Z"}]}'
        put talk '[{"at":900,"kind":"message","text":"a task waits"}]'
        put published "[$finished]"
        ;;
      hour-errors)
        is_silent=false is_last=true
        put published "[$died]"
        ;;
    esac
    put turns-down "[{\"agent\":\"a\",\"open\":null,\"ends\":[$(turn t1 900 true false false),$(turn t2 1300 false $is_silent $is_last)]}]"
    put turns-after "[{\"agent\":\"a\",\"open\":null,\"ends\":[$(turn t1 900 true false false),$(turn t2 1300 true $is_silent $is_last)]}]"
  }
  # expect CASE WANTED-WORDS [FILE CONTENT]...: the judge says the words, or nothing where they are empty.
  expect() {
    local said of=$1 want=$2
    good "$of"
    shift 2
    while [ $# -gt 0 ]; do
      put "$1" "$2"
      shift 2
    done
    said=$(away_reading "$of" X-1 "$work" >"$work/run.json" && judge_away "$of" 3600 "$work/run.json") || said='the judge does not run'
    if { [ -z "$want" ] && [ -n "$said" ]; } || [[ $said != *"$want"* ]]; then
      printf 'FAIL self-test %s, want "%s", got "%s"\n' "$of" "$want" "$said" >&2
      faults=1
    fi
  }
  for each in lost-answer hour-report hour-silent hour-errors; do
    expect "$each" ""
    judges_plant "$each" 3600 "$work" || { printf 'FAIL self-test %s: the judge does not see its planted fault\n' "$each" >&2; faults=1; }
    expect "$each" "UNKNOWN no turn of the agent ended in this way" turns-down '[]'
    expect "$each" "UNKNOWN no turn of the agent ended in this way" turns-down "[{\"ends\":[$(turn t2 1300 true true true)]}]"
    expect "$each" "UNKNOWN no turn of the agent ended in this way" down '{"from":1400,"to":5000}'
    expect "$each" "UNKNOWN no turn of the agent ended in this way" turns-down "[{\"ends\":[$(turn t2 4700 false true true)]}]"
    expect "$each" "the launcher has no answer about the end" turns-after "[{\"ends\":[$(turn t2 1300 false true false),$(turn t3 4700 true true false)]}]"
  done
  for each in lost-answer hour-silent hour-errors; do
    expect "$each" "UNKNOWN no turn of the agent ended in this way" turns-down "[{\"ends\":[$(turn t2 1300 false false false)]}]"
  done
  expect hour-report "UNKNOWN no turn of the agent ended in this way" turns-down "[{\"ends\":[$(turn t2 1300 false true false)]}]"
  for each in hour-report hour-silent hour-errors; do
    expect "$each" "UNKNOWN the daemon was away for 600 seconds" down '{"from":1000,"to":1600}'
  done
  expect lost-answer "UNKNOWN the daemon ended before it had the end" stored '[{"turn":"t1"}]'
  for each in lost-answer hour-silent; do
    expect "$each" "the architect got 0 messages" published '[]'
    expect "$each" "the architect got 0 messages" published "[${silent/x-1-/x-12-}]"
    expect "$each" "the architect got 0 messages" published "[${silent/architect/implementer}]"
    expect "$each" "the architect got 0 messages" published "[${silent/\"status\":200/\"status\":null}]"
    expect "$each" "the architect got 2 messages" published "[$silent,${silent/\"key\":\"s\"/\"key\":\"r\"}]"
    expect "$each" "the architect got 2 messages" published "[$silent,$died]"
    expect "$each" "the architect was not told that the agent says nothing" published "[$died]"
    expect "$each" "the agent was asked 2 times" talk "[$question,$question]"
    expect "$each" "UNKNOWN a message to the architect has no key" published "[${silent/\"key\":\"s\"/\"key\":\"\"}]"
  done
  expect hour-errors "the architect got 0 messages" published '[]'
  expect hour-errors "the architect got 2 messages" published "[$died,${died/\"key\":\"d\"/\"key\":\"e\"}]"
  expect hour-errors "the architect was not told that the agent ended" published "[$silent]"
  expect hour-report "UNKNOWN no turn of the agent ended in this way" saved-down '{"reports":[]}'
  expect hour-report "UNKNOWN no turn of the agent ended in this way" saved-down '{"reports":[{"saved_at":"1970-01-01T00:30:00Z"}]}'
  expect hour-report "had reported, and got 1 messages" talk "[{\"at\":4700,\"kind\":\"message\",\"text\":\"a task waits\"}]"
  expect hour-report "" talk "[{\"at\":4700,\"kind\":\"message\",\"name\":\"developer\",\"text\":\"its own\"}]"
  expect hour-report "its architect got 1 messages" published "[$silent]"
  expect hour-report "UNKNOWN nobody saw a message of the daemon" published '[]'
  for kind in worker-stalled provider-errors worker-restarts-stopped; do
    expect hour-report "its architect got 1 messages" published "[${finished/phase-finished/$kind}]"
    expect hour-silent "the architect got 2 messages" published "[$silent,${finished/phase-finished/$kind}]"
  done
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
  lost-answer | hour-report | hour-silent | hour-errors) ;;
  *) unknown "case '$case'" ;;
esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
case $program in
  omp | claude-code) ;;
  *) unknown "only the conversations of omp and claude-code can be read, not those of $program" ;;
esac
away=${AGENT_DAEMON_DOWN_SECONDS:-3600}
[[ $away =~ ^[1-9][0-9]*$ ]] || unknown "AGENT_DAEMON_DOWN_SECONDS is a number of seconds"
[ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
self_test >/dev/null || unknown "the judge does not see its own faults"
trap - EXIT

# keep NAME READING...: writes a reading to DIR/NAME.json, and leaves the last one there when it fails.
keep() {
  staging read "$issue" "${@:2}" >"$dir/reading.json" && mv "$dir/reading.json" "$dir/$1.json"
}
# working [asked]: the implementer runs its slow command, in the turn in which it was asked for its report where it says so.
working() {
  keep talk conversation && jq -e --arg asked "${1:-}" "$talk"'
    ([to_entries[] | select(.value | asked) | .key] | last) as $at |
    ($asked == "" or $at != null) and (.[($at // 0):] | open_calls != [])' "$dir/talk.json" >/dev/null
}
# stored: the daemon has the end of the silent turn, and the launcher does not know it.
stored() {
  keep turns-down turns && keep log log &&
    jq '[.[] | select(.msg == "taskway: a turn of an agent that the launcher runs has ended") | {turn}]' "$dir/log.json" >"$dir/stored.json" &&
    jq -e --slurpfile stored "$dir/stored.json" 'any(.[].ends[]; .silent and (.confirmed | not) and (.turn | IN($stored[0][].turn)))' "$dir/turns-down.json" >/dev/null
}
confirmed() {
  keep turns-after turns && jq -e 'all(.[].ends[]; .confirmed)' "$dir/turns-after.json" >/dev/null
}
ended_away() { keep turns-down turns && keep saved-down saved; }
tried_last() { keep turns-down turns && jq -e 'any(.[].ends[]; .last_try and (.confirmed | not))' "$dir/turns-down.json" >/dev/null; }

read_program='' agents=''
begin_run "agent-daemon-down-$program-$case"
sees_notices
within 3600 "Dispatch has the start of an implementer" works_now || unknown "no implementer started"
within 900 "the implementer runs $program" runs || unknown "the implementer runs ${read_program:-no program that anybody saw}, not $program"
echo '{"reports":[]}' >"$dir/saved-down.json"
echo '[]' >"$dir/stored.json"
if [ "$case" = lost-answer ]; then
  within 1800 "the implementer was asked for its report, and runs a command" working asked || unknown "the implementer ran no command after it was asked for its report"
  from=$(date +%s) faulty=yes
  staging on "$issue" daemon lose-answer || unknown "the fault did not start"
  within 900 "the daemon has the end of the turn, and the launcher has no answer" stored || unknown "the daemon did not get the end of a turn without a report"
  to=$(date +%s)
  staging "do" "$issue" daemon kill || unknown "no new daemon serves"
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
else
  within 1800 "the implementer runs its first command" working || unknown "the implementer ran no command"
  if [ "$case" = hour-errors ]; then
    faulty=yes
    staging on "$issue" model status:529 || unknown "the fault did not start"
  fi
  from=$(date +%s) stopped=yes
  staging "do" "$issue" daemon stop || unknown "the daemon did not stop"
  printf '   %s the daemon is down for %s seconds\n' "$(date -u +%FT%TZ)" "$away"
  rests "$away"
  # The program itself calls the model again before its turn fails: Oh My Pi for about 10 minutes, in each turn.
  [ "$case" != hour-errors ] || within 3600 "the launcher tries no more" tried_last || unknown "the launcher still tried after the hour"
  within 300 "the turns were read before the daemon came back" ended_away || unknown "nobody can read the turns of the agent"
  if [ -n "$faulty" ]; then
    staging off "$issue" || unknown "the fault did not end"
    faulty=''
  fi
  to=$(date +%s)
  staging "do" "$issue" daemon start || unknown "the daemon did not start"
  stopped=''
fi
jq -n --argjson from "$from" --argjson to "$to" '{$from, $to}' >"$dir/down.json"
within 900 "the daemon has confirmed each end of a turn" confirmed || true
sleep 300
{ keep turns-after turns && keep talk conversation && keep published published; } || unknown "nobody can read what happened"
away_reading "$case" "$issue" "$dir" >"$dir/run.json" || unknown "the readings cannot be joined"
jq -c . "$dir/run.json"
wrong=$(judge_away "$case" "$away" "$dir/run.json") || unknown "the observations cannot be read"
if [ -z "$wrong" ]; then
  judges_plant "$case" "$away" "$dir" || unknown "the judge does not see the planted fault in the readings of this run"
  printf 'control %s %s: red with the planted fault\n' "$program" "$case"
fi
conclude "$program $case" "$wrong"
