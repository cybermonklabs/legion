#!/usr/bin/env bash
# One case of "an agent waits for its own background work" on staging or on a copy of the whole system: the agent of a
# task starts a job, declares a wait for it and ends its turn, and the end of the job starts its next turn.
#
#   agent-own-turns.sh --program omp|claude-code --case job|subagent --spec-file FILE --run-dir DIR
#   agent-own-turns.sh --self-test
#
# The guide is scripts/e2e/docs/agent-own-turns.md. Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the
# run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-run.sh
. "$root/scripts/e2e/lib/agent-run.sh"

# judge ROWS LIMIT NOW: what is wrong in the rows of a conversation, or nothing. The next turn has to start within LIMIT
# seconds of the time that the job printed, and the agent has to do something within a minute, before another message.
# After 90 seconds without a next turn at NOW, none came.
judge() {
  jq -er --argjson limit "$2" --argjson now "$3" '
    def job: .text // "" | [capture("job-ended (?<word>[0-9a-f]{12}) (?<at>[0-9]{10})")] | first;
    [.[] | select(.kind == "call" and (.text | test("dispatch declare-wait"))) | .id] as $asked
    | [range(length) as $n | .[$n] | select(.kind == "result" and (.id | IN($asked[]))) | {$n, at, text}] as $answers
    | [$answers[] | select(.text // "" | test("\"sent\":true,\"status\":2[0-9][0-9]"))][0] as $wait
    | .[($wait.n // 0) + 1:] as $rest
    | [range($rest | length) | select($rest[.].kind == "message")][0] as $turn
    | if $answers == [] then "UNKNOWN the agent declared no wait"
      elif $wait == null then "the wait was not taken: \($answers[-1].text)"
      elif $turn == null then
        if any($rest[]; .kind == "result" and job != null) then "UNKNOWN the agent waited for the job in the turn that started it"
        elif $now - $wait.at < 90 then "UNKNOWN the job still runs"
        else "no turn started after the end of the job" end
      elif $turn == 0 or $rest[$turn - 1].kind != "answer" then "UNKNOWN the agent was still in its turn when the next message came"
      elif $rest[$turn].text // "" | test("no wait that you declared is open") then "the launcher asked for a report while the declared wait was open"
      else
        [$rest[$turn:][] | select(.kind == "message" or .kind == "result") | job | values][0] as $job
        | $rest[$turn].at as $started
        | (first($rest[$turn + 1:][] | select(.kind != "result")) // null) as $next
        | if $job == null then "the agent had another turn, and the output of the job never reached it"
          elif $started < ($job.at | tonumber) then "UNKNOWN another message came before the end of the job"
          elif $started - ($job.at | tonumber) > $limit then "the next turn started \($started - ($job.at | tonumber) | floor) seconds after the end of the job"
          elif [$rest[] | select(.kind == "message" and (job.word == $job.word))] | length > 1 then "the result of the job came more than once"
          elif $next == null and $now - $started < 60 then "UNKNOWN the agent did nothing yet after the end of the job"
          elif $next == null then "the agent did nothing when the job had ended"
          elif $next.kind == "message" or $next.at - $started > 60 then "the agent did nothing when the job had ended, until \(if $next.kind == "message" then "another message came" else "\($next.at - $started | floor) seconds later" end)"
          elif any($rest[$turn:][]; .kind == "answer" and (.text // "" | contains($job.word))) | not then "the agent did not repeat the word that only the job printed"
          else "" end
      end' "$1"
}

self_test() {
  local work faults=0 got
  work=$(mktemp -d)
  jq -n '[
    {at: 100, id: "a", kind: "call", name: "bash", text: ({command: "sleep 30; echo job-ended $(word) $(date +%s)", async: true} | tojson)},
    {at: 101, id: "a", kind: "result", name: "bash", text: "Background job sleep-1 started"},
    {at: 102, id: "b", kind: "call", name: "bash", text: ({command: "dispatch declare-wait --own-job"} | tojson)},
    {at: 104, id: "b", kind: "result", name: "bash", text: "{\"key\":\"k\",\"saved\":true,\"sent\":true,\"status\":200}"},
    {at: 106, id: "c", kind: "answer", name: "", text: "I wait."},
    {at: 1000000131, id: "d", kind: "message", name: "async-result", text: "Background job sleep-1 (bash) ended\njob-ended 0123456789ab 1000000130"},
    {at: 1000000134, id: "e", kind: "answer", name: "", text: "The job printed job-ended 0123456789ab 1000000130"}]' >"$work/good.json"
  self_test_row() {
    jq "$2" "$work/good.json" >"$work/bad.json"
    got=$(judge "$work/bad.json" 10 1000000200) || got="the judge failed"
    [ "$got" = "$3" ] || { printf 'FAIL self-test %s: "%s", not "%s"\n' "$1" "$got" "$3" >&2; faults=1; }
  }
  self_test_row 'a good run' '.' ''
  self_test_row 'Claude Code reads the output from a file' '.[5] |= (.name = "" | .text = "<task-notification>") | .[6:6] = [{at: 1000000132, id: "r", kind: "result", name: "Read", text: "job-ended 0123456789ab 1000000130"}]' ''
  self_test_row 'no wait' 'del(.[2, 3])' 'UNKNOWN the agent declared no wait'
  self_test_row 'a refused wait' '.[3].text = "dispatch declare-wait: refused (422)"' 'the wait was not taken: dispatch declare-wait: refused (422)'
  self_test_row 'a refused wait and a good one' '.[2:2] = [{at: 101, id: "x", kind: "call", name: "bash", text: "dispatch declare-wait"}, {at: 101, id: "x", kind: "result", name: "bash", text: "dispatch declare-wait: refused (422)"}]' ''
  self_test_row 'no turn after the end' 'del(.[5, 6])' 'no turn started after the end of the job'
  self_test_row 'the job ran in the turn' 'del(.[5, 6]) + [{at: 1000000131, id: "h", kind: "result", name: "wait", text: "job-ended 0123456789ab 1000000130"}]' 'UNKNOWN the agent waited for the job in the turn that started it'
  self_test_row 'the turn goes on' '.[4:5] = [{at: 106, id: "h", kind: "call", name: "bash", text: "sleep 60"}]' 'UNKNOWN the agent was still in its turn when the next message came'
  self_test_row 'asked for its report' '.[5:5] = [{at: 110, id: "s", kind: "message", name: "", text: "there is no report of it, and no wait that you declared is open."}, {at: 112, id: "t", kind: "answer", name: "", text: "I wait."}]' 'the launcher asked for a report while the declared wait was open'
  self_test_row 'another message' '.[5:5] = [{at: 110, id: "s", kind: "message", name: "envoy", text: "hello"}, {at: 112, id: "t", kind: "answer", name: "", text: "I wait."}]' 'UNKNOWN another message came before the end of the job'
  self_test_row 'a late turn' '.[5].at += 9 | .[6].at += 9' ''
  self_test_row 'a message, and nothing after it' 'del(.[6])' 'the agent did nothing when the job had ended'
  self_test_row 'a message without a turn' '.[6].at += 600' 'the agent did nothing when the job had ended, until 603 seconds later'
  self_test_row "a message without a turn, and the daemon's reminder" '.[6:6] = [{at: 1000000700, id: "w", kind: "message", name: "envoy", text: "The time of your wait came"}]' 'the agent did nothing when the job had ended, until another message came'
  self_test_row 'a wait that Dispatch refused' '.[3].text = "{\"key\":\"k\",\"saved\":true,\"sent\":true,\"status\":422}"' 'the wait was not taken: {"key":"k","saved":true,"sent":true,"status":422}'
  self_test_row 'a turn that is too late' '.[5].at += 15 | .[6].at += 15' 'the next turn started 16 seconds after the end of the job'
  self_test_row 'a turn without the result' '.[5].text = "a job ended" | .[6].text = "I do not know."' 'the agent had another turn, and the output of the job never reached it'
  self_test_row 'the result twice' '.[6:6] = [.[5]]' 'the result of the job came more than once'
  self_test_row 'the word is not repeated' '.[6].text = "The job ended."' 'the agent did not repeat the word that only the job printed'
  jq 'del(.[5, 6]) | .[3].at = 1000000150' "$work/good.json" >"$work/bad.json"
  got=$(judge "$work/bad.json" 10 1000000200)
  [ "$got" = "UNKNOWN the job still runs" ] || { printf 'FAIL self-test a job that runs: "%s"\n' "$got" >&2; faults=1; }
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
# The model of a subagent needs some seconds for its answer after the command in it has ended.
case $case in
  job) limit=10 ;;
  subagent) limit=40 ;;
  *) unknown "case '$case'" ;;
esac
case $program in
  omp | claude-code) ;;
  *) unknown "the conversations of '$program' cannot be read" ;;
esac
[ -n "$dir" ] && [ -r "$spec" ] || unknown "--spec-file and --run-dir are needed"
[ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
self_test >/dev/null || unknown "the judge does not see its own faults"

judged() {
  staging read "$issue" conversation >"$dir/reading.json" && mv "$dir/reading.json" "$dir/conversation.json" &&
    wrong=$(judge "$dir/conversation.json" "$limit" "$(date +%s)")
}
settled() { judged && [[ $wrong != UNKNOWN* && $wrong != *"never reached it" && $wrong != *"did not repeat the word"* ]]; }
reported() { works_now && jq -e 'any(.attempts[]; .definition.role == "implementer" and .report != null)' "$dir/work.json" >/dev/null; }

begin_run "own-turns-$case"
within 3600 "Dispatch has the start of an implementer" works_now || unknown "no implementer started"
within 900 "the implementer runs $program" runs || unknown "the implementer runs ${read_program:-no program that anybody saw}, not $program"
within 900 "the implementer has its task" began || unknown "the implementer did not get its task"
within 900 "the agent had its next turn, or none came" settled || true
within 900 "the task has a report" reported || true
judged || unknown "nobody can read the conversation"
conclude "$program $case" "$wrong"
