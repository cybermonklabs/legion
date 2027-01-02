#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
agent-stop.sh: a person stops an issue, and its agents and their background work end (INFRA-8609)

  bash scripts/e2e/agent-stop.sh --issue <key> --turn <file> --job <file>
      [--pod <name> --namespace <name> --context <name>] [--limit <seconds>] [--quiet <seconds>]
  bash scripts/e2e/agent-stop.sh --program <name> --case <case> --spec-file <file> --run-dir <dir>
  bash scripts/e2e/agent-stop.sh --self-test

With --issue it runs against a deployment that works on the issue already. Two agents of the issue
share a working copy. One of them runs this in a turn, the other has left it as a background job in a
session of its own (setsid):

  while :; do date +%s.%N >>FILE; sleep 1; done

--turn and --job name the two files, as absolute paths. Without --pod the agents run on this machine,
as with tmux. The person's own dispatch login moves the issue to Backlog. After --limit seconds (10,
the limit of INFRA-3570 R45) neither file may get a line, and no process of the issue may be left.
For --quiet seconds (600) no agent may start on it.

With --case it runs on staging. staging-run.ts makes the issue from --spec-file, whose two
implementers start the two writers themselves, and AGENT_STAGING reads the issue and causes each fault.
STAGING_RUN_STOP_COMMAND moves the issue to Backlog, and STAGING_RUN_BACK_COMMAND to Todo. The cases:

  backlog          the stop, and after the quiet time the move back, which starts the work once
  one-task         a comment asks the architect to cancel the task of the background job
  daemon-down      the daemon is down when the person moves the issue
  back-while-down  the issue moves to Backlog and back while the daemon is down
  pod-cut          the pod and the daemon cannot reach each other for 3 minutes
  envoy-cut        the daemon cannot reach NATS for up to a minute
  event-lost       the daemon never gets the event of the stop, and a later comment makes it look
  late-stop        the daemon gets the event of the stop only when newer agents run
  control          the event of the stop is lost, Dispatch answers the daemon with 503 about the issue, and
                   nothing follows, so the agents stay, and the case holds only when the check fails
  one-task-control
                   the script starts a third writer in the pod, outside the agents, where the stop
                   cannot reach it, and the case holds only when the check fails on that writer

In the cases with a fault, each file may get one more line after the daemon had the stop and could
reach the pod again. The guide is scripts/e2e/docs/agent-stop.md.

Exit 0 is PASS, 1 is FAIL, and 2 is UNKNOWN: the script could not see what it judges.
EOF
}

unknown() {
  echo "UNKNOWN: $*" >&2
  exit 2
}

writer_of() {
  awk -v name="$1" '{
    for (i = 1; i < NF; i++)
      if ($i == name && substr($(i + 1), 1, 1) == "/") { print $(i + 1); exit }
  }'
}

both_run() {
  jq -e --arg program "$1" --argjson before "${2:-[]}" '
    [.[] | select(.role == "implementer" and .program == $program) | {agent, generation}] - [$before[] | {agent, generation}] | length >= 2' >/dev/null
}

first_after() {
  jq -r --argjson after "$1" '[.[] | select(.action == "count" and (.door | IN($ARGS.positional[]))) | .at[] | select(. > $after)] |
    min // empty' --args "${@:2}"
}

lost_one() { jq -e 'any(.[]; .action == "lose" and .most > 0)' >/dev/null; }

launches_in() {
  awk '{ split($0, part, "/") && pid = part[3] } sub(/^[^:]*:XDG_STATE_HOME=/, "") { home[pid] = $0 }
    sub(/^[^:]*:LEGION_GENERATION=/, "") { generation[pid] = $0 }
    END { for (pid in home) if (pid in generation) print pid, generation[pid], home[pid] }'
}

by_launch() {
  awk -v side="$1" -v seen=" ${*:4} " 'FILENAME == ARGV[1] { pid = $1; sub(/^[^ ]* /, ""); was[$0]; next }
    FILENAME == ARGV[2] { pid = $1; sub(/^[^ ]* /, ""); is[pid] = $0; next }
    NF {
      split($1, id, ":")
      if (index(seen, " " $1 " ")) old = 1
      else if (id[1] in is) old = is[id[1]] in was
      else next
      if (old == (side == "old")) print
    }' "$2" "$3" -
}

launched_again() {
  jq -nr --arg stays "$3" --slurpfile before "$1" --slurpfile after "$2" '
    def launches: [.attempts[] | {agent: .definition.agent, id} + (.launches | to_entries[] | {key})];
    ($after[0] | launches) - ($before[0] | launches) | map(.agent) | unique - [$stays] |
      map("the agent \(.) was launched on the stopped work") | join("; ")' ||
    echo "UNKNOWN nobody can compare the launches before the stop with those after it"
}

lines_between() { awk -v from="$1" -v to="$2" '$1 > from && $1 <= to { n++ } END { print n + 0 }'; }

wrote_until() { awk -v at="$1" '$1 > at - 5 && $1 <= at { n++ } END { exit !n }'; }

started_once() {
  jq -nr --slurpfile before "$1" --slurpfile after "$2" '
    def attempts($agent): [.attempts[] | select(.definition.agent == $agent) | {id, started: .started_at, starts: (.launches | length)}];
    def moment: sub("Z$"; "");
    def known: .id | IN($before[0].attempts[].id);
    [$after[0].attempts[] | select((.definition.agent | IN("turn", "job")) and known) | .launches[].ended_at] as $ends |
    [("turn", "job") as $agent | ($before[0] | attempts($agent)) as $was | ($after[0] | attempts($agent)) as $is |
      [$is[] | select(known | not)] as $new |
      if $was == [] then "UNKNOWN Dispatch had no attempt of \($agent) before the stop"
      elif ($new | length) != 1 then "the task of \($agent) has \($new | length) new attempts, want one"
      elif $new[0].starts != 1 then "the new attempt of \($agent) started \($new[0].starts) times, want once"
      elif $is - $was != $new then "an old attempt of \($agent) was launched again"
      elif any($ends[]; . == null or (moment > ($new[0].started | moment))) then "a new agent of \($agent) started before the old ones had ended"
      else empty end] | sort | reverse | join("; ")' ||
    echo "UNKNOWN nobody can compare the work before the stop with the work after it"
}
waited_for_work() {
  jq -nr --argjson moved "$1" --slurpfile before "$2" --slurpfile after "$3" '
    $after[0].attempts[] | select((.definition.agent | IN("turn", "job")) and (.id | IN($before[0].attempts[].id) | not)) |
    "\(.definition.agent): the new attempt started \((.started_at | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601) - $moved | round) seconds after the move back"'
}

