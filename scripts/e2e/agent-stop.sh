#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-target.sh
. "$root/scripts/e2e/lib/agent-target.sh"

usage() {
  cat <<'EOF'
agent-stop.sh: a person stops an issue, and its agents and their background work end (INFRA-8609)

  bash scripts/e2e/agent-stop.sh --issue <key> --turn <file> --job <file>
      [--pod <name> --namespace <name> --context <name>] [--limit <seconds>] [--quiet <seconds>]
  bash scripts/e2e/agent-stop.sh --program <name> --case backlog|control|one-task|one-task-control
      --spec-file <file> --run-dir <dir>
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
implementers start the two writers themselves, and AGENT_STAGING reads the issue. STAGING_RUN_STOP_COMMAND
moves it to Backlog. In the case one-task a comment asks the architect to cancel the task of the
background job: that agent ends with its job, no agent starts on the task, and the other agent goes on.
In the cases control and one-task-control the script starts a third writer in the pod, outside the
agents, where the stop cannot reach it, and the case holds only when the check fails on that writer.
The guide is scripts/e2e/docs/agent-stop.md.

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
  jq -e --arg program "$1" '[.[] | select(.role == "implementer" and .program == $program)] | length >= 2' >/dev/null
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
    [$agents[0][] | select(.agent == $place) | {generation, pids, conversation: $sessions[-1]}]'
}

# went_on prints what shows that an agent did not go on, from what ran before and after, the time of the
# last line of its file, and the time now.
went_on() {
  jq -nr --arg agent "$1" --argjson was "$2" --argjson is "$3" --argjson last "$4" --argjson now "$5" '
    if $was == [] then "UNKNOWN nobody saw the agent \($agent) before the stop"
    elif any($was[]; .conversation == null) then "UNKNOWN Dispatch had no conversation of the agent \($agent) before the stop"
    elif $is == [] then "the agent \($agent) ended too"
    elif $is != $was then "the agent \($agent) was started again"
    elif $now - $last > 60 then "the agent \($agent) wrote nothing in the last \($now - $last | floor) seconds"
    else empty end'
}