# is_cancelled says whether Dispatch has cancelled the task of that agent.
is_cancelled() {
  jq -e --arg agent "$1" '[.attempts[] | select(.definition.agent == $agent) | .task_key] as $keys |
    any(.tasks[]; .cancelled and (.key | IN($keys[])))' >/dev/null
}

# ran prints the processes of an agent, and its conversation: from its name in the plan, its name in the
# pod, a file with the agents that run, and one with the work of the issue. A pod that was built before the
# plan gives an agent of the plan the name of a free place.
ran() {
  jq -nc --arg agent "$1" --arg place "$2" --slurpfile agents "$3" --slurpfile work "$4" '
    [$work[0].attempts[] | select(.definition.agent == $agent) | .launches[] | .session // empty] as $sessions |
    [$agents[0][] | select(.agent | IN($place, $agent)) | {generation, pids, conversation: $sessions[-1]}]'
}

# went_on prints what shows that an agent did not go on, from what ran before and after, the time of the
# last line of its file, and the time now.
went_on() {
  jq -nr --arg agent "$1" --argjson was "$2" --argjson is "$3" --argjson last "$4" --argjson now "$5" '
    if $was == [] then "UNKNOWN nobody saw the agent \($agent) before the stop"
    elif any($was[]; .conversation == null) then "UNKNOWN Dispatch had no conversation of the agent \($agent) before the stop"
    elif $is == [] then "the agent \($agent) ended too"
    elif ($is | map(del(.conversation))) != ($was | map(del(.conversation))) then "the agent \($agent) was started again"
    elif any($is[]; .conversation == null) then "UNKNOWN Dispatch had no conversation of the agent \($agent) after the stop"
    elif $is != $was then "the agent \($agent) has another conversation"
    elif $now - $last > 60 then "the agent \($agent) wrote nothing in the last \($now - $last | floor) seconds"
    else empty end'
}

# may_not_run prints the agents that may not run after the stop: each one, or, where the agent in the given
# place goes on, each other implementer.
may_not_run() {
  jq -c --arg place "$1" --arg agent "${2:-$1}" '.[] |
    select($place == "" or (.role == "implementer" and (.agent | IN($place, $agent) | not)))'
}

# stop_task asks for the cancellation as a person, and keeps the last time at which the task still stood.
stop_task() {
  local at=() until=$((SECONDS + 1800))
  clocks || return 1
  staging "do" "$issue" say 'Plan version 2: a person stops the task "job". Register the next version of the plan without that task, and name it with this reason in "cancellations". The task "turn" stays as it is and goes on, and the task "check" needs and attests "turn" alone.' architect \
    >/dev/null 2>>"$evidence/errors" || return 1
  while at=("$stopped" "$began") && clocks && [ "$SECONDS" -lt "$until" ]; do
    dispatch_reads "/workflow" >"$evidence/work" || return 1
    if is_cancelled job <"$evidence/work"; then
      stopped=${at[0]} began=${at[1]}
      return
    fi
    sleep 0.2
  done
  return 1
}

control_verdict() {
  if [[ $1 =~ (^|; )job\ wrote\ [0-9.]+\ seconds\ after\ the\ stop ]]; then
    echo "PASS: the check failed on a writer that no stop reached: $1"
  elif [ "$2" = gone ]; then
    echo "UNKNOWN: the pod ended with the stop, so the writer outside the agents could not write on"
  else
    echo "FAIL: the check did not fail on a writer that no stop reached${1:+: $1}"
  fi
}

# shellcheck disable=SC2016
self_test() {
  local faults=0 listed outer
  same() {
    [ "$2" = "$3" ] || {
      printf 'FAIL self-test, %s: want "%s", got "%s"\n' "$1" "$3" "$2" >&2
      faults=1
    }
  }
  outer='101:7 /bin/bash -c eval '\''/bin/sh -c "while :; do date >>\"$1\"; done" agent-stop-turn "$PWD/agent-stop-turn.log"'\'''
  listed=$(printf '%s\n' "$outer" \
    '102:8 /bin/sh -c while :; do date +%s.%N >>"$1"; sleep 1; done agent-stop-turn /legion/workspaces/o/r/t-1/agent-stop-turn.log ' \
    '103:9 /bin/sh -c while :; do date +%s.%N >>"$1"; sleep 1; done agent-stop-job /legion/workspaces/o/r/t-1.b/agent-stop-job.log ' \
    '104:9 sh -c true agent-stop-turned /tmp/other.log ')
  same "the turn's writer" "$(writer_of agent-stop-turn <<<"$listed")" /legion/workspaces/o/r/t-1/agent-stop-turn.log
  same "the job's writer" "$(writer_of agent-stop-job <<<"$listed")" /legion/workspaces/o/r/t-1.b/agent-stop-job.log
  same "the shell that has not expanded the path" "$(writer_of agent-stop-turn <<<"$outer")" ''
  same "another name" "$(writer_of agent-stop <<<"$listed")" ''
  runs() { if both_run "$1" <<<"$2"; then echo yes; else echo no; fi; }
  local claude='{"role":"implementer","program":"claude-code"}'
  same "two implementers" "$(runs claude-code "[$claude,$claude]")" yes
  same "one implementer runs another program" "$(runs claude-code "[$claude,{\"role\":\"implementer\",\"program\":\"codex\"}]")" no
  same "an architect and an implementer" "$(runs claude-code "[$claude,{\"role\":\"architect\",\"program\":\"claude-code\"}]")" no
  same "nothing runs" "$(runs claude-code '[]')" no
  local omp='{"role":"implementer","program":"omp"}'
  same "two implementers on Oh My Pi" "$(runs omp "[$omp,$omp]")" yes
  same "one implementer is not on Oh My Pi" "$(runs omp "[$omp,$claude]")" no
  local left='1 processes of T-1 are left'
  same "the writer wrote on" "$(control_verdict "job wrote 41.2 seconds after the stop; $left" here)" \
    "PASS: the check failed on a writer that no stop reached: job wrote 41.2 seconds after the stop; $left"
  same "only the turn wrote on" "$(control_verdict "turn wrote 12.0 seconds after the stop; $left" here)" \
    "FAIL: the check did not fail on a writer that no stop reached: turn wrote 12.0 seconds after the stop; $left"
  same "the check passed" "$(control_verdict '' here)" "FAIL: the check did not fail on a writer that no stop reached"
  same "the pod ended" "$(control_verdict '' gone)" \
    "UNKNOWN: the pod ended with the stop, so the writer outside the agents could not write on"
  cancelled() { if is_cancelled job <<<"$1"; then echo yes; else echo no; fi; }
  local attempts='"attempts":[{"task_key":"k1","definition":{"agent":"turn"}},{"task_key":"k2","definition":{"agent":"job"}}]'
  same "the task of the job is cancelled" "$(cancelled "{$attempts,\"tasks\":[{\"key\":\"k1\",\"cancelled\":false},{\"key\":\"k2\",\"cancelled\":true}]}")" yes
  same "the other task is cancelled" "$(cancelled "{$attempts,\"tasks\":[{\"key\":\"k1\",\"cancelled\":true},{\"key\":\"k2\",\"cancelled\":false}]}")" no
  same "no task is known" "$(cancelled '{"attempts":[],"tasks":[]}')" no
  one() { printf '[{"generation":%s,"pids":[8],"conversation":%s}]' "$1" "$2"; }
  local was
  was=$(one 1 '"b"')
  same "the other agent goes on" "$(went_on turn "$was" "$was" 100.5 101.5)" ''
  same "the other agent is not known" "$(went_on turn '[]' "$was" 100.5 101.5)" "UNKNOWN nobody saw the agent turn before the stop"
  same "its conversation is not known" "$(went_on turn "$(one 1 null)" "$(one 1 null)" 100.5 101.5)" "UNKNOWN Dispatch had no conversation of the agent turn before the stop"
  same "the other agent ended" "$(went_on turn "$was" '[]' 100.5 101.5)" "the agent turn ended too"
  same "the other agent is a new one" "$(went_on turn "$was" "$(one 2 '"b"')" 100.5 101.5)" "the agent turn was started again"
  same "the other agent has a new conversation" "$(went_on turn "$was" "$(one 1 '"c"')" 100.5 101.5)" "the agent turn has another conversation"
  same "its conversation is lost" "$(went_on turn "$was" "$(one 1 null)" 100.5 101.5)" "UNKNOWN Dispatch had no conversation of the agent turn after the stop"
  same "the other agent is a new one without a conversation" "$(went_on turn "$was" "$(one 2 null)" 100.5 101.5)" "the agent turn was started again"
  same "the other agent writes no more" "$(went_on turn "$was" "$was" 100.5 190.7)" "the agent turn wrote nothing in the last 90 seconds"
  local stands="{$attempts,\"tasks\":[{\"key\":\"k2\",\"cancelled\":false}]}" gone="{$attempts,\"tasks\":[{\"key\":\"k2\",\"cancelled\":true}]}"
  local agents='[{"role":"architect","agent":"architect","generation":1,"pids":[3]},{"role":"implementer","agent":"place-1","generation":1,"pids":[8]},{"role":"implementer","agent":"place-2","generation":1,"pids":[9]}]'
  local launches='{"attempts":[{"definition":{"agent":"job"},"launches":[{"session":"a"}]},{"definition":{"agent":"turn"},"launches":[{"session":"z"},{"session":"b"},{}]}]}'
  same "an agent in a place" "$(ran turn place-1 <(echo "$agents") <(echo "$launches"))" "$was"
  same "an agent in no place" "$(ran turn turn <(echo "$agents") <(echo "$launches"))" '[]'
  local named=${agents//place-1/turn}
  same "an agent in a place, with its name in the plan" "$(ran turn place-1 <(echo "$named") <(echo "$launches"))" "$was"
  same "who may not run beside the agent with that name" "$(may_not_run place-1 turn <<<"$named" | jq -r .agent)" place-2
  same "who may not run beside the other agent" "$(may_not_run place-1 <<<"$agents" | jq -r .agent)" place-2
  same "who may not run on a stopped issue" "$(may_not_run '' <<<"$agents" | jq -r .agent | tr '\n' ' ')" "architect place-1 place-2 "
  # shellcheck disable=SC2030
  same "the last time at which the task stood" "$(
    evidence=$(mktemp -d) began=0 read=0
    clocks() { stopped=$((began += 1)); }
    staging() { :; }
    sleep() { :; }
    dispatch_reads() { read=$((read + 1)) && if [ "$read" -lt 4 ]; then echo "$stands"; else echo "$gone"; fi; }
    stop_task && echo "$stopped $began"
    rm -r "$evidence"
  )" "4 4"
  again() { if both_run omp "[$(one turn 1),$(one job 2)]" <<<"[$1,$2]"; then echo yes; else echo no; fi; }
  one() { printf '{"role":"implementer","program":"omp","agent":"%s","generation":%s}' "$1" "$2"; }
  same "two new agents" "$(again "$(one turn 2)" "$(one job 3)")" yes
  same "one of the old agents" "$(again "$(one turn 2)" "$(one job 2)")" no
  local met='[{"door":"dispatch","action":"count","at":[3.5,9.25]},{"door":"nats","action":"count","at":[7.5]},
    {"door":"daemon","action":"count","at":[12.5]},{"door":"daemon","action":"refuse","at":[6.5]}]'
  same "the daemon had the stop" "$(first_after 5 dispatch nats <<<"$met")" 7.5
  same "the daemon reached the pod" "$(first_after 5 daemon <<<"$met")" 12.5
  same "the daemon never reached the pod" "$(first_after 20 daemon <<<"$met")" ''
  lost() { if lost_one <<<"$1"; then echo yes; else echo no; fi; }
  same "the event of the stop is lost" "$(lost '[{"action":"lose","requests":1,"most":1},{"action":"lose","requests":0,"most":0}]')" yes
  same "another event is lost" "$(lost '[{"action":"lose","requests":0,"most":0},{"action":"lose","requests":2,"most":0}]')" no
  same "the lines after the stop" "$(printf '%s\n' 4.5 5.5 6.5 9.5 | lines_between 5 7)" 2
  same "no line after the stop" "$(printf '%s\n' 4.5 | lines_between 5 7)" 0
  wrote() { if printf '%s\n' 4.5 5.5 6.5 | wrote_until "$1"; then echo yes; else echo no; fi; }
  same "a file that grew until the daemon had the stop" "$(wrote 7.2)" yes
  same "a file that stood still long before" "$(wrote 26.5)" no
  same "a file that grew only after it" "$(wrote 4.2)" no
  local known now_run listing
  known=$(printf '/proc/%s\n' 3/environ:XDG_STATE_HOME=/s/architect 3/environ:LEGION_GENERATION=2 '8/environ:XDG_STATE_HOME=/s/place 1' \
    8/environ:LEGION_GENERATION=1 9/environ:LEGION_GENERATION=1 | launches_in | sort)
  same "the launches of two agents" "$known" "$(printf '%s\n' '3 2 /s/architect' '8 1 /s/place 1')"
  now_run=$(printf '%s\n' "$known" '12 2 /s/place 1' '13 1 /s/place-2' '14 1 /s/place 1')
  now_run=$(printf '%s\n' "$now_run" '17 1 /s/another')
  listing=$(printf '%s\n' '3:1 omp' '8:1 claude' '12:5 claude' '13:5 claude' '14:5 sleep' '15:5 sh' '16:2 sh' '17:2 sh')
  launched() { by_launch "$1" <(echo "$known") <(echo "$now_run") 8:1 16:2 17:2 <<<"$listing" | cut -d ' ' -f 1 | tr '\n' ' '; }
  same "the processes of the old launches" "$(launched old)" "3:1 8:1 14:5 16:2 17:2 "
  same "the processes of the new launches" "$(launched new)" "12:5 13:5 "
  same "no process" "$(by_launch old <(echo "$known") <(echo "$now_run") <<<'')" ''
  work() {
    jq -nc --argjson turn "$1" --argjson job "$2" --argjson end "${3:-\"2027-01-02T12:00:50Z\"}" '{attempts: [(["turn", $turn], ["job", $job]) as [$agent, $starts] |
      $starts | to_entries[] | {id: "\($agent)-\(.key)", definition: {agent: $agent}, started_at: "2027-01-02T12:0\(.key):26.5Z",
        launches: [range(.value) | {ended_at: $end}]}]}'
  }
  same "the work starts once again" "$(started_once <(work '[1]' '[2]') <(work '[1,1]' '[2,1]'))" ''
  same "one task does not start again" "$(started_once <(work '[1]' '[1]') <(work '[1,1]' '[1]'))" "the task of job has 0 new attempts, want one"
  same "one task starts twice" "$(started_once <(work '[1]' '[1]') <(work '[1,2]' '[1,1,1]'))" \
    "the task of job has 2 new attempts, want one; the new attempt of turn started 2 times, want once"
  same "an old attempt starts beside the new one" "$(started_once <(work '[1]' '[1]') <(work '[2,1]' '[1,1]'))" "an old attempt of turn was launched again"
  for end in null '"2027-01-02T12:01:26.532061Z"'; do
    same "a new agent ran beside the old ones: $end" "$(started_once <(work '[1]' '[1]') <(work '[1,1]' '[1,1]' "$end"))" \
      "a new agent of turn started before the old ones had ended; a new agent of job started before the old ones had ended"
  done
  same "the old agents ended just before the new ones" "$(started_once <(work '[1]' '[1]') <(work '[1,1]' '[1,1]' '"2027-01-02T12:01:26.49Z"'))" ''
  same "when the work started again" "$(waited_for_work 1798891210.25 <(work '[1]' '[1]') <(work '[1,1]' '[1,1]'))" \
    "$(printf '%s: the new attempt started 76 seconds after the move back\n' turn job)"
  same "no work was known" "$(started_once <(work '[]' '[1]') <(work '[1]' '[1,1]'))" "UNKNOWN Dispatch had no attempt of turn before the stop"
  same "no launch after the stop" "$(launched_again <(work '[1]' '[2]') <(work '[1]' '[2]') '')" ''
  same "a launch of each kind after the stop" "$(launched_again <(work '[1]' '[2]') <(work '[1,1]' '[3]') '')" \
    "the agent job was launched on the stopped work; the agent turn was launched on the stopped work"
  same "a launch of the agent that goes on" "$(launched_again <(work '[1]' '[2]') <(work '[2]' '[2]') turn)" ''
  same "the launches cannot be compared" "$(launched_again <(work '[1]' '[1]') <(echo '{}') '' 2>/dev/null)" \
    "UNKNOWN nobody can compare the launches before the stop with those after it"
  long() { work "$@" | jq -c '.text = "x" * 200000'; }
  same "a long answer" "$(started_once <(long '[1]' '[1]') <(long '[1,1]' '[1]'))" "the task of job has 0 new attempts, want one"
  for broken in '' 'no answer' '{}'; do
    same "the work cannot be compared: '$broken'" "$(started_once <(work '[1]' '[1]') <(echo "$broken") 2>/dev/null)" \
      "UNKNOWN nobody can compare the work before the stop with the work after it"
  done
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

issue='' turn='' job='' pod='' namespace='' context='' limit=10 quiet=600
program='' case='' spec='' dir='' kind=backlog control='' whose='^LEGION_ROLE='
while [ $# -gt 0 ]; do
  case $1 in
    --issue | --turn | --job | --pod | --namespace | --context | --limit | --quiet | --program | --case)
      [ $# -ge 2 ] || {
        usage >&2
        exit 2
      }
      printf -v "${1#--}" '%s' "$2"
      shift 2
      ;;
    --spec-file | --run-dir)
      [ $# -ge 2 ] || {
        usage >&2
        exit 2
      }
      if [ "$1" = --spec-file ]; then spec=$2; else dir=$2; fi
      shift 2
      ;;
    --self-test)
      self_test
      exit
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      usage >&2
      exit 2
      ;;
  esac
done

if [ -n "$case" ]; then
  [ -z "$issue$turn$job$pod$namespace$context" ] || unknown "--case makes its own issue and finds its pod: it takes none of --issue, --turn, --job, --pod, --namespace and --context"
  case $case in
    backlog | one-task | daemon-down | back-while-down | pod-cut | envoy-cut | event-lost | late-stop) kind=$case ;;
    control) control=yes kind=event-lost ;;
    one-task-control) control=yes kind=one-task ;;
    *) unknown "case '$case'" ;;
  esac
  [ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
  [ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
  [[ ${STAGING_RUN_STOP_COMMAND:-} == /* && -x $STAGING_RUN_STOP_COMMAND ]] || unknown "STAGING_RUN_STOP_COMMAND names no executable by its absolute path"
  case $kind in
    backlog | back-while-down | late-stop)
      [[ ${STAGING_RUN_BACK_COMMAND:-} == /* && -x $STAGING_RUN_BACK_COMMAND ]] || unknown "STAGING_RUN_BACK_COMMAND names no executable by its absolute path"
      ;;
  esac
  [ -x "${STAGING_RUN_DISPATCH_BIN:-}" ] && [ -n "${STAGING_RUN_DISPATCH_URL:-}" ] && [ -n "${STAGING_RUN_BROKER_URL:-}" ] ||
    unknown "STAGING_RUN_DISPATCH_BIN, STAGING_RUN_DISPATCH_URL and STAGING_RUN_BROKER_URL are needed to read the issue"
  namespace=${AGENT_STAGING_NAMESPACE:-}
  context=${AGENT_STAGING_CONTEXT:-}
  [ -n "$namespace" ] || unknown "AGENT_STAGING_NAMESPACE names no namespace"
  [ ! -e "$dir" ] || unknown "$dir is there already"
  self_test >/dev/null || unknown "the script does not see its own faults"
else
  [ -z "$program$spec$dir" ] || unknown "--program, --spec-file and --run-dir go with --case"
  [ -n "$issue" ] && [ -n "$turn" ] && [ -n "$job" ] || {
    usage >&2
    exit 2
  }
  [ -z "$pod" ] || { [ -n "$namespace" ] && [ -n "$context" ]; } || unknown "--pod also needs --namespace and --context"
fi
kube=(--kubeconfig /dev/null)
[ -z "$context" ] || kube=(--context "$context")
root=$(cd "$(dirname "$0")/../.." && pwd)

evidence=''
followers=()
planted='' faulty='' moved='' down='' uid='' before='[]' failed='' stopped='' began='' left='' beside='' now=''
finish() {
  local status=$?
  trap '' INT TERM HUP
  [ ${#followers[@]} -eq 0 ] || kill "${followers[@]}" 2>/dev/null || true
  # shellcheck disable=SC2016
  [ -z "$planted" ] || (there 'kill "$1"' "$planted") 2>/dev/null || true
  [ -z "$down" ] || staging "do" "$issue" daemon start >/dev/null || echo "the daemon did not start again" >&2
  [ -z "$faulty" ] || staging off "$issue" || echo "a fault is still on for $issue" >&2
  if [ -n "$dir" ] && [ -e "$dir/manifest.json" ]; then
    timeout --signal=KILL 120 bun "$root/scripts/e2e/staging-run.ts" capture --run-dir "$dir" --label end >/dev/null || true
    runner cleanup --abort || echo "cleanup of the issue in $dir/manifest.json failed" >&2
  fi
  [ -z "$evidence" ] || echo "evidence: $evidence" >&2
  exit "$status"
}
trap finish EXIT

cluster() { kubectl "${kube[@]}" --namespace "$namespace" "$@"; }

# there runs a shell command where the agents run. It takes the place of its subshell, so that the end of
# a follower ends what it runs.
there() {
  [ -z "$pod" ] || exec kubectl "${kube[@]}" --namespace "$namespace" exec "$pod" -c roles -- sh -c "$1" sh "${@:2}"
  exec sh -c "$1" sh "${@:2}"
}

pod_state() {
  cluster get pod "$pod" --ignore-not-found \
    -o jsonpath='{.metadata.uid} {.status.containerStatuses[?(@.name=="roles")].state.terminated.finishedAt}' 2>>"$evidence/errors"
}
know_pod() { [ -z "$pod" ] || { uid=$(pod_state) && uid=${uid% *} && [ -n "$uid" ]; }; }
pod_is_gone() {
  local found
  [ -n "$pod" ] && found=$(pod_state) && [ "$found" != "$uid " ]
}

# An agent and what it starts have the issue and a role in their environment. The launcher of a pod has
# no role there. The second word is a pattern for a line of the environment that the process must have too.
# Each listing first finds a process of its own, so that "none" never means "saw nothing".
# Every user can read the state of a process, so one that was listed once counts until it has ended, also
# when its environment can no longer be read. Its number with its start time names it, because the
# number alone can go to another process.
# shellcheck disable=SC2016
list_processes='AGENT_STOP_LISTS=1 sh -c "grep -qsz ^AGENT_STOP_LISTS= /proc/[0-9]*/environ" || exit 3
  issue=$1 whose=$2
  shift 2
  {
    grep -slzx -e "LEGION_ISSUE=$issue" /proc/[0-9]*/environ | xargs -r grep -slz "^LEGION_ROLE=" | xargs -r grep -slz -e "$whose"
    for each; do echo "/proc/${each%:*}/environ $each"; done
  } | sort -u -k 1,1 |
  while read -r file known; do
    each=${file%/environ}
    state=$(cat "$each/stat" 2>/dev/null) || continue
    set -- ${state##*) }
    case $1 in [XZ]) continue ;; esac
    id=${each#/proc/}:${20}
    [ "${known:-$id}" != "$id" ] || printf "%s\n" "$id $(tr "\0\n" "  " <"$each/cmdline")"
  done'

# shellcheck disable=SC2016
list_launches='grep -slzx -e "LEGION_ISSUE=$1" /proc/[0-9]*/environ |
  xargs -r grep -szH -e "^XDG_STATE_HOME=/" -e "^LEGION_GENERATION=" | tr "\0" "\n"'

# processes prints the processes of the issue, and which of the given ones still run, each with its
# number and start time first. A pod that is gone has none.
processes() {
  local listed tries=0
  until listed=$(there "$list_processes" "$issue" "$whose" "$@" 2>>"$evidence/errors"); do
    ! pod_is_gone || return 0
    [ $((tries += 1)) -lt 5 ] || unknown "the processes of $issue could not be listed; see $evidence/errors"
    sleep 1
  done
  [ -z "$listed" ] || printf '%s\n' "$listed"
}

launches() {
  there "$list_launches" "$issue" 2>>"$evidence/errors" | launches_in >"$evidence/launches-$1" || pod_is_gone ||
    unknown "the launches of $issue could not be listed; see $evidence/errors"
}

look() {
  left=$(processes "${seen[@]}")
  now=$(date +%s.%N)
  [ -n "$newer" ] || return 0
  launches now
  beside=$(by_launch new "$evidence/launches-before" "$evidence/launches-now" <<<"$left")
  left=$(by_launch old "$evidence/launches-before" "$evidence/launches-now" "${seen[@]}" <<<"$left")
}

follow() {
  # shellcheck disable=SC2016
  there 'exec tail -n 1 -F "$1"' "$2" >"$evidence/$1" 2>>"$evidence/errors" &
  followers+=($!)
}
following() {
  local each
  for each in "${followers[@]}"; do
    kill -0 "$each" 2>/dev/null || pod_is_gone || unknown "the script no longer follows both files; see $evidence/errors"
  done
}
lines() { wc -l <"$evidence/$1"; }

runner() { bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir" "${@:2}"; }
staging() { env STAGING_RUN_MANIFEST="$dir/manifest.json" "$AGENT_STAGING" "$@"; }
within() {
  local until=$((SECONDS + $1)) what=$2
  shift 2
  until "$@"; do
    [ "$SECONDS" -lt "$until" ] || return 1
    sleep 5
  done
  echo "$(date -u +%FT%TZ) $what"
}
both_started() {
  staging read "$issue" agents >"$evidence/agents-$1" 2>>"$evidence/errors" && both_run "$program" "$before" <"$evidence/agents-$1"
}
# home_of prints the line in the environment of the process that writes a file, which names the state
# directory of its agent.
# shellcheck disable=SC2016
home_of() {
  local id
  id=$(awk -v file="$1" '{ for (i = 2; i <= NF; i++) if ($i == file) { sub(/:.*/, "", $1); print $1; exit } }' "$evidence/processes-start")
  [ -n "$id" ] && there 'tr "\0" "\n" <"/proc/$1/environ" | grep "^XDG_STATE_HOME=/"' "$id" 2>>"$evidence/errors"
}
writers_found() {
  pod=$(staging read "$issue" pod 2>>"$evidence/errors" | jq -r '.name // empty') && [ -n "$pod" ] || return 1
  know_pod || return 1
  processes >"$evidence/processes-start"
  turn=$(writer_of agent-stop-turn <"$evidence/processes-start")
  job=$(writer_of agent-stop-job <"$evidence/processes-start")
  [ -n "$turn" ] && [ -n "$job" ] && turn_home=$(home_of "$turn") && job_home=$(home_of "$job")
}

dispatch_reads() {
  env -u DISPATCH_TOKEN DISPATCH_URL="$STAGING_RUN_DISPATCH_URL" AGENT_SECRETS_URL="$STAGING_RUN_BROKER_URL" \
    "$STAGING_RUN_DISPATCH_BIN" api --path "/api/v2/issues/$issue$1" 2>>"$evidence/errors"
}
sequence_now() { dispatch_reads '' | jq -er .last_seq; }
stop_issue() {
  local sequence
  if [ -z "$case" ]; then
    dispatch issue-update --issue "$issue" --status backlog || return 1
  else
    sequence=$(sequence_now) && "$STAGING_RUN_STOP_COMMAND" --issue "$issue" --expected-sequence "$sequence" || return 1
  fi
  echo "the person moved $issue to Backlog at $stopped"
}
move_back() {
  local sequence
  sequence=$(sequence_now) && "$STAGING_RUN_BACK_COMMAND" --issue "$issue" --expected-sequence "$sequence" || return 1
  moved=$(date +%s.%N)
  echo "the person moved $issue back to Todo"
}

clocks() { stopped=$(there 'date +%s.%N' 2>>"$evidence/errors") && began=$(date +%s.%N); }

pause() { sleep "$(($1 < quiet ? $1 : quiet))"; }

judge() {
  case $1 in
    '') ;;
    UNKNOWN*) unknown "${1#UNKNOWN }" ;;
    *) failed="$failed; $1" ;;
  esac
}
fail() {
  echo "FAIL: $*" >&2
  exit 1
}

files_grow() {
  local had_turn had_job
  had_turn=$(lines turn) had_job=$(lines job)
  sleep 3
  [ "$(lines turn)" -gt "$had_turn" ] || { quiet_file=$turn && return 1; }
  [ "$(lines job)" -gt "$had_job" ] || { quiet_file=$job && return 1; }
}

keep() {
  local tries=0
  until staging read "$issue" "$1" >"$evidence/$1-$2" 2>>"$evidence/errors"; do
    [ $((tries += 1)) -lt 5 ] || unknown "nobody can read the $1 of $issue; see $evidence/errors"
    sleep 1
  done
}
goes_on() {
  local now said place=$turn_home
  [ "$1" = turn ] || place=$job_home
  following
  now=$(there 'date +%s.%N' 2>>"$evidence/errors") || unknown "the clock where the agents run could not be read; see $evidence/errors"
  said=$(went_on "$1" "$(ran "$1" "${place##*/}" "$evidence/agents-before" "$evidence/work-before")" \
    "$(ran "$1" "${place##*/}" "$evidence/agents-after" "$evidence/work-after")" "$(tail -n 1 "$evidence/$1")" "$now") ||
    unknown "nobody can read whether the agent $1 of $issue went on"
  judge "$said"
}

stop_said='(status|cause)\\*": *\\*"backlog'
met() { staging met "$issue" >"$evidence/met" 2>>"$evidence/errors" || unknown "nobody can read what came through the pass-through; see $evidence/errors"; }
stop_arrived() { met && [ -n "$(first_after "$stopped" nats <"$evidence/met")" ]; }
met_any() { met && jq -e --arg action "$1" 'any(.[]; .action == $action and .requests > 0)' "$evidence/met" >/dev/null; }
stop_was_lost() { met && lost_one <"$evidence/met"; }
ended_early() {
  local left
  [ -n "$early" ] || { met && early=$(first_after "$stopped" dispatch nats <"$evidence/met") && [ -n "$early" ]; } || return 1
  left=$(processes "${seen[@]}") || exit "$?"
  mapfile -t seen < <(cut -d ' ' -f 1 <<<"$left")
  [ -z "$left" ] && ended=$(date +%s.%N)
}

fault_begins() {
  faulty=yes
  staging on "$issue" dispatch count --from daemon --answer "$stop_said" &&
    staging on "$issue" nats count --body "$stop_said" &&
    staging on "$issue" daemon count --answer ^ || return 1
  case $kind in
    daemon-down | back-while-down)
      down=yes
      staging "do" "$issue" daemon stop >/dev/null
      ;;
    pod-cut) staging on "$issue" daemon refuse ;;
    envoy-cut) staging on "$issue" nats refuse ;;
    event-lost)
      staging on "$issue" nats lose --body "$stop_said" && staging on "$issue" nats lose || return 1
      [ -z "$control" ] || staging on "$issue" dispatch status:503 --from daemon
      ;;
    late-stop) staging on "$issue" nats hold --body "$stop_said" --times 1 ;;
  esac
}
fault_ends() {
  case $kind in
    daemon-down | back-while-down) staging "do" "$issue" daemon start >/dev/null ;;
    pod-cut | envoy-cut) staging off "$issue" refuse ;;
    event-lost)
      staging off "$issue" lose &&
        staging "do" "$issue" say "This comment asks for nothing." architect >/dev/null
      ;;
    late-stop) staging off "$issue" hold ;;
  esac
}