# may_not_run prints the agents that may not run after the stop: each one, or, where the agent in the given
# place goes on, each other implementer.
may_not_run() {
  jq -c --arg place "$1" '.[] | select($place == "" or (.role == "implementer" and .agent != $place))'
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
    echo "PASS: the check failed on the writer that the stop could not reach: $1"
  elif [ "$2" = gone ]; then
    echo "UNKNOWN: the pod ended with the stop, so the writer outside the agents could not write on"
  else
    echo "FAIL: the check did not fail on the writer that the stop could not reach${1:+: $1}"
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
    "PASS: the check failed on the writer that the stop could not reach: job wrote 41.2 seconds after the stop; $left"
  same "only the turn wrote on" "$(control_verdict "turn wrote 12.0 seconds after the stop; $left" here)" \
    "FAIL: the check did not fail on the writer that the stop could not reach: turn wrote 12.0 seconds after the stop; $left"
  same "the check passed" "$(control_verdict '' here)" "FAIL: the check did not fail on the writer that the stop could not reach"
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
  same "the other agent has a new conversation" "$(went_on turn "$was" "$(one 1 '"c"')" 100.5 101.5)" "the agent turn was started again"
  same "the other agent writes no more" "$(went_on turn "$was" "$was" 100.5 190.7)" "the agent turn wrote nothing in the last 90 seconds"
  local stands="{$attempts,\"tasks\":[{\"key\":\"k2\",\"cancelled\":false}]}" gone="{$attempts,\"tasks\":[{\"key\":\"k2\",\"cancelled\":true}]}"
  local agents='[{"role":"architect","agent":"architect","generation":1,"pids":[3]},{"role":"implementer","agent":"place-1","generation":1,"pids":[8]},{"role":"implementer","agent":"place-2","generation":1,"pids":[9]}]'
  local launches='{"attempts":[{"definition":{"agent":"job"},"launches":[{"session":"a"}]},{"definition":{"agent":"turn"},"launches":[{"session":"z"},{"session":"b"},{}]}]}'
  same "an agent in a place" "$(ran turn place-1 <(echo "$agents") <(echo "$launches"))" "$was"
  same "an agent in no place" "$(ran turn turn <(echo "$agents") <(echo "$launches"))" '[]'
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
    backlog | one-task) kind=$case ;;
    control | one-task-control)
      control=yes
      [ "$case" = control ] || kind=${case%-control}
      ;;
    *) unknown "case '$case'" ;;
  esac
  [ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
  [ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
  can_stop || unknown "STAGING_RUN_STOP_COMMAND names no executable by its absolute path"
  on_copy || [ -n "${STAGING_RUN_BROKER_URL:-}" ] || unknown "STAGING_RUN_BROKER_URL is needed to read the issue"
  [ -x "${STAGING_RUN_DISPATCH_BIN:-}" ] && [ -n "${STAGING_RUN_DISPATCH_URL:-}" ] ||
    unknown "STAGING_RUN_DISPATCH_BIN and STAGING_RUN_DISPATCH_URL are needed to read the issue"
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
cluster_of "$context"

evidence=''
followers=()
planted=''
finish() {
  local status=$?
  trap '' INT TERM HUP
  [ ${#followers[@]} -eq 0 ] || kill "${followers[@]}" 2>/dev/null || true
  # shellcheck disable=SC2016
  [ -z "$planted" ] || (there 'kill "$1"' "$planted") 2>/dev/null || true
  if [ -n "$dir" ] && [ -e "$dir/manifest.json" ]; then
    timeout --signal=KILL 120 bun "$root/scripts/e2e/staging-run.ts" capture --run-dir "$dir" --label end >/dev/null || true
    runner cleanup --abort || echo "cleanup of the issue in $dir/manifest.json failed" >&2
  fi
  [ -z "$evidence" ] || echo "evidence: $evidence" >&2
  exit "$status"
}
trap finish EXIT

cluster() { kubectl "${reach[@]}" --namespace "$namespace" "$@"; }

# there runs a shell command where the agents run. It takes the place of its subshell, so that the end of
# a follower ends what it runs.
there() {
  [ -z "$pod" ] || exec kubectl "${reach[@]}" --namespace "$namespace" exec "$pod" -c roles -- sh -c "$1" sh "${@:2}"
  exec sh -c "$1" sh "${@:2}"
}

pod_is_gone() {
  local found
  [ -n "$pod" ] && found=$(cluster get pod "$pod" --ignore-not-found -o name 2>>"$evidence/errors") && [ -z "$found" ]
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

# processes prints the processes of the issue, and which of the given ones still run, each with its
# number and start time first. A pod that is gone has none.
processes() {
  local listed
  if listed=$(there "$list_processes" "$issue" "$whose" "$@" 2>>"$evidence/errors"); then
    [ -z "$listed" ] || printf '%s\n' "$listed"
  elif ! pod_is_gone; then
    unknown "the processes of $issue could not be listed; see $evidence/errors"
  fi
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
  staging read "$issue" agents >"$evidence/agents-start" 2>>"$evidence/errors" && both_run "$program" <"$evidence/agents-start"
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
  processes >"$evidence/processes-start"
  turn=$(writer_of agent-stop-turn <"$evidence/processes-start")
  job=$(writer_of agent-stop-job <"$evidence/processes-start")
  [ -n "$turn" ] && [ -n "$job" ] && turn_home=$(home_of "$turn") && job_home=$(home_of "$job")
}

dispatch_reads() {
  env -u DISPATCH_TOKEN DISPATCH_URL="$STAGING_RUN_DISPATCH_URL" AGENT_SECRETS_URL="$STAGING_RUN_BROKER_URL" \
    "$STAGING_RUN_DISPATCH_BIN" api --path "/api/v2/issues/$issue$1" 2>>"$evidence/errors"
}
stop_issue() {
  if [ -z "$case" ]; then
    dispatch issue-update --issue "$issue" --status backlog
    return
  fi
<<<<<<< d7d2e97f787bf3c8d3c3c126726a505ffcf18b11
  stop_as_person "$issue" 2>>"$evidence/errors"
=======
  local sequence
  sequence=$(dispatch_reads '' | jq -er .last_seq) || return 1
  "$STAGING_RUN_STOP_COMMAND" --issue "$issue" --expected-sequence "$sequence"
>>>>>>> e2ed8950a55027e2190efbce57dbd8954b8161c9
}

clocks() { stopped=$(there 'date +%s.%N' 2>>"$evidence/errors") && began=$(date +%s.%N); }

keep() { staging read "$issue" "$1" >"$evidence/$1-$2" 2>>"$evidence/errors" || unknown "nobody can read the $1 of $issue; see $evidence/errors"; }

if [ -n "$case" ]; then
  runner create --case "agent-stop-$program-$case" --spec-file "$spec" || unknown "the issue was not made"
  issue=$(jq -er .issue "$dir/manifest.json") || unknown "the issue was not made"
  evidence=$dir/stop
  mkdir "$evidence"
  runner start || unknown "$issue was not started"
  within 3600 "two implementers of $issue run $program" both_started ||
    unknown "two implementers of $issue did not run $program; see $evidence/agents-start"
  within 1800 "both implementers of $issue started their writers" writers_found ||
    unknown "the writers of the issue text are not among the processes of $issue; see $evidence/processes-start"
  written=$job
  if [ -n "$control" ]; then
    job=/tmp/agent-stop-control-$issue.log
    # shellcheck disable=SC2016
    planted=$(there 'LEGION_ISSUE=$1 LEGION_ROLE=agent-stop-control setsid env "$3" sh -c "while :; do date +%s.%N >>\"\$1\"; sleep 1; done" \
      agent-stop-control "$2" </dev/null >/dev/null 2>&1 & echo $!' "$issue" "$job" "$job_home" 2>>"$evidence/errors") && [ -n "$planted" ] ||
      unknown "the writer outside the agents did not start; see $evidence/errors"
    echo "the script started a writer outside the agents, process $planted, which the stop cannot reach"
  fi
else
  evidence=$(mktemp -d "${TMPDIR:-/tmp}/agent-stop.XXXXXXXX")
fi

judged=(turn job) stays='' seen_files=("$turn" "$job" ${written:+"$written"})
if [ "$kind" = one-task ]; then
  [ "$turn_home" != "$job_home" ] || unknown "both writers belong to the agent of $job_home, so no stop of one task can be seen"
  judged=(job) stays=${turn_home##*/} whose="^$job_home\$" seen_files=("$job" "$written")
  echo "the agent turn runs as ${turn_home##*/}, and the agent job as ${job_home##*/}"
fi

follow turn "$turn"
follow job "$job"
sleep 2
before_turn=$(lines turn) before_job=$(lines job)
sleep 3
[ "$(lines turn)" -gt "$before_turn" ] || unknown "$turn gets no lines, so the end of the agent in its turn would show nothing"
[ "$(lines job)" -gt "$before_job" ] || unknown "$job gets no lines, so the end of the background job would show nothing"
processes >"$evidence/processes-before"
mapfile -t seen < <(cut -d ' ' -f 1 "$evidence/processes-before")
for file in "${seen_files[@]}"; do
  grep -qF -- "$file" "$evidence/processes-before" || unknown "the process that writes $file is not among the processes of $issue that the script sees"
done
if [ "$kind" = one-task ] && grep -qF -- "$turn" "$evidence/processes-before"; then
  unknown "the process that writes $turn counts as one of the agent that is to stop"
fi
echo "before the stop: $(wc -l <"$evidence/processes-before") processes of $issue, and both files grow"

if [ "$kind" = one-task ]; then
  keep agents before
  keep work before
  stop_task || unknown "Dispatch did not show the task of the job as cancelled, so nothing ordered the stop; see $evidence/work and $evidence/errors"
  echo "the task of the job was cancelled after $stopped"
else
  clocks || unknown "the clock where the agents run could not be read; see $evidence/errors"
  stop_issue || unknown "Dispatch did not move $issue to Backlog, so nothing ordered the stop"
  echo "the person moved $issue to Backlog at $stopped"
fi

ended=''
while [ -z "$ended" ]; do
  left=$(processes "${seen[@]}")
  now=$(date +%s.%N)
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

failed=''
for name in "${judged[@]}"; do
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
  while [ "$SECONDS" -lt "$until" ]; do
    started=$(processes)
    if [ -z "$started" ] && [ -n "$case" ]; then
      { running=$(staging read "$issue" agents 2>>"$evidence/errors") && started=$(may_not_run "$stays" <<<"$running"); } ||
        unknown "nobody can read which agents of $issue run; see $evidence/errors"
    fi
    if [ -n "$started" ]; then
      printf '%s\n' "$started" >"$evidence/processes-after"
      failed="$failed; an agent started on the stopped issue"
      break
    fi
    sleep 5
  done
fi

if [ "$kind" = one-task ] && [ -n "$ended" ]; then
  following
  keep agents after
  keep work after
  now=$(there 'date +%s.%N' 2>>"$evidence/errors") || unknown "the clock where the agents run could not be read; see $evidence/errors"
  other=$(went_on turn "$(ran turn "$stays" "$evidence/agents-before" "$evidence/work-before")" \
    "$(ran turn "$stays" "$evidence/agents-after" "$evidence/work-after")" "$(tail -n 1 "$evidence/turn")" "$now") ||
    unknown "nobody can read whether the other agent of $issue went on"
  case $other in
    '') ;;
    UNKNOWN*) unknown "${other#UNKNOWN }" ;;
    *) failed="$failed; $other" ;;
  esac
fi

if [ -n "$control" ]; then
  gone=here
  if pod_is_gone; then gone=gone; fi
  said=$(control_verdict "${failed#; }" "$gone")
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

[ -z "$failed" ] || {
  echo "FAIL: ${failed#; }" >&2
  exit 1
}
if [ "$kind" = one-task ]; then
  echo "PASS: one task of $issue stopped, nothing of its agent was left or started for $quiet seconds, and the other agent went on"
else
  echo "PASS: $issue stopped, and nothing of it was left or started for $quiet seconds"
fi