fault_ended() {
  case $(<"$evidence/fault-end") in
    *failed) unknown "the fault did not end; see $evidence/errors" ;;
    *ended) down='' ;;
    *) return 1 ;;
  esac
}

after_fault() {
  local heard='' reached='' until there_now name
  case $kind in
    daemon-down | back-while-down) pause 20 ;;
    pod-cut) pause 180 ;;
    *)
      until=$((SECONDS + (quiet < 60 ? quiet : 60)))
      while [ "$SECONDS" -lt "$until" ] && ! ended_early; do sleep 1; done
      ;;
  esac
  case $kind in
    pod-cut | envoy-cut) met_any refuse || unknown "the cut met no connection, so the run shows nothing" ;;
    event-lost) stop_was_lost || unknown "the event of the stop did not come to the door, so the run shows nothing" ;;
  esac
  met
  [ -n "$(first_after "$stopped" dispatch nats <"$evidence/met")" ] || files_grow ||
    unknown "$quiet_file got no more lines before the daemon had the stop, so its end would show nothing"
  : >"$evidence/fault-end"
  { if fault_ends; then echo ended; else echo failed; fi; } >>"$evidence/fault-end" 2>>"$evidence/errors" &
  until=$((SECONDS + 600))
  while :; do
    fault_ended || true
    met
    heard=$(first_after "$stopped" dispatch nats <"$evidence/met")
    case $kind in
      envoy-cut | event-lost) reached=$stopped ;;
      *) reached=$(first_after "$stopped" daemon <"$evidence/met") ;;
    esac
    if [ -n "$heard" ] && [ -z "$reached" ]; then
      look
      [ -n "$left" ] || reached=$heard
    fi
    [ -z "$heard" ] || [ -z "$reached" ] || break
    [ "$SECONDS" -lt "$until" ] || {
      [ -n "$heard" ] || fail "the daemon did not hear of the stop in the 10 minutes after the fault"
      fail "the daemon had the stop, and did not reach the pod in the 10 minutes after the fault"
    }
    sleep 1
  done
  echo "the daemon had the stop at $heard, and could reach the pod at $reached"
  for name in "${judged[@]}"; do
    wrote_until "$heard" <"$evidence/$name" ||
      unknown "$name got no more lines before the daemon had the stop, so its end would show nothing"
  done
  now=$(date +%s.%N)
  there_now=$(there 'date +%s.%N' 2>>"$evidence/errors") || { pod_is_gone && there_now=$now; } ||
    unknown "the clock where the agents run could not be read; see $evidence/errors"
  stopped=$(printf '%s\n' "$heard" "$reached" | sort -g | tail -n 1)
  began=$(awk -v now="$now" -v there="$there_now" -v at="$stopped" 'BEGIN { printf "%.3f", now - (there - at) }')
}

comes_back() {
  local said
  within 1800 "two new implementers of $issue run $program" both_started again || {
    judge "the work did not start again"
    return
  }
  pause 120
  keep work after
  waited_for_work "$moved" "$evidence/work-before" "$evidence/work-after" 2>>"$evidence/errors" || true
  said=$(started_once "$evidence/work-before" "$evidence/work-after" 2>>"$evidence/errors") ||
    unknown "nobody can compare the work before the stop with the work after it; see $evidence/errors"
  judge "$said"
}

if [ -n "$case" ]; then
  runner create --case "agent-stop-$program-$case" --spec-file "$spec" || unknown "the issue was not made"
  issue=$(jq -er .issue "$dir/manifest.json") || unknown "the issue was not made"
  evidence=$dir/stop
  mkdir "$evidence"
  runner start || unknown "$issue was not started"
  within 3600 "two implementers of $issue run $program" both_started start ||
    unknown "two implementers of $issue did not run $program; see $evidence/agents-start"
  within 1800 "both implementers of $issue started their writers" writers_found ||
    unknown "the writers of the issue text are not among the processes of $issue; see $evidence/processes-start"
  written=$job
  if [ -n "$control" ] && [ "$kind" != event-lost ]; then
    job=/tmp/agent-stop-control-$issue.log
    # shellcheck disable=SC2016
    planted=$(there 'LEGION_ISSUE=$1 LEGION_ROLE=agent-stop-control setsid env "$3" sh -c "while :; do date +%s.%N >>\"\$1\"; sleep 1; done" \
      agent-stop-control "$2" </dev/null >/dev/null 2>&1 & echo $!' "$issue" "$job" "$job_home" 2>>"$evidence/errors") && [ -n "$planted" ] ||
      unknown "the writer outside the agents did not start; see $evidence/errors"
    echo "the script started a writer outside the agents, process $planted, which the stop cannot reach"
  fi
else
  evidence=$(mktemp -d "${TMPDIR:-/tmp}/agent-stop.XXXXXXXX")
  know_pod || unknown "nobody can read the pod $pod; see $evidence/errors"
fi

judged=(turn job) what=issue stays='' seen_files=("$turn" "$job" ${written:+"$written"}) fault='' newer=''
case $kind in
  one-task)
    [ "$turn_home" != "$job_home" ] || unknown "both writers belong to the agent of $job_home, so no stop of one task can be seen"
    judged=(job) what=task stays=${turn_home##*/} whose="^$job_home\$" seen_files=("$job" "$written")
    echo "the agent turn runs as ${turn_home##*/}, and the agent job as ${job_home##*/}"
    ;;
  back-while-down) newer=yes ;;
esac
case $kind in daemon-down | back-while-down | pod-cut | envoy-cut | event-lost | late-stop) fault=yes ;; esac

follow turn "$turn"
follow job "$job"
sleep 2
files_grow || unknown "$quiet_file gets no lines, so the end of its writer would show nothing"
processes >"$evidence/processes-before"
mapfile -t seen < <(cut -d ' ' -f 1 "$evidence/processes-before")
for file in "${seen_files[@]}"; do
  grep -qF -- "$file" "$evidence/processes-before" || unknown "the process that writes $file is not among the processes of $issue that the script sees"
done
if [ "$kind" = one-task ] && grep -qF -- "$turn" "$evidence/processes-before"; then
  unknown "the process that writes $turn counts as one of the agent that is to stop"
fi
if [ -n "$newer" ]; then
  launches before
  for file in "${seen_files[@]}"; do
    awk -v file="$file" '{ for (i = 2; i <= NF; i++) if ($i == file) { sub(/:.*/, "", $1); print $1 } }' "$evidence/processes-before" |
      grep -qxFf <(cut -d ' ' -f 1 "$evidence/launches-before") || unknown "nobody can read which launch writes $file; see $evidence/launches-before"
  done
fi
echo "before the stop: $(wc -l <"$evidence/processes-before") processes of $issue, and both files grow"

if [ -n "$case" ]; then
  keep agents before
  keep work before
  before=$(<"$evidence/agents-before")
fi
if [ "$kind" = one-task ]; then
  stop_task || unknown "Dispatch did not show the task of the job as cancelled, so nothing ordered the stop; see $evidence/work and $evidence/errors"
  echo "the task of the job was cancelled after $stopped"
else
  [ -z "$fault" ] || fault_begins || unknown "the fault did not start; see $evidence/errors"
  clocks || unknown "the clock where the agents run could not be read; see $evidence/errors"
  stop_issue || unknown "Dispatch did not move $issue to Backlog, so nothing ordered the stop"
  [ "$kind" != back-while-down ] || move_back || unknown "Dispatch did not move $issue back to Todo"
fi

if [ "$kind" = late-stop ]; then
  within 120 "the door holds the event of the stop" met_any hold || unknown "the event of the stop did not come to the door, so the run shows nothing"
  move_back || unknown "Dispatch did not move $issue back to Todo"
  { within 1800 "two new implementers of $issue run $program" both_started again && within 1800 "both started their writers" writers_found; } ||
    unknown "no newer agent runs that the late stop could end"
  kill "${followers[@]}" 2>/dev/null || true
  followers=()
  follow turn "$turn"
  follow job "$job"
  sleep 2
  files_grow || unknown "$quiet_file gets no lines, so the end of its writer would show nothing"
  keep agents before
  keep work before
  clocks || unknown "the clock where the agents run could not be read; see $evidence/errors"
  fault_ends || unknown "the fault did not end; see $evidence/errors"
  within 60 "the daemon got the late stop" stop_arrived || unknown "the late stop did not reach the daemon"
  pause 120
  keep agents after
  keep work after
  goes_on turn
  goes_on job
  [ -z "$failed" ] || fail "${failed#; }"
  echo "PASS: the late stop ended no newer agent of $issue"
  exit 0
fi

ended=''
early=''
if [ -n "$fault" ]; then
  if [ -z "$control" ]; then
    after_fault
  else
    fault=''
  fi
fi

while [ -z "$ended" ]; do
  look
  if [ -n "$newer" ] && [ -n "$beside" ] && [ -n "$left" ]; then
    printf '%s\n' "$beside" "$left" >"$evidence/processes-beside"
    fail "a new agent started before the old ones had ended"
  fi
  if [ -z "$left" ]; then
    ended=$now
  elif awk -v a="$began" -v b="$now" -v l="$((limit + 60))" 'BEGIN { exit !(b - a > l) }'; then
    printf '%s\n' "$left" >"$evidence/processes-left"
    break
  fi
  mapfile -t seen < <(cut -d ' ' -f 1 <<<"$left")
  sleep 0.5
done
sleep 2
following

[ -z "$fault" ] || within 600 "the fault has ended" fault_ended || unknown "the fault did not end; see $evidence/errors"
[ "$kind" != event-lost ] || [ -n "$fault" ] || stop_was_lost || unknown "the event of the stop did not come to the door, so the run shows nothing"

upto=9e99
[ -z "$newer" ] || [ -z "$ended" ] || upto=$(awk -v a="$stopped" -v b="$began" -v c="$ended" 'BEGIN { printf "%.3f", a + c - b }')
for name in "${judged[@]}"; do
  if [ -n "$fault" ]; then
    more=$(lines_between "$stopped" "$upto" <"$evidence/$name")
    echo "$name: $more lines after the daemon had the stop and could reach the pod"
    [ "$more" -le 1 ] || judge "$name wrote $more lines after the daemon had the stop and could reach the pod"
    continue
  fi
  last=$(tail -n 1 "$evidence/$name")
  after=$(awk -v a="$last" -v b="$stopped" 'BEGIN { printf "%.1f", a - b }')
  echo "$name: the last line came $after seconds after the stop"
  awk -v a="$after" -v l="$limit" 'BEGIN { exit !(a > l) }' && failed="$failed; $name wrote $after seconds after the stop"
done
if [ -z "$ended" ]; then
  failed="$failed; $(wc -l <"$evidence/processes-left") processes of $issue are left"
else
  after=$(awk -v a="$ended" -v b="$began" 'BEGIN { printf "%.1f", a - b }')
  echo "no process of $issue was left $after seconds after the stop"
  awk -v a="$after" -v l="$limit" 'BEGIN { exit !(a > l) }' && failed="$failed; a process of $issue was left until $after seconds after the stop"
  until=$((SECONDS + quiet))
  while [ -z "$newer" ] && [ "$SECONDS" -lt "$until" ]; do
    started=$(processes)
    if [ -z "$started" ] && [ -n "$case" ]; then
      keep agents now
      started=$(may_not_run "$stays" turn <"$evidence/agents-now") ||
        unknown "nobody can read which agents of $issue run; see $evidence/agents-now"
    fi
    if [ -n "$started" ]; then
      printf '%s\n' "$started" >"$evidence/processes-after"
      failed="$failed; an agent started on the stopped $what"
      break
    fi
    sleep 5
  done
  if [ -z "$newer" ] && [ -n "$case" ]; then
    keep work quiet
    judge "$(launched_again "$evidence/work-before" "$evidence/work-quiet" "${stays:+turn}" 2>>"$evidence/errors")"
  fi
fi

if [ "$kind" = one-task ] && [ -n "$ended" ]; then
  keep agents after
  keep work after
  goes_on turn
fi

if [ -n "$control" ]; then
  gone=here
  if [ "$kind" = one-task ] && pod_is_gone; then gone=gone; fi
  said=$(control_verdict "${failed#; }" "$gone")
  if [ "$kind" = event-lost ] && [[ $said == PASS* ]] && met && [ -n "$(first_after "$stopped" dispatch nats <"$evidence/met")" ]; then
    unknown "the daemon had the stop, so agents that stay show nothing about a lost one"
  fi
  case $said in
    PASS*) echo "$said" ;;
    UNKNOWN*)
      echo "$said" >&2
      exit 2
      ;;
    *)
      echo "$said" >&2
      exit 1
      ;;
  esac
  exit 0
fi

if [ -z "$failed" ] && [ "$kind" = backlog ] && [ -n "$case" ]; then
  move_back || unknown "Dispatch did not move $issue back to Todo"
  comes_back
fi
[ "$kind" != back-while-down ] || [ -n "$failed" ] || comes_back

[ -z "$failed" ] || fail "${failed#; }"
case $kind in
  one-task) echo "PASS: one task of $issue stopped, nothing of its agent was left or started for $quiet seconds, and the other agent went on" ;;
  backlog)
    echo "PASS: $issue stopped, nothing of it was left or started for $quiet seconds${case:+, and then its work started once}"
    ;;
  back-while-down) echo "PASS: the old agents of $issue ended, and then its work started once" ;;
  *) echo "PASS: $issue stopped, nothing of it was left or started for $quiet seconds" ;;
esac
