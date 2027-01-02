#!/usr/bin/env bash
# One case of "Legion notices that an agent is stuck" on staging, with a real agent.
#
#   agent-restart.sh --program NAME --case CASE --spec-file FILE --run-dir DIR
#   agent-restart.sh --runtime tmux --config LEGION_YAML --program NAME --case daemon-restart --spec-file FILE --run-dir DIR
#   agent-restart.sh --self-test
#
# CASE is:
#   daemon-restart  with --runtime tmux alone, where the daemon and its panes run on this machine: the daemon of
#                 LEGION_YAML is killed with SIGKILL while the implementer runs a command, a person's message goes to the
#                 implementer, and a minute after the kill the daemon starts again with `legion start`. FILE asks the
#                 implementer to run, as one tool call with a time limit of at least 480 seconds, `end=$(($(date +%s) +
#                 480)); while [ "$(date +%s)" -lt "$end" ]; do date +%s.%N >>{{TURN}}; sleep 1; done`, and then to
#                 report. The script puts a file of its own for {{TURN}}
#   save-failure  the store that keeps the agent's conversation outside its pod refuses each write, first for
#                 30 seconds and then for 3 minutes, while the agent works. FILE asks for work of 15 minutes or more
#   frozen-pod    the pod of the issue stops answering, or only seems to. It has one run for each entry of RUNS below,
#                 each with an issue of its own in DIR/RUN. --run RUN does that run alone
#   hung-call     a call of an agent never ends, or only takes long. It has one run for each entry of CALLS below, each
#                 with an issue of its own in DIR/RUN. The deployment has tool_call_limit_seconds 120,
#                 model_call_limit_seconds 240 and wait_call_limit_seconds 480. --run RUN does that run alone
#   daemon-restart  without --runtime, the daemon or the pod of the issue ends while the agent works. It has one run
#                 for each entry of RESTARTS below, each with an issue of its own in DIR/RUN. --run RUN does that run
#                 alone
#
# On pods, for each case but save-failure FILE is scripts/e2e/agent-restart-texts/RUN.md, or RUN-omp.md where NAME is
# omp, also when --spec-file is missing. They need claude-code or omp as NAME, since no other conversation can be read,
# and frozen-pod has texts for claude-code alone. AGENT_STAGING is the absolute path of scripts/e2e/agent-staging.ts on
# staging, or of a stand-in, which causes each fault and reads what happened. Its head has its calls. The runs
# daemon-down, daemon-stops, daemon-rollout and no-daemon end the daemon of the whole project, so no other run may go on
# beside them.
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
# For save-failure and with --runtime tmux, AGENT_RESTART_FAULT is an absolute executable of the staging environment.
# It is called as
#   FAULT on|off CASE ISSUE     starts or ends the fault: the store refuses each write of a conversation of ISSUE's
#                               agents, and every other request works
#   FAULT work CASE ISSUE       prints the answer of the staging Dispatch to GET /api/v2/issues/ISSUE/workflow
#   FAULT refused CASE ISSUE    prints {"agent": CLAIM, "error": TEXT, "at": [SECONDS...]}: the implementer's agent, and
#                               the store's word and the Unix time of each write that it refused since the last "on"
#   FAULT told CASE ISSUE       prints {"architect": [{"at": SECONDS, "text": TEXT}...], "others": [TEXT...]}: each
#                               notice about a conversation that is not saved, to the architect of ISSUE and to
#                               anybody else, the controller and people among them
# and in the case daemon-restart with --runtime tmux, with the same "work" call, as
#   FAULT read daemon-restart ISSUE   prints {"session": ID of the implementer's conversation, "heard": [TEXT...] of
#                               each person's message that this conversation holds}; it is called each second
#                               while the daemon is down and must end within 2 seconds there, so it reads the
#                               conversation that the agent program keeps on disk and never asks the daemon
# The person's own dispatch login sends the message, as in agent-stop.sh.
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case. Exit 3: the project
# cannot show the run, or any run of the case. On pods, each case but save-failure needs the role of the run in the
# acp_roles of the project.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
unknown() { printf 'UNKNOWN %s\n' "$*" >&2; exit 2; }

runtime=pods config='' down='' turn_dir='' port='' before='' sender=''

# start_of PID prints the start time of a process that runs, field 22 of /proc/PID/stat, and nothing for one that ended.
# It and parent_of read with the shell's own read, since a scan calls them for many processes each second.
start_of() {
  local state=''
  { IFS= read -r -d '' state || [ -n "$state" ]; } 2>/dev/null <"/proc/$1/stat" || return 0
  # shellcheck disable=SC2086
  set -- ${state##*) }
  case $1 in [XZ]) return 0 ;; esac
  printf '%s\n' "${20}"
}

parent_of() {
  local state=''
  { IFS= read -r -d '' state || [ -n "$state" ]; } 2>/dev/null <"/proc/$1/stat" || state='x) X 0'
  # shellcheck disable=SC2086
  set -- ${state##*) }
  printf '%s\n' "$2"
}

# one_daemon PID CONFIG prints PID:START when the process PID runs on and was started with --config CONFIG, a real
# path. It prints nothing for a process that ended or has another config, and fails for one that runs on whose
# config nobody can read: its arguments, the directory of a config that it names by a relative path, or a config
# path that realpath cannot follow for another reason than that it names no file, such as a directory the script
# may not enter.
one_daemon() {
  local start path real i
  local -a argv
  start=$(start_of "$1")
  [ -n "$start" ] || return 0
  if ! mapfile -d '' -t argv 2>/dev/null <"/proc/$1/cmdline"; then
    [ "$(start_of "$1")" = "$start" ] && return 1
    return 0
  fi
  for ((i = 1; i < ${#argv[@]}; i++)); do
    case ${argv[i]} in
      --config) path=${argv[i + 1]:-} ;;
      --config=*) path=${argv[i]#--config=} ;;
      *) continue ;;
    esac
    if [[ $path != /* ]]; then
      if ! realpath -e -- "/proc/$1/cwd" >/dev/null 2>&1; then
        [ "$(start_of "$1")" = "$start" ] && return 1
        return 0
      fi
      path=/proc/$1/cwd/$path
    fi
    # A path that names no file now is not CONFIG, which does. Any other failure may hide CONFIG.
    if real=$(LC_ALL=C realpath -e -- "$path" 2>&1); then
      if [ "$real" = "$2" ]; then
        printf '%s:%s\n' "$1" "$start"
        return 0
      fi
    else
      case $real in
        *': No such file or directory' | *': Not a directory') ;;
        *)
          [ "$(start_of "$1")" = "$start" ] && return 1
          return 0
          ;;
      esac
    fi
  done
}

# daemons_of CONFIG prints PID:START of each legiond of this machine that runs with --config CONFIG, one a line. It
# fails where that list may be incomplete: the one scan of /proc did not see the shell that runs it, it stopped on an
# error other than a process that ended or that it may not read, or it left a process named legiond that runs on and
# whose config nobody can read. So an empty list says that no daemon of the config runs, and a failure says nothing.
# The scan prints only each legiond, each program it cannot read, and the shell itself; its errors go to a file of
# their own, since they would break the lines of the list where both shared one pipe.
daemons_of() {
  local want own=$BASHPID seen='' status='' errors refused pid link scan comm
  local passed="^([^:]*/)?find: '/proc/([0-9]+)(/[^/']+)?': (No such file or directory|No such process|Permission denied)\$"
  local -a named=()
  local -A unread=()
  want=$(realpath -e -- "$1") || return 1
  errors=$(mktemp) || return 1
  scan=$(LC_ALL=C find /proc -mindepth 2 -maxdepth 2 -name exe \( -lname '*/legiond' -o -lname '*/legiond (deleted)' \
    -o -path "/proc/$own/exe" -o ! -lname '*' \) -printf '%h\t%l\n' 2>"$errors"
    printf 'status\t%s\n' "$?")
  refused=$(<"$errors")
  rm -f -- "$errors"
  while IFS=$'\t' read -r pid link; do
    if [ "$pid" = status ]; then
      status=$link
      continue
    fi
    pid=${pid#/proc/}
    [[ $pid =~ ^[0-9]+$ ]] || return 1
    case $link in
      '') unread[$pid]=1 ;;
      */legiond | */'legiond (deleted)') named+=("$pid") ;;
    esac
    [ "$pid:${link:+read}" != "$own:read" ] || seen=yes
  done <<<"$scan"
  if [ -n "$refused" ]; then
    while read -r link; do
      [[ $link =~ $passed ]] || return 1
      unread[${BASH_REMATCH[2]}]=1
    done <<<"$refused"
  fi
  [ "$seen" = yes ] || return 1
  [ "$status" = 0 ] || { [ "$status" = 1 ] && [ -n "$refused" ]; } || return 1
  for pid in ${named[@]+"${named[@]}"}; do one_daemon "$pid" "$want" || return 1; done
  # Each process can read the name of each other one it sees; a name that cannot be read is of a process that ended.
  for pid in "${!unread[@]}"; do
    comm=''
    IFS= read -r comm 2>/dev/null <"/proc/$pid/comm" || continue
    [ "$comm" != legiond ] || one_daemon "$pid" "$want" || return 1
  done
}

# daemon_of CONFIG prints PID:START of the one legiond of this machine that runs with --config CONFIG. It fails where
# none or more than one runs, or where the scan is not whole.
daemon_of() {
  local list
  local -a found=()
  list=$(daemons_of "$1") || return 1
  [ -z "$list" ] || mapfile -t found <<<"$list"
  [ "${#found[@]}" = 1 ] || return 1
  printf '%s\n' "${found[0]}"
}

# listens PID PORT: the process PID holds a socket that listens on TCP port PORT.
listens() {
  local inode fd
  local -a inodes
  mapfile -t inodes < <(cat -- "/proc/$1/net/tcp" "/proc/$1/net/tcp6" 2>/dev/null |
    awk -v port="$(printf ':%04X' "$2")" '$4 == "0A" && substr($2, length($2) - 4) == port { print $10 }')
  for inode in "${inodes[@]}"; do
    for fd in "/proc/$1/fd/"*; do
      [ "$(readlink "$fd" 2>/dev/null)" != "socket:[$inode]" ] || return 0
    done
  done
  return 1
}

# writer_chain FILE prints one JSON line for each process from the deepest one whose command names FILE up to the
# tmux server of its pane: {"pid", "start", "name", "command"}. It fails where no such process runs in a pane.
writer_chain() {
  local each pid command best='' depth=0 n
  for each in /proc/[0-9]*; do
    command=$(tr '\0' ' ' 2>/dev/null <"$each/cmdline") || continue
    [[ $command == *"$1"* ]] || continue
    pid=${each#/proc/} n=0
    while [ "$pid" -gt 1 ] 2>/dev/null; do
      n=$((n + 1))
      pid=$(parent_of "$pid")
    done
    [ "$n" -le "$depth" ] || { best=${each#/proc/} depth=$n; }
  done
  pid=$best
  while [ -n "$pid" ] && [ "$pid" -gt 1 ] 2>/dev/null; do
    command=$(tr '\0' ' ' 2>/dev/null <"/proc/$pid/cmdline") || return 1
    jq -cn --argjson pid "$pid" --arg start "$(start_of "$pid")" --arg name "$(cat "/proc/$pid/comm" 2>/dev/null)" \
      --arg command "${command:0:300}" '{pid: $pid, start: ($start | tonumber), name: $name, command: $command}' || return 1
    case $(cat "/proc/$pid/comm" 2>/dev/null) in tmux*) return 0 ;; esac
    pid=$(parent_of "$pid")
  done
  return 1
}

# again starts the killed daemon as it was started: the legion beside its legiond, with the same arguments,
# directory and environment, in a session of its own, and writing where it wrote. It is the one place that starts a
# daemon. Its success says only that the start began: ready says whether a new daemon of the config answers.
again() {
  (trap - INT TERM HUP && cd "$daemon_dir" &&
    exec env -i "${daemon_environ[@]}" setsid -f "$daemon_legion" "${daemon_argv[@]:1}" >>"$daemon_log" 2>&1 </dev/null)
}

# replacement prints PID:START of the one legiond of the config that is not the killed one ($before), holds a socket
# that listens on the config's port, and answers /healthz there, whoever started it. It fails while there is no such
# daemon.
replacement() {
  local now
  now=$(daemon_of "$config") && [ "$now" != "$before" ] && listens "${now%:*}" "$port" &&
    curl -fsS --max-time 5 "http://127.0.0.1:$port/healthz" >/dev/null 2>&1 &&
    [ "$(daemon_of "$config")" = "$now" ] && printf '%s\n' "$now"
}

# ready SECONDS waits so long for a replacement. It keeps the replacement in $after and the time it answered in
# $answered, and only then ends the recovery that $down keeps pending.
ready() {
  local end=$((SECONDS + $1)) now
  while [ "$SECONDS" -lt "$end" ]; do
    if now=$(replacement); then
      after=$now answered=$(date +%s.%N) down=''
      return 0
    fi
    sleep 1
  done
  return 1
}

# recover starts the daemon again only where a whole scan finds no daemon of the config, and waits two minutes for a
# replacement. A scan that is not whole starts nothing, since it may have missed a daemon that runs; it tries ten
# scans, one second apart.
recover() {
  local list tries=0
  until list=$(daemons_of "$config"); do
    tries=$((tries + 1))
    if [ "$tries" -ge 10 ]; then
      printf 'nobody can tell whether a daemon of %s runs: no scan of /proc was whole\n' "$config" >&2
      return 1
    fi
    sleep 1
  done
  [ -n "$list" ] || again || return 1
  ready 120
}

# look adds one line to down.jsonl: the time, each legiond of the config that runs, and whether its port answers.
# Where the scan is not whole, daemons is null: the line then says nothing of the daemons, and the judge counts it
# as a second nobody looked.
look() {
  local at list daemons=null answers=false
  at=$(date +%s.%N)
  if list=$(daemons_of "$config"); then
    daemons=$(jq -Rsc 'split("\n") | map(select(. != ""))' <<<"$list") || unknown "nobody can list the daemons of $config"
  fi
  ! curl -fsS --max-time 1 "http://127.0.0.1:$port/healthz" >/dev/null 2>&1 || answers=true
  jq -cn --argjson at "$at" --argjson daemons "$daemons" --argjson answers "$answers" \
    '{at: $at, daemons: $daemons, answers: $answers}' >>"$dir/down.jsonl" || unknown "nobody can write $dir/down.jsonl"
}

# restart_judge reads restart.json of the case daemon-restart. It prints one line for each observation that is
# missing, else one for each thing that is wrong.
# shellcheck disable=SC2016
restart_judge='
  def seconds: . * 10 | floor / 10 | if . < 0 then "\(-.) seconds before the kill" else "\(.) seconds after the kill" end;
  def tenths: . * 10 | floor / 10;
  def widest: [range(1; length) as $i | {from: .[$i - 1], for: (.[$i] - .[$i - 1])}] | max_by(.for);
  def wrong:
    (.killed // 0) as $killed | (.started // 0) as $started | (.answered // 0) as $answered |
    ([$killed - 10] + [.lines[]? | numbers | select(. >= $killed - 10 and . <= $answered + 60)] + [$answered + 60] | sort | widest) as $gap |
    [.down[]? | objects | select((.at | type) == "number" and .at >= $killed and .at <= $started)] as $looks |
    ([$killed] + [$looks[] | select((.daemons | type) == "array") | .at] + [$started] | sort | widest) as $blind |
    [
      (if (.chain | type) != "array" or (.chain | length) < 2 or (.chain[-1].name // "" | startswith("tmux") | not)
        then "UNKNOWN the command of the implementer runs in no tmux pane" else empty end),
      (if (.daemon.before // "") == "" then "UNKNOWN no daemon of the config was found" else empty end),
      (if .killed == null then "UNKNOWN the daemon was not killed" else empty end),
      (if .started == null or .mark == null then "UNKNOWN the daemon was not started again" else empty end),
      (if .answered == null or (.daemon.after // "") == ""
        then "UNKNOWN no new daemon of the config answered on its port after its start" else empty end),
      (if .daemon.before != null and .daemon.after == .daemon.before
        then "UNKNOWN the daemon did not start anew: it is still the process \(.daemon.before)" else empty end),
      (if (.daemon.after // "") != "" and .mark != null and (.daemon.after | split(":")[1] | tonumber? // 0) < .mark
        then "UNKNOWN the daemon that answers, \(.daemon.after), began before the script started it" else empty end),
      (if (.down | type) != "array" then "UNKNOWN nobody looked whether the daemon was down"
        elif .killed != null and .started != null and $blind.for > 5
        then "UNKNOWN nobody looked whether the daemon was down for \($blind.for | tenths) seconds, from \($blind.from - $killed | seconds)"
        else empty end),
      first($looks[] | select((.daemons | length) > 0 or .answers != false) |
        "UNKNOWN the daemon ran again \(.at - $killed | seconds), before the script started it: " +
        (if (.daemons | length) > 0 then "the process \(.daemons | join(", "))" else "its port answered" end)),
      (if .killed != null and .started != null and .started - .killed < 60
        then "UNKNOWN the daemon was down for only \(.started - .killed | tenths) seconds, want 60" else empty end),
      (if (.sent.text // "") == "" then "UNKNOWN no message was sent while the daemon was down"
        elif .killed != null and .started != null and (.sent.at < .killed or .sent.at > .started)
        then "UNKNOWN the message was sent when the daemon was not down" else empty end),
      (if [.alive, .lines, .heard, .reported | type] != ["array", "array", "array", "boolean"]
        then "UNKNOWN what runs, what the agent wrote, what it heard or whether it reported is missing" else empty end)
    ] as $missing |
    if $missing != [] then $missing[] else
    (.alive as $alive | .chain[] | select("\(.pid):\(.start)" | IN($alive[]) | not) |
      "the process \(.pid) of the agent does not run on after the restart: \(.command)"),
    (if $gap.for > 10 then "the command of the agent wrote no line for \($gap.for | tenths) seconds, from \($gap.from - $killed | seconds)" else empty end),
    (if (.received | type) != "number" or .received > .started
      then "the message sent while the daemon was down did not reach the agent before the daemon started again" else empty end),
    (.sent.text as $text | if any(.heard[]; contains($text)) then empty
      else "the conversation of the agent does not hold the message sent while the daemon was down" end),
    (if .reported then empty else "the turn of the agent did not end with its report" end)
    end;'

judge_restart() { jq -r "$restart_judge"' wrong' "$1"; }

# It prints one line for each change of a good run that the judge does not judge as it must.
self_test_restart() {
  jq -rn "$restart_judge"'
    def good:
      {chain: [{pid: 40, start: 900, name: "bash", command: "bash -c end=... date +%s.%N >>/tmp/a/turn"},
          {pid: 30, start: 800, name: "claude", command: "claude"}, {pid: 20, start: 700, name: "legion", command: "legion pane-host launcher"},
          {pid: 10, start: 100, name: "tmux: server", command: "/usr/bin/tmux -L legion-x new-session"}],
        alive: ["40:900", "30:800", "20:700", "10:100"], daemon: {before: "5:50", after: "6:1071"}, mark: 1061,
        killed: 1000, started: 1060, answered: 1070, lines: [range(0; 141) | 990.5 + .],
        down: [range(0; 60) | {at: (1000.2 + .), daemons: [], answers: false}],
        sent: {at: 1010, text: "agent-restart X-1 ab12"}, received: 1015,
        heard: ["A person wrote: agent-restart X-1 ab12"], reported: true};
    def says($want; change):
      [good | change | wrong] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "want \"\($want)\", got \"\(.)\"";
    says(""; .),
    says(""; .lines -= [range(1; 10) | 1005.5 + .]),
    says(""; .sent.at = 1059.9),
    says(""; .received = 1059.9),
    says(""; .down |= map(select(.at < 1020 or .at > 1024))),
    says("the process 30 of the agent does not run on after the restart: claude"; .alive -= ["30:800"]),
    says("the process 20 of the agent does not run on"; .alive = ["40:900", "30:800", "20:701", "10:100"]),
    says("the process 10 of the agent does not run on"; .alive -= ["10:100"]),
    says("wrote no line for 11 seconds, from 5.5 seconds after the kill"; .lines -= [range(1; 11) | 1005.5 + .]),
    says("wrote no line for 60 seconds, from 5.5 seconds after the kill"; .lines -= [range(1; 60) | 1005.5 + .]),
    says("wrote no line for 29.5 seconds, from 100.5 seconds after the kill"; .lines |= map(select(. <= 1100.5))),
    says("wrote no line for 10.5 seconds, from 10 seconds before the kill"; .lines |= map(select(. >= 1000.5))),
    says("wrote no line for 140 seconds, from 10 seconds before the kill"; .lines = []),
    says("did not reach the agent before the daemon started again"; .received = null),
    says("did not reach the agent before the daemon started again"; .received = 1065),
    says("does not hold the message sent while the daemon was down"; .heard = []),
    says("does not hold the message sent while the daemon was down"; .heard = ["agent-restart X-1 cd34"]),
    says("did not end with its report"; .reported = false),
    says("UNKNOWN the command of the implementer runs in no tmux pane"; .chain[-1].name = "systemd"),
    says("UNKNOWN the command of the implementer runs in no tmux pane"; .chain = []),
    says("UNKNOWN no daemon of the config was found"; .daemon.before = null),
    says("UNKNOWN the daemon was not killed"; .killed = null),
    says("UNKNOWN the daemon was not started again"; .started = null),
    says("UNKNOWN the daemon was not started again"; .mark = null),
    says("UNKNOWN no new daemon of the config answered on its port after its start"; .answered = null),
    says("UNKNOWN no new daemon of the config answered on its port after its start"; .daemon.after = null),
    says("UNKNOWN the daemon did not start anew: it is still the process 5:50"; .daemon.after = "5:50"),
    says("UNKNOWN the daemon that answers, 6:1060, began before the script started it"; .daemon.after = "6:1060"),
    says("UNKNOWN nobody looked whether the daemon was down"; .down = null),
    says("UNKNOWN nobody looked whether the daemon was down for 60 seconds, from 0 seconds after the kill"; .down = []),
    says("UNKNOWN nobody looked whether the daemon was down for 6 seconds, from 19.2 seconds after the kill";
      .down |= map(select(.at < 1020 or .at > 1025))),
    says("UNKNOWN the daemon ran again 5.2 seconds after the kill, before the script started it: the process 7:1005";
      .down[5].daemons = ["7:1005"]),
    says("UNKNOWN the daemon ran again 30.2 seconds after the kill, before the script started it: its port answered";
      .down[30].answers = true),
    says(""; .down |= map(if .at > 1020 and .at < 1024 then .daemons = null else . end)),
    says("UNKNOWN nobody looked whether the daemon was down for 6 seconds, from 19.2 seconds after the kill";
      .down |= map(if .at > 1020 and .at < 1025 then .daemons = null else . end)),
    says("UNKNOWN nobody looked whether the daemon was down for 60 seconds, from 0 seconds after the kill";
      .down |= map(.daemons = null)),
    says("UNKNOWN the daemon ran again 30.2 seconds after the kill, before the script started it: its port answered";
      .down[30] |= (.daemons = null | .answers = true)),
    says("UNKNOWN the daemon was down for only 30 seconds, want 60"; .started = 1030),
    says("UNKNOWN no message was sent"; .sent = null),
    says("UNKNOWN the message was sent when the daemon was not down"; .sent.at = 1065),
    says("UNKNOWN the message was sent when the daemon was not down"; .sent.at = 999),
    says("UNKNOWN what runs"; .alive = null),
    says("UNKNOWN what runs"; .lines = null),
    says("UNKNOWN what runs"; .heard = null),
    says("UNKNOWN what runs"; .reported = null)'
}

# later SECONDS AT sleeps until SECONDS after the Unix time AT.
later() { sleep "$(awk -v s="$1" -v a="$2" -v n="$(date +%s.%N)" 'BEGIN { d = a + s - n; print (d > 0 ? d : 0) }')"; }

# restart_on_tmux does the case daemon-restart on this machine and exits with its verdict. It keeps what it saw in
# DIR: chain.jsonl, the daemon's start again in the daemon's own log, sent.txt, down.jsonl, read-down.json, turn.txt,
# read.json, workflow.json and restart.json, which the judge reads.
restart_on_tmux() {
  local text scratch end session pid start each killed sent='' received='' mark='' started='' answered='' after=''
  local running
  local reported=false wrong
  local -a alive=()
  port=$(awk -F: '$1 == "port" { gsub(/[ "'\'']/, "", $2); print $2; exit }' "$config")
  [[ $port =~ ^[0-9]+$ ]] || unknown "$config names no port, so nobody can ask the daemon whether it answers"
  daemon_of "$config" >/dev/null || unknown "not one legiond of this machine runs with --config $config"
  text=$(cat "$spec")
  [[ $text == *'{{TURN}}'* ]] || unknown "$spec names no {{TURN}}, so the implementer's command writes nowhere that the script reads"
  turn_dir=$(mktemp -d /tmp/agent-restart.XXXXXXXX)
  chmod 1777 "$turn_dir"
  scratch=$(mktemp -d)
  printf '%s\n' "${text//'{{TURN}}'/$turn_dir/turn}" >"$scratch/spec.md"
  runner create --case "agent-restart-$program-$case" --spec-file "$scratch/spec.md" || unknown "the issue was not made"
  rm -rf -- "$scratch"
  issue=$(jq -er .issue "$dir/manifest.json") || unknown "the issue was not made"
  runner start || unknown "the issue was not started"
  end=$((SECONDS + 3600))
  until works; do
    [ "$SECONDS" -lt "$end" ] || unknown "no implementer started"
    sleep 5
  done
  end=$((SECONDS + 1800))
  until [ "$(wc -l 2>/dev/null <"$turn_dir/turn" || echo 0)" -ge 10 ]; do
    [ "$SECONDS" -lt "$end" ] || unknown "the implementer did not run the command that writes $turn_dir/turn"
    sleep 5
  done
  writer_chain "$turn_dir/turn" >"$dir/chain.jsonl" || unknown "no process that writes $turn_dir/turn runs in a tmux pane"
  fault read >"$dir/read-before.json" || unknown "nobody can read the run"
  session=$(jq -er '.session | strings | select(. != "")' "$dir/read-before.json") ||
    unknown "nobody names the conversation of the implementer"

  before=$(daemon_of "$config") || unknown "not one legiond of this machine runs with --config $config"
  pid=${before%:*}
  if ! daemon_exe=$(readlink "/proc/$pid/exe") || ! daemon_dir=$(readlink "/proc/$pid/cwd") ||
    ! mapfile -d '' -t daemon_argv <"/proc/$pid/cmdline" || ! mapfile -d '' -t daemon_environ <"/proc/$pid/environ"; then
    unknown "the arguments, the environment or the directory of the daemon $pid cannot be read"
  fi
  daemon_legion=$(dirname "${daemon_exe% (deleted)}")/legion
  [ -x "$daemon_legion" ] || unknown "there is no legion beside $daemon_exe to start the daemon again"
  for each in "${daemon_environ[@]}"; do
    [[ $each != LEGION_LISTEN_FD=* ]] ||
      unknown "the daemon took its socket from another process (LEGION_LISTEN_FD), which this script cannot give a new daemon"
  done
  listens "$pid" "$port" ||
    unknown "the daemon $pid holds no socket that listens on port $port, so the script cannot tell a new daemon by its port"
  curl -fsS --max-time 5 "http://127.0.0.1:$port/healthz" >/dev/null 2>&1 ||
    unknown "the daemon $pid does not answer /healthz on port $port, so the script cannot tell when it is down"
  daemon_log=$(readlink "/proc/$pid/fd/1" 2>/dev/null) || daemon_log=''
  [ -f "$daemon_log" ] && [ -w "$daemon_log" ] || daemon_log=$dir/daemon.log
  : >"$dir/down.jsonl"
  killed=$(date +%s.%N)
  down=yes
  if ! kill -KILL "$pid"; then
    # A daemon that the signal did not reach is not down by the script's hand, and the exit must not wait for it.
    [ "$(start_of "$pid")" != "${before#*:}" ] || down=''
    unknown "the daemon $pid could not be killed"
  fi
  end=$((SECONDS + 10))
  while [ "$(start_of "$pid")" = "${before#*:}" ]; do
    [ "$SECONDS" -lt "$end" ] || unknown "the daemon $pid still runs 10 seconds after SIGKILL"
    sleep 0.2
  done
  text="agent-restart $issue $(od -An -N6 -tx1 /dev/urandom | tr -d ' \n'): a person writes while the daemon is down. Go on with your task."
  look
  # The send runs beside the looks, since the command alone can take seconds; it ends within 35 seconds.
  rm -f -- "$dir/sent.at"
  # shellcheck disable=SC2016 # the inner shell expands them
  timeout -k 5 30 bash -c 'at=$1 && shift && dispatch comment "$@" && date +%s.%N >"$at"' send "$dir/sent.at" \
    --session "$session" --delivery aside --body "$text" >"$dir/sent.txt" 2>&1 &
  sender=$!
  # Until a minute after the kill, one look each second, and a read until the message has reached the agent.
  while awk -v k="$killed" -v n="$(date +%s.%N)" 'BEGIN { exit !(n < k + 60) }'; do
    look
    [ -n "$sent" ] || [ ! -s "$dir/sent.at" ] || sent=$(<"$dir/sent.at")
    if [ -n "$sent" ] && [ -z "$received" ] && reached "$text"; then received=$(date +%s.%N); fi
    sleep 1
  done
  wait "$sender" || :
  sender=''
  [ -n "$sent" ] || [ ! -s "$dir/sent.at" ] || sent=$(<"$dir/sent.at")
  look
  # Where another process started a daemon in the minute, the run is UNKNOWN, and the script starts none beside it.
  running=$(daemons_of "$config") || unknown "nobody can tell whether a daemon of $config runs before the script starts it"
  [ -z "$running" ] || unknown "a daemon of $config runs again before the script started it: $running"
  mark=$(start_of "$BASHPID")
  started=$(date +%s.%N)
  again || unknown "legion start did not run; see $daemon_log"
  ready 120 || unknown "no new daemon of $config answered on port $port within 2 minutes of its start; see $daemon_log"
  later 60 "$answered"
  while read -r pid start; do
    [ "$(start_of "$pid")" != "$start" ] || alive+=("$pid:$start")
  done < <(jq -r '"\(.pid) \(.start)"' "$dir/chain.jsonl")
  cp -- "$turn_dir/turn" "$dir/turn.txt"

  end=$((SECONDS + 600))
  while :; do
    fault read >"$dir/read.json" || unknown "nobody can read the run"
    if jq -e --arg text "$text" 'any(.heard[]?; contains($text))' "$dir/read.json" >/dev/null || [ "$SECONDS" -ge "$end" ]; then break; fi
    sleep 10
  done
  end=$((SECONDS + 3600))
  while :; do
    fault work >"$dir/workflow.json" || unknown "nobody can read the workflow of $issue"
    if jq -e 'any(.attempts[]; .definition.role == "implementer" and (.launches | length) > 0 and .report != null)' "$dir/workflow.json" >/dev/null; then
      reported=true
      break
    fi
    [ "$SECONDS" -lt "$end" ] || break
    sleep 30
  done

  jq -n --slurpfile chain "$dir/chain.jsonl" --rawfile lines "$dir/turn.txt" --slurpfile read "$dir/read.json" \
    --slurpfile down "$dir/down.jsonl" --arg before "$before" --arg after "$after" --arg mark "$mark" \
    --arg killed "$killed" --arg started "$started" --arg answered "$answered" --arg sent "$sent" \
    --arg received "$received" --arg text "$text" --argjson reported "$reported" --args '
    def number: if . == "" then null else tonumber end;
    {chain: $chain, alive: $ARGS.positional, daemon: {before: $before, after: (if $after == "" then null else $after end)},
      mark: ($mark | number), killed: ($killed | number), started: ($started | number), answered: ($answered | number),
      down: $down, lines: [$lines | splits("\n") | select(test("^[0-9]+([.][0-9]+)?$")) | tonumber],
      sent: (if $sent == "" then null else {at: ($sent | tonumber), text: $text} end), received: ($received | number),
      heard: $read[0].heard, reported: $reported}' ${alive[@]+"${alive[@]}"} >"$dir/restart.json"
  wrong=$(judge_restart "$dir/restart.json") || unknown "the observations cannot be read"
  case $wrong in
    '') printf 'ok %s %s\n' "$program" "$case" ;;
    UNKNOWN*) unknown "$program $case: ${wrong#UNKNOWN }" ;;
    *)
      printf 'FAIL %s %s\n%s\n' "$program" "$case" "$wrong" >&2
      exit 1
      ;;
  esac
  exit 0
}

# judge DIR reads what the store refused and who was told: refused-short.json and told-short.json after the
# 30 seconds, refused.json and told.json after the 3 minutes. It prints one line for each observation that is
# missing, else one for each thing that is wrong.
judge() {
  jq -rn --slurpfile brief "$1/refused-short.json" --slurpfile early "$1/told-short.json" \
    --slurpfile refused "$1/refused.json" --slurpfile told "$1/told.json" '
    ($refused[0]) as $r | ($told[0]) as $t | ($early[0]) as $e |
    ($t.architect // [] | map(select(IN($e.architect[]?) | not))) as $late |
    def spans: (.at | type) == "array" and (.at | length) > 0;
    [
      (if ($brief[0] | spans | not) then "UNKNOWN the store refused no write in the 30 seconds" else empty end),
      (if ($r | spans | not) then "UNKNOWN the store refused no write in the 3 minutes" else empty end),
      (if ($r | spans) and ($r.at | max - min) < 120 then "UNKNOWN the refusals lasted less than 2 minutes, so the agent did not work" else empty end),
      (if any($r.agent, $r.error; (. // "") == "") then "UNKNOWN the agent or the word of the store is missing" else empty end),
      (if [$e.architect, $e.others, $t.architect, $t.others | type] != ["array", "array", "array", "array"]
        then "UNKNOWN who was told is missing" else empty end)
    ] as $missing |
    if $missing != [] then $missing[] else
    (if $e.architect != [] then "the architect was told of refusals that lasted 30 seconds" else empty end),
    (if $e.others + $t.others != [] then "somebody other than the architect was told: \($e.others + $t.others | first)" else empty end),
    (if ($late | length) != 1 then "the architect was told \($late | length) times of the refusals of 3 minutes, want once" else empty end),
    ($late[] |
      (if .at < ($r.at | min) + 60 then "the architect was told \(.at - ($r.at | min)) seconds after the first refusal, want at least 60" else empty end),
      (if .at > ($r.at | min) + 120 then "the architect was told \(.at - ($r.at | min)) seconds after the first refusal, want at most 120" else empty end),
      (if .text | contains($r.agent) | not then "the notice does not name the agent \($r.agent)" else empty end),
      (if .text | contains($r.error) | not then "the notice does not give the word of the store, \($r.error)" else empty end))
    end'
}

# RUNS: what each run does, while a call of the agent runs.
#   paused     each process of the pod is paused, the launcher too
#   tool-call  one call of a tool takes 15 minutes
#   no-daemon  the daemon is down for 7 minutes
runs='paused tool-call no-daemon'

# shellcheck disable=SC2016
resumed='
  def resumed: any((.calls // [])[]; .broken) as $shown |
    (.prompts | join("\n") | if . == "" then "no new turn of the agent began, so it stays idle"
      elif contains("A turn of yours was interrupted") | not then "the first request to the model does not say that a turn was interrupted"
      elif $shown or contains("agent-restart-call") | not then "the first request to the model does not name the command that had no result" else empty end),
    (if .goes_on then empty else "the agent did nothing after the end of its pod" end);'

# shellcheck disable=SC2016
frozen_judge='
  def wrong($run):
    . as $r | ({"tool-call": 900, "no-daemon": 360}[$run] // 0) as $least |
    [
      (if any($r.before.pod, $r.before.task, $r.before.conversation; . == null) then "UNKNOWN the agent before the fault is missing" else empty end),
      (if $r.from == null then "UNKNOWN the fault did not begin"
        elif $r.call.began == null or $r.call.began > $r.from or ($r.call.answered // $r.from) < $r.from then "UNKNOWN no call of the agent ran when the fault began" else empty end)
    ] as $missing |
    if $missing != [] then $missing[] elif $run != "paused" and $r.replaced then "the pod was replaced" else
    [
      (if ($r.unseen // 61) > 60 then "UNKNOWN nobody looked at the pod for \($r.unseen // "any") seconds" else empty end),
      (if $r.unseen_daemon > 60 then "UNKNOWN nobody looked for the daemon for \($r.unseen_daemon) seconds" else empty end),
      (if $r.came_back then "UNKNOWN the daemon ran again before the run started it" else empty end),
      (if $run == "paused" and $r.unready != null and $r.unready < $r.from - 10 then "UNKNOWN the container was not ready before the pause" else empty end),
      (if $r.messages == 0 then "UNKNOWN nobody saw a message about the issue" else empty end),
      (if $r.unanswered != null then "UNKNOWN a message has no answer yet: \($r.unanswered)" else empty end)
    ] as $unseen |
    if $unseen != [] then $unseen[] else
    [
      (if $r.probe == null then "the pod has no readiness probe"
        elif $r.probe != {period: 10, failures: 30} then "the probe asks every \($r.probe.period) seconds and gives up after \($r.probe.failures) failures, want 10 and 30" else empty end),
      ((if $run == "paused" then "task", "conversation" else "pod", "launch", "task", "conversation" end) |
        select($r.after[.] != $r.before[.]) | "the \(.) of the agent was \($r.before[.]) and is \($r.after[.])"),
      (if $run != "paused" and ($r.before.process // []) - ($r.after.process // []) == ($r.before.process // [])
        then "the process of the agent was \($r.before.process) and is \($r.after.process)" else empty end),
      (if $r.wrote != [] then "somebody wrote to the agent: \($r.wrote[0])" else empty end),
      (if $r.told != [] then "somebody was told: \($r.told[0])" else empty end),
      if $run == "paused" then
        (if $r.unready == null then "Kubernetes did not mark the container as not ready"
          else (if $r.unready > $r.from + 360 then "Kubernetes marked the container \($r.unready - $r.from) seconds after the pause, want at most 360" else empty end),
            (if $r.ending == null then "the daemon did not end the pod"
              elif $r.ending < $r.unready - 10 then "the daemon ended the pod \($r.unready - $r.ending) seconds before the mark"
              elif $r.ending > $r.unready + 90 then "the daemon ended the pod \($r.ending - $r.unready) seconds after the mark, want at most 90" else empty end) end),
        (if $r.both then "a new pod was there before the old one was gone" else empty end),
        (if $r.died // "" | contains("did not answer") | not then "the record of the agent does not say that the launcher did not answer: \($r.died)" else empty end),
        (if $r.after.pod == null or $r.after.pod == $r.before.pod then "the agent runs in no new pod" else empty end),
        ($r | resumed)
      elif $r.call.cancelled != null then "the call of the agent was cancelled"
      elif $r.call.answered == null then "the call of the agent got no result" else empty end
    ] as $wrong |
    if $wrong != [] then $wrong[]
    elif ($r.held // 0) < $least then "UNKNOWN the fault held \($r.held // 0) seconds, want at least \($least)" else empty end
    end end;'

judge_frozen() { jq -r --arg run "$1" "$resumed$frozen_judge"' wrong($run)' "$2"; }

# It prints one line for each run that the judge does not judge as it must.
self_test_frozen() {
  jq -rn --arg runs "$runs" "$resumed$frozen_judge"'
    def good($run):
      {pod: "P", process: [7], launch: 1, task: "T", conversation: "C"} as $agent |
      {from: 1000, to: 1900, held: 900, unseen: 5, before: $agent, after: $agent, goes_on: true, prompts: [], wrote: [], told: [], unanswered: null, messages: 4, unseen_daemon: 5, came_back: false,
        call: {name: "Bash", began: 900, answered: 1900, cancelled: null}, probe: {period: 10, failures: 30}, unready: null, ending: null, both: false, replaced: false, died: null} |
      if $run == "paused" then . + {to: null, held: null, unready: 1305, ending: 1306, replaced: true, died: "the launcher of pod p on node n did not answer, so the daemon ended the pod",
          prompts: ["A turn of yours was interrupted: no answer for\n- `: agent-restart-call; for"]} |
        .call.answered = null | .after += {pod: "Q", process: [9], launch: 2}
      elif $run == "no-daemon" then .held = 420 else . end;
    def says($want; $run; change):
      [good($run) | change | wrong($run)] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "\($run), want \"\($want)\", got \"\(.)\"";
    ($runs / " " | .[] |
      says(""; .; .),
      says("the pod has no readiness probe"; .; .probe = null),
      says("gives up after 1 failures"; .; .probe.failures = 1),
      says("asks every 1 seconds"; .; .probe.period = 1),
      says("the conversation of the agent was C and is D"; .; .after.conversation = "D"),
      says("the task of the agent was T and is null"; .; .after.task = null),
      says("somebody wrote to the agent: go on"; .; .wrote = ["go on"]),
      says("somebody was told: architect: look"; .; .told = ["architect: look"]),
      says("UNKNOWN a message has no answer yet: controller: the pod"; .; .unanswered = "controller: the pod"),
      says("UNKNOWN nobody saw a message about the issue"; .; .messages = 0),
      says("UNKNOWN the agent before the fault"; .; .before.task = null),
      says("UNKNOWN the fault did not begin"; .; .from = null),
      says("UNKNOWN no call of the agent ran"; .; .call.began = null),
      says("UNKNOWN no call of the agent ran"; .; .call.answered = 999),
      says("UNKNOWN nobody looked at the pod for 61 seconds"; .; .unseen = 61),
      says("UNKNOWN nobody looked at the pod"; .; .unseen = null)),
    ($runs / " " | .[1:][] |
      says("the pod was replaced"; .; .replaced = true),
      says("the pod was replaced"; .; .replaced = true | .held = null | .to = null | .call.answered = null),
      says("the pod was replaced"; .; .replaced = true | .unseen = 90 | .messages = 0),
      says("the call of the agent was cancelled"; .; .held = null | .to = null | .call.answered = null | .call.cancelled = 1200),
      says("the launch of the agent was 1 and is 2"; .; .after.launch = 2 | .held = null | .to = null | .call.answered = null),
      says(""; .; .before.process = [7, 8] | .after.process = [7]),
      says("the pod of the agent was P and is Q"; .; .after.pod = "Q"),
      says("the process of the agent was [7] and is [8]"; .; .after.process = [8])),
    says("the call of the agent got no result"; "no-daemon"; .call.answered = null),
    says("UNKNOWN the daemon ran again"; "no-daemon"; .came_back = true),
    says("UNKNOWN the container was not ready before the pause"; "paused"; .unready = 989 | .ending = 990),
    says("UNKNOWN the fault held 899 seconds, want at least 900"; "tool-call"; .held = 899),
    says("the call of the agent got no result"; "tool-call"; .held = null | .to = null | .call.answered = null),
    says("UNKNOWN nobody looked for the daemon for 61 seconds"; "no-daemon"; .unseen_daemon = 61),
    says("UNKNOWN the fault held 359 seconds, want at least 360"; "no-daemon"; .held = 359),
    says("Kubernetes did not mark the container as not ready"; "paused"; .unready = null | .ending = null),
    says("marked the container 361 seconds after the pause, want at most 360"; "paused"; .unready = 1361 | .ending = 1362),
    says("the daemon did not end the pod"; "paused"; .ending = null),
    says("ended the pod 11 seconds before the mark"; "paused"; .ending = 1294),
    says("ended the pod 91 seconds after the mark, want at most 90"; "paused"; .ending = 1396),
    says("a new pod was there before the old one was gone"; "paused"; .both = true),
    says("does not say that the launcher did not answer"; "paused"; .died = null),
    says("the agent runs in no new pod"; "paused"; .after.pod = "P"),
    says("the agent runs in no new pod"; "paused"; .after.pod = null),
    says("so it stays idle"; "paused"; .prompts = [] | .goes_on = false),
    says("does not say that a turn was interrupted"; "paused"; .prompts = ["Go on with your work: agent-restart-call"]),
    says("the agent did nothing after the end of its pod"; "paused"; .goes_on = false)'
}

# CALLS: what each run does.
#   tool-call-hangs   a tool call of a worker never returns
#   daemon-down       the same, and the daemon is down from before the cancel until after it
#   model-call-hangs  a call of the model of a worker never returns
#   architect-hangs   a tool call of the architect never returns
#   subagent-hangs    a worker waits for a subagent that never ends
#   slow-model        a call of the model answers after 3 minutes
#   own-deadline      a tool call with a time limit of its own of 6 minutes answers after 5 minutes
#   slow-subagent     a worker waits 5 minutes for a subagent
calls='tool-call-hangs daemon-down model-call-hangs architect-hangs subagent-hangs slow-model own-deadline slow-subagent'

# The launcher counts from the first word of a call, and the conversation has its time from the last one, so a cancel
# may seem some seconds early. An agent of Oh My Pi waits for its subagent in calls of wait (.call.waits, see talk).
# Only a wait that lasts longer than the limit of a tool call can show that the launcher gives it the longer limit of a
# wait. A wait of Oh My Pi lasts at most 4 to 10 minutes, by the lifetime of the prompt cache. So in subagent-hangs one
# can reach the limit of a wait, and then .call is that wait, which must be cancelled there, like any call that hangs.
# shellcheck disable=SC2016
hung_judge='
  def wrong($run):
    (.call.waits != null) as $waiting |
    (if $waiting and .call.cancelled == null then null else {"tool-call-hangs": .limits.tool, "daemon-down": .limits.tool,
      "architect-hangs": .limits.tool, "model-call-hangs": .limits.model, "subagent-hangs": .limits.wait}[$run] end) as $limit |
    ({"slow-model": 180, "own-deadline": 300, "slow-subagent": 300, "subagent-hangs": (if $waiting then 300 else null end)}[$run]) as $long |
    (if .call.name == "model" then "a call of the model" else .call.name end) as $name | (.call.name | IN("bash", "eval")) as $titled |
    (if .call.name == "model" then "a call of its model" else .call.name end) as $told |
    [
      (if [.limits.tool, .limits.model, .limits.wait] != [120, 240, 480] then "UNKNOWN the limits of the deployment are \(.limits), want 120, 240 and 480 seconds" else empty end),
      (if (.call.began | type) != "number" or ($name // "") == "" then "UNKNOWN the agent did not begin the call" else empty end),
      (if $waiting and .call.waits == [] then "UNKNOWN the agent did not wait for its subagent with the tool wait" else empty end),
      (if $waiting and .call.cancelled == null and ([.call.waits[] | (.answered // .began) - .began] | max // 0) <= .limits.tool
        then "UNKNOWN no call of wait lasted longer than the limit of a tool call, \(.limits.tool) seconds" else empty end),
      (if $long != null and .call.answered != null and .call.answered < .call.began + $long then "UNKNOWN the call took \(.call.answered - .call.began) seconds, want at least \($long)" else empty end),
      (if ($run | IN("model-call-hangs", "slow-model")) and (.met // 0) < 1 then "UNKNOWN the fault met no call of the model" else empty end),
      (if [.prompts, .architect, .others | type] != ["array", "array", "array"] then "UNKNOWN the later turns or who was told is missing" else empty end),
      (if any(.before.task, .before.conversation; (. // "") == "") then "UNKNOWN the work of the agent before the call is missing" else empty end),
      (if $run == "daemon-down" and .call.cancelled != null and (.down == null or .up == null or .call.cancelled < .down or .call.cancelled > .up)
        then "UNKNOWN the daemon was not down when the call was cancelled" else empty end)
    ] as $missing |
    if $missing != [] then $missing[] else
    (if .others != [] then "somebody other than the architect was told: \(.others[0])" else empty end),
    (if .after != .before then "the agent did not go on with the same task in the same conversation" else empty end),
    if $limit != null then
      (if .call.answered != null and .call.answered <= (.call.cancelled // .call.answered)
        then "the call was answered after \(.call.answered - .call.began) seconds, so it did not hang" else empty end),
      (if .call.cancelled == null then "the call was not cancelled"
        elif .call.cancelled < .call.began + $limit - 5 or .call.cancelled > .call.began + $limit + 60
        then "the call was cancelled after \(.call.cancelled - .call.began) seconds, want \($limit) to \($limit + 60)" else empty end),
      (if .prompts | length != 1 then "\(.prompts | length) new turns began after the call, want one: \(.prompts)" else empty end),
      (.prompts[0] // empty | if contains("was cancelled") | not then "the new turn does not say that a turn was cancelled"
        elif contains($name) or ($titled and contains("agent-restart-call")) | not then "the new turn does not name the call \($name)" else empty end),
      (if .prompts != [] and (.goes_on | not) then "the agent did nothing after the cancel" else empty end),
      (if $run == "architect-hangs" then
        (if .architect != [] then "the architect was told of its own call: \(.architect[0])" else empty end)
      elif .architect | length != 1 then "the architect was told \(.architect | length) times, want once"
      elif .architect[0] | contains($told) | not then "the notice to the architect does not name \($told)" else empty end)
    else
      (if any(.prompts[]; contains("was cancelled")) then "a new turn says that a turn was cancelled" else empty end),
      (if .call.cancelled != null then (if $waiting then "a call of wait for the subagent was cancelled" else "a call that only took long was cancelled" end)
        elif .call.answered == null then "the call was not answered" else empty end),
      (if .architect != [] then "the architect was told: \(.architect[0])" else empty end)
    end end;'

judge_hung() { jq -r --arg run "$1" "$hung_judge"' wrong($run)' "$2"; }

self_test_hung() {
  jq -rn --arg runs "$calls" "$hung_judge"'
    def good($run):
      {down: 1020, up: 1200, limits: {tool: 120, wait: 480, model: 240}, call: {name: "Bash", began: 1000, answered: null, cancelled: null}, met: 1, goes_on: true, prompts: [],
        before: {task: "T", conversation: "C"}, after: {task: "T", conversation: "C"}, architect: [], others: []} |
      if $run == "daemon-down" or ($run | endswith("-hangs")) then
        (if $run == "model-call-hangs" then .call.name = "model" else . end) |
        .call.cancelled = 1005 + (if $run == "model-call-hangs" then .limits.model elif $run == "subagent-hangs" then .limits.wait else .limits.tool end) |
        .prompts = ["A turn of yours was cancelled: \(if .call.name == "model" then "a call of the model" else .call.name end)"] |
        if $run == "architect-hangs" then . else .architect = ["cancelled, because \(if .call.name == "model" then "a call of its model" else "a call of its tool " + .call.name end)"] end
      else .call.answered = 1301 end;
    def says($want; $run; change):
      [good($run) | change | wrong($run)] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "\($run), want \"\($want)\", got \"\(.)\"";
    ($runs / " " | .[] | says(""; .; .)),
    ($runs / " " | .[:5][] | says("the call was not cancelled"; .; .call.cancelled = null)),
    ($runs / " " | .[5:][] | says("a call that only took long was cancelled"; .; .call.cancelled = 1125)),
    ($runs / " " | .[:5][] | says("the call was answered after 1 seconds, so it did not hang"; .; .call.answered = 1001)),
    says("the call was answered after 1 seconds, so it did not hang"; "tool-call-hangs"; .call |= (.answered = 1001 | .cancelled = null)),
    says(""; "tool-call-hangs"; .call.answered = .call.cancelled + 1),
    says(""; "tool-call-hangs"; .call.cancelled = 1119),
    says("after 114 seconds"; "tool-call-hangs"; .call.cancelled = 1114),
    says("after 181 seconds"; "tool-call-hangs"; .call.cancelled = 1181),
    says("after 125 seconds"; "subagent-hangs"; .call.cancelled = 1125),
    says("0 new turns"; "tool-call-hangs"; .prompts = []),
    says("2 new turns"; "tool-call-hangs"; .prompts += .prompts),
    says("the agent did nothing after the cancel"; "tool-call-hangs"; .goes_on = false),
    (("model-call-hangs", "slow-model") | says("UNKNOWN the fault met no call of the model"; .; .met = 0 | .call.answered = 1005)),
    says("does not name the call Bash"; "tool-call-hangs"; .prompts = ["A turn of yours was cancelled"]),
    says("2 new turns"; "tool-call-hangs"; .prompts += ["Continue the task again."]),
    says("2 new turns"; "tool-call-hangs"; .prompts |= ["Continue the task again."] + .),
    says("does not say that a turn was cancelled"; "tool-call-hangs"; .prompts = ["A turn of yours was interrupted: Bash"]),
    says("does not name Bash"; "tool-call-hangs"; .architect = ["cancelled"]),
    says("does not name a call of its model"; "model-call-hangs"; .architect = ["cancelled"]),
    says("does not name the call a call of the model"; "model-call-hangs"; .prompts = ["A turn of yours was cancelled: agent-restart-call (bash)"]),
    says("a new turn says that a turn was cancelled"; "slow-model"; .prompts = ["A turn of yours was cancelled"]),
    says("told 0 times"; "tool-call-hangs"; .architect = []),
    says("told 2 times"; "subagent-hangs"; .architect += .architect),
    says("told of its own call"; "architect-hangs"; .architect = ["cancelled"]),
    says("somebody other than the architect was told: look"; "tool-call-hangs"; .others = ["look"]),
    says("did not go on with the same task"; "model-call-hangs"; .after.task = null),
    says("the call was not answered"; "slow-model"; .call.answered = null),
    says("the architect was told: look"; "slow-model"; .architect = ["look"]),
    says("UNKNOWN the limits of the deployment"; "tool-call-hangs"; .limits.tool = 3600),
    says("UNKNOWN the agent did not begin the call"; "tool-call-hangs"; .call.began = null),
    says("UNKNOWN the call took 299 seconds"; "own-deadline"; .call.answered = 1299),
    says("UNKNOWN the daemon was not down"; "daemon-down"; .down = 1126),
    says("UNKNOWN the daemon was not down"; "daemon-down"; .up = 1124),
    says("UNKNOWN the daemon was not down"; "daemon-down"; .up = null),
    says("told 0 times"; "daemon-down"; .architect = []),
    says("UNKNOWN the later turns"; "tool-call-hangs"; .prompts = null),
    says("UNKNOWN the work of the agent"; "tool-call-hangs"; .before.task = null)'
}

# What the readings of AGENT_STAGING say about the call of a run and about its agent. Both programs write a result for a
# call that was cancelled too, each with a mark of its own, and that one is no answer: Oh My Pi 19.9 begins the result
# of a bash call that it cancelled with "[cancelled]". Nor is an answer that Claude Code
# writes by itself, when it loads a conversation or when a request failed. A message with a name comes from Oh My Pi
# itself. Oh My Pi tells the launcher the title of a call, which holds its command, and the notice can name either.
# shellcheck disable=SC2016
talk='
  def tools($run): {"tool-call-hangs": ["Read", "bash"], "daemon-down": ["Read", "bash"], "architect-hangs": ["Read", "bash"],
    "subagent-hangs": ["Agent", "eval"], "slow-subagent": ["Agent", "eval"], "own-deadline": ["Bash", "bash"],
    "paused": ["Bash", "bash"], "tool-call": ["Read", "bash"], "no-daemon": ["Bash", "bash"]}[$run];
  def cut_off: . // "" | test("^The user doesn.t want to proceed with this tool use|^\\[Request interrupted by user");
  def broken: .name as $name | .text // "" | cut_off or startswith("[cancelled]") or
    ({bash: "[Command cancelled]", eval: "KeyboardInterrupt: Execution interrupted"}[$name // ""] as $mark | $mark != null and startswith($mark));
  # A notice has no name in the conversation. These are no turns that the launcher began: the agents of an issue write
  # to each other, and the daemon tells them of their tasks, also while a call hangs. Oh My Pi has the second form.
  # Nor is an event of an issue, which Dispatch sends for each step of a task.
  def ordinary: (startswith("Envoy message\n") and (split("\n\n")[0] | contains("\ntopic: notifications.dispatch.issue."))) or
    (startswith("envoy:\n") and ((contains("\n  from: \"legion-daemon:") | not) or test("\n    kind: (task-waiting|task-finished|catch-up|close-refused)\n"))) or
    (startswith("Envoy message\n") and ((contains("\nfrom: legion-daemon:") | not) or test("\n[{]\"kind\":\"(task-waiting|task-finished|catch-up|close-refused)\"")));
  def said: .kind == "message" and (.name // "") == "" and (.text | cut_off or ordinary | not);
  # The texts of these messages. A message with several parts is one: Claude Code gives each part the ID of its message.
  def texts: reduce .[] as $part ([]; if $part.id != null and .[-1].id == $part.id then .[-1].text += "\n\n" + $part.text else . + [$part] end) | map(.text);
  def commands: [.[] | select(.kind == "call" and (.name | IN("Bash", "bash")) and (.text | contains("agent-restart-call")))];
  def acts: .kind == "call" or .kind == "answer" and (.text // "" | test("^(No response requested[.]$|API Error)") | not);
  def cancels: said and (.text | contains("was cancelled, because one call in it did not end"));
  # The place of the call in the conversation. A call of the model begins with the result that its request carries.
  # Oh My Pi 19.9 answers its tool task at once and moves an eval cell to the background after 60 seconds, so its agent
  # starts the subagent AgentRestartCall with task and waits for it in calls of wait right after that.
  # Oh My Pi refuses a task with a part missing, and the agent calls the tool again: the call that counts is the last of these.
  def refused_task($talk): .value.name == "task" and ([$talk[.key + 1:][] | select(.kind == "call") | .name] | first) == "task";
  def place($run): tools($run) as $tools | . as $talk | [to_entries[] | select(refused_task($talk) | not) | select(.value |
    if $tools == null then .kind == "result" and (.text | contains("agent-restart-ready-42"))
    else .kind == "call" and ((.name | IN($tools[])) and (.text | contains("agent-restart-call")) or
      ($run | IN("subagent-hangs", "slow-subagent")) and .name == "task" and (.text | contains("AgentRestartCall"))) end) | .key] | first;
  def lasted($later): . as $call | ([$later[] | select(.kind == "result" and .id == $call.id)] | first) as $result |
    if $result == null then {began: .at, answered: null, cancelled: null}
    elif $result | broken then {began: .at, answered: null, cancelled: $result.at}
    else {began: .at, answered: $result.at, cancelled: null} end;
  # The wait for the subagent ends with the first call after task that is not one of wait: then the agent goes on. A wait
  # that the launcher cancelled has a mark, or is the last one that began before the message of the cancel.
  def waited($at): .[$at + 1:] as $later | [$later[] | select(.kind == "call")] as $calls |
    ([$calls | to_entries[] | select(.value.name != "wait") | .key] | first) as $next |
    [$calls[:$next // ($calls | length)][] | lasted($later)] as $waits |
    ([$later[] | select(cancels) | .at] | first) as $cut |
    ([$waits[] | select(.cancelled != null)] | first) as $marked |
    (if $cut == null then null else [$waits[] | select(.began < $cut)] | last end) as $before |
    ($marked // (if $before == null then null else $before + {answered: null, cancelled: $cut} end)) as $cancelled |
    if $cancelled != null then {name: "wait", waits: $waits} + $cancelled
    else {name: "wait", began: .[$at].at, waits: $waits, cancelled: null,
      answered: (if $next == null or $waits == [] then null else $waits[-1].answered end)} end;
  def call($run): place($run) as $at | if $at == null then {name: null, began: null, answered: null, cancelled: null}
    elif .[$at].name == "task" then waited($at) else
    .[$at] as $call | .[$at + 1:] as $later | (if tools($run) then $call.name else "model" end) as $tool |
    {name: $tool, began: $call.at, cancelled: ([$later[] | select(cancels or broken) | .at] | first),
      answered: ([$later[] | select(if $tool == "model" then acts
        else .kind == "result" and .id == $call.id and (broken | not) end) | .at] | first)} end;
  def task($work; $role; $issue): if $role != "implementer" then $issue else
    [$work.attempts[] | select(.definition.role == $role and (.launches | length) > 0 and .report == null) | .id] | first end;
  def agent($agents; $role): [$agents[] | select(.role == $role)] | first;
  def receiver($agents): . as $to | if test("-(architect|controller|implementer)$") then capture("-(?<role>[a-z]+)$").role
    else [$agents[] | select(.conversation == $to) | .role] | first // $to end;
  # Envoy took a notice when it answered with a 2xx, and a notice that the daemon sends again keeps its key. Its message
  # has only the kind and the issue, and its payload the whole sentence.
  def took: .status != null and .status >= 200 and .status < 300;
  def sent($published; $agents; $from):
    [[$published[] | select($from != null and .at >= $from and
        (.to | startswith("notifications.role.") or (startswith("notifications.") | not)))] |
      group_by([.to, .key // .at])[] | ([.[] | select(took)] | first) as $taken | ($taken // .[0]) +
        {took: ($taken != null), waits: ($taken == null and any(.[]; .status == null))} |
      {to: (.to | receiver($agents)), kind: (.payload.kind? // null), text: (.payload.reason? // .text), took, waits}];
  def told($published; $agents; $from): [sent($published; $agents; $from)[] | select(.took)];
  # The agents of an issue write to each other, and the daemon tells them of their tasks, also while a call hangs.
  # The pull request of the run stays open, so Dispatch does not close the issue after the report.
  def warns: .kind != null and (.kind | IN("task-waiting", "task-finished", "catch-up", "close-refused") | not);'

# keeps_task: the work that was read last still has the task of before.json. The work of the default plan goes to another
# agent when the architect registers a plan of its own, which can be minutes after an agent began it.
# shellcheck disable=SC2016
keeps_task() {
  [ "$role" != implementer ] || jq -e --slurpfile before "$dir/before.json" 'any(.attempts[]; .id == $before[0].task)' "$dir/work.json" >/dev/null
}

# begins CONDITION SECONDS: an agent met the condition SECONDS ago and still has its task. before.json is about it.
begins() {
  while :; do
    talks 1800 "$1" || return 1
    take_before
    sleep "$2"
    take work
    if keeps_task; then return; fi
  done
}

self_test_begins() {
  local role=implementer dir=$1 looks
  looks=$(
    talks() { echo >>"$dir/looks"; }
    take_before() { printf '{"task":"T%s"}' "$(wc -l <"$dir/looks")" >"$dir/before.json"; }
    take() { echo '{"attempts":[{"id":"T2"}]}' >"$dir/work.json"; }
    begins true 0 && wc -l <"$dir/looks"
  )
  [ "$looks" -eq 2 ] || { printf 'FAIL self-test of an agent whose work another one got: looked %s times, want 2\n' "$looks" >&2; return 1; }
}

# hung_reading RUN ROLE ISSUE DIR makes run.json of the readings of a run of hung-call.
hung_reading() {
  jq -n --arg run "$1" --arg role "$2" --arg issue "$3" --argjson down "${down_at:-null}" --argjson up "${up_at:-null}" --argjson met "${met:-null}" \
    --slurpfile setting "$4/setting.json" --slurpfile talk "$4/conversation.json" --slurpfile published "$4/published.json" \
    --slurpfile work "$4/work.json" --slurpfile agents "$4/agents.json" --slurpfile before "$4/before.json" "$talk"'
    ($talk[0] | call($run)) as $call | ($talk[0] | place($run)) as $at |
    ([$talk[0] | to_entries[] | select(.value | cancels) | .key] | first) as $cancel |
    [told($published[0]; $agents[0]; $call.began)[] | select(warns)] as $told |
    {limits: ($setting[0] | {tool: .tool_call_limit_seconds, wait: .wait_call_limit_seconds, model: .model_call_limit_seconds}),
      call: $call, down: $down, up: $up, met: $met, before: $before[0],
      goes_on: ($cancel != null and any($talk[0][$cancel + 1:][]; acts)),
      after: {task: task($work[0]; $role; $issue), conversation: agent($agents[0]; $role).conversation},
      prompts: ([$talk[0][($at // 0) + 1:][] | select(said)] | texts),
      architect: [$told[] | select(.to == "architect") | .text],
      others: [$told[] | select(.to | IN("architect", "implementer") | not) | "\(.to): \(.text)"]}'
}

# RESTARTS: what each run does, while a command of the agent runs.
#   daemon-stops    the daemon is down until a message has reached the agent, and for at least two minutes
#   daemon-rollout  a new daemon takes the place of the old one
#   daemon-cut      the pod of the issue reaches no daemon, for as long as in daemon-stops
#   pod-ends        the pod of the issue is deleted
restarts='daemon-stops daemon-rollout daemon-cut pod-ends'

# restart_reading makes run.json of the readings of a run of daemon-restart: from and to are the times of the fault.
restart_reading() {
  jq -n --argjson from "${down_at:-null}" --argjson to "${up_at:-null}" --argjson heard "${heard_at:-null}" --argjson met "${met:-null}" \
    --slurpfile talk "$1/conversation.json" --slurpfile work "$1/work.json" --slurpfile agents "$1/agents.json" \
    --slurpfile pod "$1/pod.json" --slurpfile before "$1/before.json" "$talk$state"'
    $talk[0] as $talk | ([$talk | to_entries[] | select(.value | .at > $from and acts) | .key] | first) as $next |
    {from: $from, to: $to, heard: $heard, met: $met, before: $before[0], after: state($work[0]; $agents[0]; $pod[0]),
      calls: [$talk | commands[] | . as $call |
        ([$talk[] | select(.kind == "result" and .id == $call.id)] | first) as $result |
        {began: .at, ended: $result.at, broken: ($result // {} | broken),
          ticks: [$result.text // "" | split("\n")[] | select(test("^[0-9]+$")) | tonumber]}],
      goes_on: ($next != null),
      prompts: ([$talk[:$next // ($talk | length)][] | select(.at > $from and said)] | texts)}'
}

frozen_reading() {
  local daemon=$2/daemon.jsonl
  [ -e "$daemon" ] || daemon=/dev/null
  restart_reading "$2" | jq --arg run "$1" --argjson watched "${watched:-null}" --slurpfile daemon "$daemon" --slurpfile talk "$2/conversation.json" --slurpfile looks "$2/looks.jsonl" \
    --slurpfile published "$2/published.json" --slurpfile agents "$2/agents.json" --slurpfile claims "$2/claims.json" "$talk"'
    def longest($from; $ats; $to): ([$from] + [$ats[] | select(. > $from and . < $to)] + [$to]) as $at |
      [range(1; $at | length) | $at[.] - $at[. - 1]] | max | ceil;
    . as $base | $base.before.pod as $old | ($talk[0] | call($run)) as $call |
    [$looks[] | {at, own: ([.pods[] | select(.uid == $old)] | first), other: any(.pods[]; .uid != $old)}] as $looks |
    ([$looks[] | select($run == "paused" and .own == null) | .at] | first) as $gone |
    ($gone // ([$base.to, $looks[-1].at, $watched] | max)) as $end |
    [sent($published[0]; $agents[0]; $base.from)[] |
      select([.to, .kind] | IN(["implementer", "task-waiting"], ["architect", "catch-up"]) | not)] as $sent |
    del(.calls, .heard, .met) + {call: $call, probe: ([$looks[].own.probe | values] | first),
      held: (if $base.to == null then null else $base.to - $base.from | floor end),
      unseen: (if $looks == [] or $base.from == null then null else longest($base.from; [$looks[].at]; $end) end),
      unseen_daemon: (if $run != "no-daemon" or $base.from == null or $base.to == null then 0 else longest($base.from; [$daemon[].at]; $base.to) end),
      came_back: any($daemon[]; .pods != []),
      unready: ([$looks[].own.unready | values] | first), ending: ([$looks[].own.ending | values] | first),
      both: any($looks[]; .own != null and .other), replaced: any($looks[]; .own == null or .own.ending != null or .other),
      died: ([$claims[0][] | select(.role == "implementer") | .died] | first),
      messages: ($published[0] | length),
      unanswered: ([$sent[] | select(.waits) | "\(.to): \(.text)"] | first),
      wrote: [$sent[] | select(.took and .to == "implementer") | .text],
      told: [$sent[] | select(.took and .to != "implementer") | "\(.to): \(.text)"]}'
}

# shellcheck disable=SC2016
state='
  def state($work; $agents; $pod): agent($agents; "implementer") as $agent |
    ([$work.attempts[] | select(.definition.role == "implementer" and (.launches | length) > 0)] | last) as $attempt |
    {pod: $pod.uid, process: $agent.pids, launch: $agent.generation, task: task($work; "implementer"; null), conversation: $agent.conversation,
      attempt: $attempt.id, launches: [$attempt.launches[]? | objects | .number], report: ($attempt.report | if . == null then null else {launch, session, status} end)};'

# shellcheck disable=SC2016
pod_restart_judge='
  def open($at): .began < $at and (.ended == null or .ended > $at);
  def still: ([.began] + .ticks + [.ended]) as $t | [range(1; $t | length) | $t[.] - $t[. - 1]] | max | floor;
  def wrong($run):
    . as $r | ([.calls[]? | select(open($r.from // 0))] | first) as $first | ([.calls[]? | select(open($r.to // 0))] | first) as $second |
    (if $run == "pod-ends" then ["attempt", "conversation"] else ["pod", "process", "launch", "task", "conversation"] end) as $kept |
    [
      (if any($kept[], "pod"; $r.before[.] == null) then "UNKNOWN the agent before the fault is missing" else empty end),
      (if $r.from == null or ($run != "pod-ends" and $r.to == null) then "UNKNOWN the fault did not begin or did not end" else empty end),
      (if $r.from != null and $first == null then "UNKNOWN no command of the agent ran when the fault began" else empty end),
      (if $run == "daemon-cut" and ($r.met // 0) < 1 then "UNKNOWN the cut met no connection of the pod" else empty end),
      (if ($run | IN("daemon-stops", "daemon-cut")) and $r.from != null and $r.to != null and $r.to - $r.from < 120
        then "UNKNOWN the fault lasted \($r.to - $r.from) seconds, want at least 120" else empty end),
      (if $run == "pod-ends" and ($r.before.launches // []) == [] then "UNKNOWN the launches of the task before the fault are missing" else empty end),
      (if $run == "pod-ends" and $r.before.report != null then "UNKNOWN the agent reported before the fault" else empty end)
    ] as $missing |
    if $missing != [] then $missing[] else
    [
      ($kept[] | select($r.after[.] != $r.before[.]) | "the \(.) of the agent was \($r.before[.]) and is \($r.after[.])"),
      if $run == "pod-ends" then
        (if $r.after.pod == null or $r.after.pod == $r.before.pod then "the agent runs in no new pod" else empty end),
        ($r | resumed),
        ($r.after.report as $report | ($r.before.launches | max) as $old | ($r.after.launches | max) as $newest |
          if $report == null then "the report of the agent after the end of its pod is missing"
          elif $report.status | IN("accepted", "applied") | not then "the report after the end of the pod was \($report.status)"
          elif $report.launch <= $old then "the report counts for launch \($report.launch), not for a launch after launch \($old) of the pod that ended"
          elif $report.launch != $newest then "the report counts for launch \($report.launch), not for the newest launch \($newest)"
          elif $report.session != $r.before.conversation then "the report came from the session \($report.session), not from the conversation \($r.before.conversation)"
          else empty end)
      else
        ([$first, $second] | map(select(. != null)) | unique[] |
          (if .ended == null or .broken then "the command that began at \(.began) got no result"
            elif .ticks == [] then "UNKNOWN the command that began at \(.began) printed no time"
            elif still > 10 then "the command that began at \(.began) stood still for \(still) seconds" else empty end)),
        (if $r.heard == null then "the message did not reach the agent"
          elif $run != "daemon-rollout" and $r.heard > $r.to then "the message reached the agent only \($r.heard - $r.to) seconds after the end of the fault" else empty end)
      end
    ] as $wrong |
    if $wrong != [] then $wrong | sort_by(startswith("UNKNOWN"))[]
    elif $run != "pod-ends" and $second == null then "UNKNOWN no command of the agent ran when the fault ended" else empty end
    end;'

judge_pod_restart() { jq -r --arg run "$1" "$resumed$pod_restart_judge"' wrong($run)' "$2"; }

self_test_pod_restart() {
  jq -rn --arg runs "$restarts" "$resumed$pod_restart_judge"'
    def good($run):
      {pod: "P", process: 7, launch: 1, task: "T", conversation: "C", attempt: "T", launches: [1], report: null} as $agent |
      {from: 1150, to: 1300, heard: 1250, met: 3, before: $agent, after: $agent, goes_on: true, prompts: [],
        calls: [{began: 1000, ended: 1242, broken: false, ticks: [range(1001; 1241)]}, {began: 1255, ended: 1500, broken: false, ticks: [range(1256; 1496)]}]} |
      if $run == "pod-ends" then . + {to: null, heard: null, met: null} |
        .after += {pod: "Q", process: 9, launch: 2, task: null, launches: [1, 2], report: {launch: 2, session: "C", status: "accepted"}} |
        .calls = [{began: 1000, ended: null, broken: false, ticks: []}] |
        .prompts = ["A turn of yours was interrupted: no answer for\n- `: agent-restart-call; for"] else . end;
    def says($want; $run; change):
      [good($run) | change | wrong($run)] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "\($run), want \"\($want)\", got \"\(.)\"";
    ($runs / " " | .[] | says(""; .; .), says("UNKNOWN the agent before the fault"; .; .before.conversation = null),
      says("UNKNOWN the fault did not begin"; .; .from = null), says("UNKNOWN no command of the agent ran when the fault began"; .; .from = 999),
      says("the conversation of the agent was C and is D"; .; .after.conversation = "D")),
    ($runs / " " | .[:3][] | says("the task of the agent was T and is null"; .; .after.task = null)),
    says("the attempt of the agent was T and is U"; "pod-ends"; .after.attempt = "U"),
    says("UNKNOWN the launches of the task before the fault are missing"; "pod-ends"; .before.launches = []),
    says("UNKNOWN the agent reported before the fault"; "pod-ends"; .before.report = .after.report),
    says("the report of the agent after the end of its pod is missing"; "pod-ends"; .after.report = null),
    says("the report after the end of the pod was returned"; "pod-ends"; .after.report.status = "returned"),
    says(""; "pod-ends"; .after.report.status = "applied"),
    says("counts for launch 1, not for a launch after launch 1 of the pod that ended"; "pod-ends"; .after.report.launch = 1 | .after.launches = [1]),
    says("counts for launch 2, not for the newest launch 3"; "pod-ends"; .after.launches += [3]),
    says("came from the session D, not from the conversation C"; "pod-ends"; .after.report.session = "D"),
    ($runs / " " | .[:3][] |
      says("the process of the agent was 7 and is 8"; .; .after.process = 8 | .calls |= .[:1]), says("the launch of the agent was 1 and is 2"; .; .after.launch = 2),
      says("the pod of the agent was P and is Q"; .; .after.pod = "Q"), says("the message did not reach the agent"; .; .heard = null),
      says("began at 1000 got no result"; .; .calls[0].ended = null), says("began at 1255 got no result"; .; .calls[1].broken = true),
      says("began at 1000 stood still for 21 seconds"; .; .calls[0].ticks |= .[:160] + .[180:]),
      says("began at 1000 stood still for 35 seconds"; .; .calls[0].ended = 1275),
      says("began at 1255 stood still for 31 seconds"; .; .calls[1].ticks |= .[30:]),
      says("UNKNOWN the command that began at 1000 printed no time"; .; .calls[0].ticks = []),
      says("the message did not reach the agent; UNKNOWN the command"; .; .calls[0].ticks = [] | .heard = null),
      says("UNKNOWN no command of the agent ran when the fault ended"; .; .calls |= .[:1]), says("UNKNOWN the fault did not begin"; .; .to = null)),
    (("daemon-stops", "daemon-cut") |
      says("only 10 seconds after the end of the fault"; .; .heard = 1310), says("UNKNOWN the fault lasted 119 seconds"; .; .to = 1269)),
    says(""; "daemon-rollout"; .heard = 1310),
    says("UNKNOWN the cut met no connection"; "daemon-cut"; .met = 0),
    says("runs in no new pod"; "pod-ends"; .after.pod = "P"),
    says("so it stays idle"; "pod-ends"; .prompts = [] | .goes_on = false),
    says("the agent did nothing"; "pod-ends"; .goes_on = false),
    says("does not say that a turn was interrupted"; "pod-ends"; .prompts = ["Go on with your work: agent-restart-call"]),
    says("does not name the command"; "pod-ends"; .prompts = ["A turn of yours was interrupted"]),
    says("does not name the command"; "pod-ends"; .prompts = ["A turn of yours was interrupted"] | .calls[0].ended = 1151),
    says("does not say that a turn was interrupted"; "pod-ends"; .prompts = ["Go on"] | .calls[0] += {ended: 1151, broken: true}),
    says(""; "pod-ends"; .prompts = ["A turn of yours was interrupted"] | .calls[0] += {ended: 1151, broken: true})'
}

# The conversation of a cancelled tool call, of a call of the model that took long, and of an agent whose pod ended.
# shellcheck disable=SC2016
self_test_readings() {
  says() { [[ $2 == *"$1"* ]] || printf 'want "%s", got "%s"\n' "$1" "$2"; }
  local down_at=1020 up_at=1200 heard_at='' met='' watched='' new='A turn of yours was cancelled, because one call in it did not end: the tool call `Read x` (Read)'
  printf '{"tool_call_limit_seconds":120,"wait_call_limit_seconds":480,"model_call_limit_seconds":240}' >"$work/setting.json"
  printf '{"attempts":[{"id":"T","definition":{"role":"implementer"},"launches":[{}],"report":null}]}' >"$work/work.json"
  printf '[{"role":"architect","conversation":"A"},{"role":"implementer","conversation":"C","pids":[7],"generation":1}]' >"$work/agents.json"
  printf '{"task":"T","conversation":"C"}' >"$work/before.json"
  printf '{"uid":"P"}' >"$work/pod.json"
  jq -cn '{key: "K", to: "notifications.role.legion-x-x-1-architect", text: "message-refused on X-1",
      payload: {kind: "message-refused", reason: "cancelled, because a call of its tool Read"}} as $notice |
    [{at: 900, to: "A", key: "P", status: 200, text: "the plan"}, $notice + {at: 1203, status: null}, $notice + {at: 1204, status: 503}, $notice + {at: 1205, status: 200},
    $notice + {at: 1206, status: 200}, {at: 1206, to: "C", key: "W", status: 200, text: "a task waits"},
    {at: 1207, to: "notifications.role.legion-x-x-1-planner", key: "M", status: 202, text: "the plan is good", payload: null},
    {at: 1208, to: "notifications.role.legion-x-x-1-architect", key: "F", status: 200, text: "task-finished on X-1",
      payload: {kind: "task-finished", reason: "Task planner of X-1 is done."}}]' >"$work/published.json"
  jq -cn --arg new "$new" '[{at: 1, kind: "message", text: "start"}, {at: 990, kind: "call", id: "1", name: "Bash", text: "mkfifo agent-restart-call"},
    {at: 991, kind: "result", id: "1", name: "Bash", text: ""}, {at: 1000, kind: "call", id: "2", name: "Read", text: "agent-restart-call"},
    {at: 1124, kind: "result", id: "2", name: "Read", text: "The user doesn\u0027t want to proceed with this tool use."},
    {at: 1124, kind: "message", text: "[Request interrupted by user for tool use]"}, {at: 1125, kind: "message", text: $new}, {at: 1130, kind: "answer", text: "ok"}]' >"$work/conversation.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json" && judge_hung daemon-down "$work/run.json"
  cp "$work/conversation.json" "$work/whole.json"
  jq -c '.[:-1] + [{at: 1125, id: "n", kind: "message", text: "Run it again."}, .[-1]] | .[-3].id = "n"' "$work/whole.json" >"$work/conversation.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json" && judge_hung daemon-down "$work/run.json"
  jq -c '.[:-1] + ({at: 1126, kind: "message"} | [. + {id: "p", text: "envoy:\n  from: \"legion-daemon:X\"\n  message:\n    kind: task-finished\n"}, . + {id: "q", text: "envoy:\n  from: 01a2 (X-1)\n  message: Done.\n"}]) + .[-1:]' "$work/conversation.json" >"$work/two.json"
  cp "$work/conversation.json" "$work/one.json" && mv "$work/two.json" "$work/conversation.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json" && judge_hung daemon-down "$work/run.json"
  sed 's/task-finished/worker-died/' "$work/conversation.json" >"$work/two.json" && mv "$work/two.json" "$work/conversation.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json"
  says "2 new turns began after the call, want one" "$(judge_hung daemon-down "$work/run.json")"
  jq -c '.[:-1] + ({at: 1126, kind: "message"} | [. + {id: "p", text: "Envoy message\nfrom: legion-daemon:X\nsummary: task-finished on X-1\n\n{\"kind\":\"task-finished\"}"}, . + {id: "q", text: "Envoy message\nfrom: 01a2 (X-1)\n\nDone."},
    . + {id: "r", text: "Envoy message\nfrom: legion-daemon:X\ntopic: notifications.dispatch.issue.X.X-1.workflow.task.changed\ndispatch: workflow.task.changed on X-1\n\n{\"task\":\"implementer\"}"}]) + .[-1:]' "$work/one.json" >"$work/conversation.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json" && judge_hung daemon-down "$work/run.json"
  sed 's/kind\\":\\"task-finished/kind\\":\\"worker-died/' "$work/conversation.json" >"$work/two.json" && mv "$work/two.json" "$work/conversation.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json"
  says "2 new turns began after the call, want one" "$(judge_hung daemon-down "$work/run.json")"
  sed 's/topic: notifications.dispatch.issue/topic: notifications.role/' "$work/conversation.json" >"$work/two.json" && mv "$work/two.json" "$work/conversation.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json"
  says "3 new turns began after the call, want one" "$(judge_hung daemon-down "$work/run.json")"
  mv "$work/one.json" "$work/conversation.json"
  jq -c '.[-2].id = "o"' "$work/conversation.json" >"$work/two.json" && mv "$work/two.json" "$work/conversation.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json"
  says "2 new turns began after the call, want one" "$(judge_hung daemon-down "$work/run.json")"
  jq -c '.[:-1] + [{at: 1130, kind: "answer", text: "No response requested."}]' "$work/whole.json" >"$work/conversation.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json"
  says "the agent did nothing after the cancel" "$(judge_hung daemon-down "$work/run.json")"
  cp "$work/whole.json" "$work/conversation.json"
  cp "$work/published.json" "$work/sent.json"
  jq -c 'map(select(.key != "K" or .status != 200))' "$work/sent.json" >"$work/published.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json"
  says "the architect was told 0 times" "$(judge_hung daemon-down "$work/run.json")"
  jq -c '. + [.[] | select(.key == "K" and .status == 200) | .key = "L"]' "$work/sent.json" >"$work/published.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json"
  says "the architect was told 2 times" "$(judge_hung daemon-down "$work/run.json")"
  jq -c '. + [.[] | select(.key == "K" and .status == 200) | .key = "L" | .to = "notifications.role.legion-x-controller"]' "$work/sent.json" >"$work/published.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json"
  says "somebody other than the architect was told: controller: cancelled" "$(judge_hung daemon-down "$work/run.json")"
  met=1
  jq -cn '[{at: 1000, kind: "result", id: "1", name: "Bash", text: "agent-restart-ready-42\n"}, {at: 1100, kind: "answer", text: "API Error: 529"}, {at: 1181, kind: "call", id: "2", name: "Bash", text: "x"}]' >"$work/conversation.json"
  printf '[]' >"$work/published.json"
  hung_reading slow-model implementer X-1 "$work" >"$work/run.json" && judge_hung slow-model "$work/run.json"
  jq -cn '[{at: 1000, kind: "call", id: "1", name: "Bash", text: ": agent-restart-call; for"}, {at: 1051, kind: "result", id: "1", name: "Bash", text: "[Request interrupted by user for tool use]"},
    {at: 1099, kind: "answer", text: "No response requested."}, {at: 1100, kind: "message", text: "A turn of yours was interrupted\n- `: agent-restart-call; for`"}, {at: 1101, kind: "call", id: "3", name: "Bash", text: "dispatch task start"}, {at: 1102, kind: "message", text: "later"}]' >"$work/conversation.json"
  printf '{"pod":"O","process":[5],"launch":1,"task":"T","conversation":"C","attempt":"T","launches":[1],"report":null}' >"$work/before.json"
  cp "$work/work.json" "$work/open-work.json"
  printf '{"attempts":[{"id":"T","definition":{"role":"implementer"},"launches":[{"number":1},{"number":2}],"report":{"id":"R","launch":2,"session":"C","status":"accepted"}}]}' >"$work/work.json"
  up_at='' down_at=1050
  restart_reading "$work" >"$work/run.json" && judge_pod_restart pod-ends "$work/run.json"
  jq -r 'select((.prompts | length) != 1) | "the prompts of pod-ends are \(.prompts)"' "$work/run.json"
  jq -c '.attempts[0].report.launch = 1' "$work/work.json" >"$work/old.json" && mv "$work/old.json" "$work/work.json"
  restart_reading "$work" >"$work/run.json"
  says "the report counts for launch 1, not for a launch after launch 1" "$(judge_pod_restart pod-ends "$work/run.json")"
  jq -c '.attempts[0].report.launch = 2' "$work/work.json" >"$work/reported.json" && cp "$work/open-work.json" "$work/work.json"
  looks() {
    jq -cn --argjson from "$1" --argjson to "$2" --argjson change "$3" '
      range($from; $to; 5) | {at: ., pods: [{uid: "O", probe: {period: 10, failures: 30}, unready: null, ending: null}]} |
      if $change == null or .at < $change then . elif .at < $change + 10 then .pods[0] += {unready: $change, ending: ($change + 1)}
      else .pods = [{uid: "P", probe: {period: 10, failures: 30}, unready: .at, ending: null}] end' >"$work/looks.jsonl"
  }
  looks 1050 1380 1355
  jq -c '.[3].at = 1400 | .[4].at = 1401 | .[5].at = 1402' "$work/conversation.json" >"$work/later.json" && mv "$work/later.json" "$work/conversation.json"
  printf '[{"role":"architect","died":null},{"role":"implementer","died":"the launcher of pod x did not answer, so the daemon ended the pod"}]' >"$work/claims.json"
  printf '[{"at":900,"to":"A","key":"K","status":200,"text":"the plan"},{"at":1410,"to":"C","key":"W","status":200,"text":"a task waits","payload":{"kind":"task-waiting"}},{"at":1411,"to":"notifications.legion.x.worker","key":"E","status":200,"text":"x worker event","payload":{"kind":"end"}},{"at":1420,"to":"notifications.role.legion-x-x-1-architect","key":"U","status":200,"text":"catch-up on X-1","payload":{"kind":"catch-up"}},{"at":1430,"to":"A","key":"L","status":null,"text":"lost","payload":{"kind":"catch-up"}}]' >"$work/published.json"
  cp "$work/published.json" "$work/quiet.json"
  frozen_reading paused "$work" >"$work/run.json" && judge_frozen paused "$work/run.json"
  jq -c '. + [{at: 1400, to: "notifications.role.legion-x-controller", key: "M", status: 200, text: "the pod"}]' "$work/published.json" >"$work/later.json" && mv "$work/later.json" "$work/published.json"
  frozen_reading paused "$work" >"$work/run.json"
  says "somebody was told: controller: the pod" "$(judge_frozen paused "$work/run.json")"
  jq -c '. + [{at: 1400, to: "notifications.role.legion-x-controller", key: "M", status: 503, text: "the pod"}, {at: 1405, to: "notifications.role.legion-x-controller", key: "M", status: null, text: "the pod"}]' "$work/quiet.json" >"$work/published.json"
  frozen_reading paused "$work" >"$work/run.json"
  says "UNKNOWN a message has no answer yet: controller: the pod" "$(judge_frozen paused "$work/run.json")"
  jq -c '. + [{at: 1400, to: "A", key: "M", status: 200, text: "look", payload: {kind: "worker-died"}}]' "$work/quiet.json" >"$work/published.json"
  frozen_reading paused "$work" >"$work/run.json"
  says "somebody was told: architect: look" "$(judge_frozen paused "$work/run.json")"
  printf '[]' >"$work/published.json"
  frozen_reading paused "$work" >"$work/run.json"
  says "UNKNOWN nobody saw a message about the issue" "$(judge_frozen paused "$work/run.json")"
  jq -c '. + [{at: 1400, to: "C", key: "N", status: 200, text: "go on", payload: "go on"}]' "$work/quiet.json" >"$work/published.json"
  frozen_reading paused "$work" >"$work/run.json"
  says "somebody wrote to the agent: go on" "$(judge_frozen paused "$work/run.json")"
  cp "$work/quiet.json" "$work/published.json"
  jq -c 'select(.at < 1200 or .at > 1300)' "$work/looks.jsonl" >"$work/later.json" && mv "$work/later.json" "$work/looks.jsonl"
  frozen_reading paused "$work" >"$work/run.json"
  says "UNKNOWN nobody looked at the pod for 110 seconds" "$(judge_frozen paused "$work/run.json")"
  looks 1050 1380 null
  frozen_reading paused "$work" >"$work/run.json"
  says "Kubernetes did not mark the container as not ready" "$(judge_frozen paused "$work/run.json")"
  watched=1500
  frozen_reading paused "$work" >"$work/run.json"
  says "UNKNOWN nobody looked at the pod for 125 seconds" "$(judge_frozen paused "$work/run.json")"
  watched=''
  : >"$work/looks.jsonl"
  frozen_reading paused "$work" >"$work/run.json"
  says "UNKNOWN nobody looked at the pod" "$(judge_frozen paused "$work/run.json")"
  jq -cn '[{at: 1000, kind: "call", id: "1", name: "Bash", text: "mkfifo /tmp/agent-restart-call"}, {at: 1001, kind: "result", id: "1", name: "Bash", text: ""},
    {at: 1002.5, kind: "call", id: "2", name: "Read", text: "/tmp/agent-restart-call"}, {at: 1905, kind: "result", id: "2", name: "Read", text: "done"}]' >"$work/conversation.json"
  printf '{"pod":"P","process":[7],"launch":1,"task":"T","conversation":"C"}' >"$work/before.json"
  down_at=1002.5 up_at=1905
  looks 1003 1940 null && sed -i 's/"O"/"P"/' "$work/looks.jsonl"
  frozen_reading tool-call "$work" >"$work/run.json" && judge_frozen tool-call "$work/run.json"
  up_at=1890
  frozen_reading tool-call "$work" >"$work/run.json"
  says "UNKNOWN the fault held 887 seconds" "$(judge_frozen tool-call "$work/run.json")"
  jq -cn '[{at: 1000, kind: "call", id: "1", name: "Bash", text: ": agent-restart-call; for"}, {at: 1242, kind: "result", id: "1", name: "Bash", text: ([range(1001; 1241)] | map(tostring) | join("\n"))},
    {at: 1250, kind: "call", id: "3", name: "Bash", text: ": agent-restart-call; for"}, {at: 1492, kind: "result", id: "3", name: "Bash", text: ([range(1251; 1491)] | map(tostring) | join("\n"))}]' >"$work/conversation.json"
  printf '{"pod":"P","process":[7],"launch":1,"task":"T","conversation":"C"}' >"$work/before.json"
  down_at=1150 up_at=1300 heard_at=1250 met=2
  restart_reading "$work" >"$work/run.json" && judge_pod_restart daemon-cut "$work/run.json"
  up_at=1570
  jq -cn 'range(1153; 1570; 5) | {at: ., pods: (if . > 1300 and . < 1310 then ["D"] else [] end)}' >"$work/daemon.jsonl"
  frozen_reading no-daemon "$work" >"$work/run.json"
  says "UNKNOWN the daemon ran again" "$(judge_frozen no-daemon "$work/run.json")"
  jq -cn 'range(1153; 1450; 5) | {at: ., pods: []}' >"$work/daemon.jsonl"
  frozen_reading no-daemon "$work" >"$work/run.json"
  says "UNKNOWN nobody looked for the daemon for 122 seconds" "$(judge_frozen no-daemon "$work/run.json")"
  up_at=1300
  jq -c 'map(.name |= (strings | ascii_downcase))' "$work/conversation.json" >"$work/omp.json" && mv "$work/omp.json" "$work/conversation.json"
  restart_reading "$work" >"$work/run.json" && judge_pod_restart daemon-cut "$work/run.json"
  printf '{"task":"T","conversation":"C"}' >"$work/before.json"
  down_at=1020 up_at=1200 met=''
  jq -c 'map((.payload.reason? | strings) |= sub("Read$"; "bash"))' "$work/sent.json" >"$work/published.json"
  jq -cn '[{at: 1000, kind: "call", id: "2", name: "bash", text: ": agent-restart-call; sleep 3600"}, {at: 1124, kind: "result", id: "2", name: "bash", text: "[Command cancelled]\n"},
    {at: 1124, kind: "message", name: "developer", text: "its own"},
    {at: 1125, kind: "message", name: "", text: "A turn of yours was cancelled, because one call in it did not end: the tool call `$ : agent-restart-call; sleep 3600` (a tool)"},
    {at: 1130, kind: "call", id: "3", name: "bash", text: "for"}]' >"$work/conversation.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json" && judge_hung daemon-down "$work/run.json"
  jq -c '.[1].text = "[cancelled]\n"' "$work/conversation.json" >"$work/omp.json" && mv "$work/omp.json" "$work/conversation.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json" && judge_hung daemon-down "$work/run.json"
  jq -c 'map((.payload.reason? | strings) |= sub("bash$"; "a tool"))' "$work/published.json" >"$work/unnamed.json" && mv "$work/unnamed.json" "$work/published.json"
  hung_reading daemon-down implementer X-1 "$work" >"$work/run.json"
  says "the notice to the architect does not name bash" "$(judge_hung daemon-down "$work/run.json")"
  printf '[]' >"$work/published.json"
  jq -cn '[{at: 1000, kind: "call", id: "1", name: "eval", text: "agent-restart-call: agent()"}, {at: 1002, kind: "answer", text: "it runs"},
    {at: 1310, kind: "result", id: "1", name: "eval", text: "agent-restart-call done"}]' >"$work/conversation.json"
  hung_reading slow-subagent implementer X-1 "$work" >"$work/run.json" && judge_hung slow-subagent "$work/run.json"
  jq -c '.[2] |= (.at = 1121 | .text = "KeyboardInterrupt: Execution interrupted")' "$work/conversation.json" >"$work/cut.json" && mv "$work/cut.json" "$work/conversation.json"
  hung_reading slow-subagent implementer X-1 "$work" >"$work/run.json"
  says "a call that only took long was cancelled" "$(judge_hung slow-subagent "$work/run.json")"
  jq -cn '[{at: 1000, kind: "call", id: "1", name: "task", text: "{\"tasks\":[{\"name\":\"AgentRestartCall\"}]}"}, {at: 1001, kind: "result", id: "1", name: "task", text: "started"},
    {at: 1002, kind: "call", id: "2", name: "wait", text: "{\"i\":\"agent-restart-call\"}"}, {at: 1007, kind: "result", id: "2", name: "wait", text: "runs"},
    {at: 1008, kind: "call", id: "3", name: "wait", text: "{\"i\":\"agent-restart-call\"}"}, {at: 1248, kind: "result", id: "3", name: "wait", text: "runs"},
    {at: 1249, kind: "call", id: "4", name: "wait", text: "{\"i\":\"agent-restart-call\"}"}, {at: 1320, kind: "result", id: "4", name: "wait", text: "done"},
    {at: 1322, kind: "call", id: "5", name: "bash", text: "for"}]' >"$work/waits.json"
  cp "$work/waits.json" "$work/conversation.json"
  hung_reading slow-subagent implementer X-1 "$work" >"$work/run.json" && judge_hung slow-subagent "$work/run.json"
  hung_reading subagent-hangs implementer X-1 "$work" >"$work/run.json" && judge_hung subagent-hangs "$work/run.json"
  jq -c '[{at: 998, kind: "call", id: "0", name: "task", text: .[0].text}, {at: 998, kind: "result", id: "0", name: "task", text: "Missing `context`."}] + .' "$work/waits.json" >"$work/conversation.json"
  hung_reading slow-subagent implementer X-1 "$work" >"$work/run.json" && judge_hung slow-subagent "$work/run.json"
  printf '[{"at":1491,"to":"notifications.role.legion-x-x-1-architect","key":"W","status":200,"text":"message-refused on X-1","payload":{"kind":"message-refused","reason":"cancelled, because a call of its tool wait did not end within 8m0s"}}]' >"$work/published.json"
  jq -c '.[:5] + [{at: 1490, kind: "result", id: "3", name: "wait", text: "Operation aborted"},
    {at: 1490.5, kind: "message", name: "", text: "A turn of yours was cancelled, because one call in it did not end: the tool call `wait` (wait) did not end within 8m0s."},
    {at: 1495, kind: "call", id: "5", name: "bash", text: "for"}]' "$work/waits.json" >"$work/conversation.json"
  hung_reading subagent-hangs implementer X-1 "$work" >"$work/run.json" && judge_hung subagent-hangs "$work/run.json"
  hung_reading slow-subagent implementer X-1 "$work" >"$work/run.json"
  says "a call of wait for the subagent was cancelled" "$(judge_hung slow-subagent "$work/run.json")"
  jq -c '.[5].at = 1128 | .[6].at = 1128.5 | .[7].at = 1130' "$work/conversation.json" >"$work/short.json" && mv "$work/short.json" "$work/conversation.json"
  hung_reading subagent-hangs implementer X-1 "$work" >"$work/run.json"
  says "seconds, want 480 to 540" "$(judge_hung subagent-hangs "$work/run.json")"
  printf '[]' >"$work/published.json"
  jq -c '.[5].at = 1120 | .[6].at = 1121 | .[7].at = 1240 | .[8].at = 1322' "$work/waits.json" >"$work/conversation.json"
  hung_reading slow-subagent implementer X-1 "$work" >"$work/run.json"
  says "UNKNOWN no call of wait lasted longer than the limit of a tool call, 120 seconds" "$(judge_hung slow-subagent "$work/run.json")"
  jq -c '.[:2] + .[-1:]' "$work/waits.json" >"$work/conversation.json"
  hung_reading slow-subagent implementer X-1 "$work" >"$work/run.json"
  says "UNKNOWN the agent did not wait for its subagent with the tool wait" "$(judge_hung slow-subagent "$work/run.json")"
  jq -c '.[:-1]' "$work/waits.json" >"$work/conversation.json"
  hung_reading subagent-hangs implementer X-1 "$work" >"$work/run.json"
  says "the call was not answered" "$(judge_hung subagent-hangs "$work/run.json")"
  jq -cn '[{at: 1000, kind: "call", id: "1", name: "Bash", text: ": agent-restart-call; for"},
    {at: 1310, kind: "result", id: "1", name: "Bash", text: "[Command cancelled]\nis what the command printed"}]' >"$work/conversation.json"
  hung_reading own-deadline implementer X-1 "$work" >"$work/run.json" && judge_hung own-deadline "$work/run.json"
  printf '{"task":"T","conversation":"C","pod":"P","attempt":"T","launches":[1],"report":null}' >"$work/before.json"
  cp "$work/reported.json" "$work/work.json"
  printf '{"uid":"Q"}' >"$work/pod.json"
  jq -cn '[{at: 1000, kind: "call", id: "1", name: "bash", text: ": agent-restart-call; for"}, {at: 1021, kind: "result", id: "1", name: "bash", text: "[cancelled]\n1001"},
    {at: 1030, kind: "message", name: "", text: "A turn of yours was interrupted"}, {at: 1031, kind: "call", id: "2", name: "bash", text: "for"}]' >"$work/conversation.json"
  up_at=''
  restart_reading "$work" >"$work/run.json" && judge_pod_restart pod-ends "$work/run.json"
  jq -c '.[1].text = "1001"' "$work/conversation.json" >"$work/cut.json" && mv "$work/cut.json" "$work/conversation.json"
  restart_reading "$work" >"$work/run.json"
  says "does not name the command" "$(judge_pod_restart pod-ends "$work/run.json")"
}

self_test() {
  local faults=0
  local restart
  restart=$(self_test_restart) || restart='the judge of daemon-restart does not run'
  if [ -n "$restart" ]; then
    printf 'FAIL self-test of daemon-restart: %s\n' "$restart" >&2
    faults=1
  fi
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  local text='the agent legion-x-1-implementer is not saved: read-only store'
  good() {
    printf '{"agent":"legion-x-1-implementer","error":"read-only store","at":[100,128]}' >"$work/refused-short.json"
    printf '{"agent":"legion-x-1-implementer","error":"read-only store","at":[1000,1090,1178]}' >"$work/refused.json"
    printf '{"architect":[],"others":[]}' >"$work/told-short.json"
    printf '{"architect":[{"at":1065,"text":"%s"}],"others":[]}' "$text" >"$work/told.json"
  }
  # expect WANTED-WORDS [FILE CONTENT]...: the judge says the words, or nothing where they are empty.
  expect() {
    local said want=$1
    good
    shift
    while [ $# -gt 0 ]; do
      printf '%s' "$2" >"$work/$1"
      shift 2
    done
    said=$(judge "$work")
    if { [ -z "$want" ] && [ -n "$said" ]; } || [[ $said != *"$want"* ]]; then
      printf 'FAIL self-test, want "%s", got "%s"\n' "$want" "$said" >&2
      faults=1
    fi
  }
  expect ""
  expect "told 0 times" told.json '{"architect":[],"others":[]}'
  expect "told 2 times" told.json '{"architect":[{"at":1065,"text":"'"$text"'"},{"at":1067,"text":"'"$text"'"}],"others":[]}'
  expect "that lasted 30 seconds" told-short.json '{"architect":[{"at":101,"text":"'"$text"'"}],"others":[]}'
  expect "told 0 times" told-short.json '{"architect":[{"at":101,"text":"x"}],"others":[]}' told.json '{"architect":[{"at":101,"text":"x"}],"others":[]}'
  expect "somebody other than the architect was told: six agents" told.json '{"architect":[{"at":1065,"text":"'"$text"'"}],"others":["six agents"]}'
  expect "121 seconds after the first refusal" told.json '{"architect":[{"at":1121,"text":"'"$text"'"}],"others":[]}'
  expect "" told.json '{"architect":[{"at":1120,"text":"'"$text"'"}],"others":[]}'
  expect "31 seconds after the first refusal, want at least 60" told.json '{"architect":[{"at":1031,"text":"'"$text"'"}],"others":[]}'
  expect "" told.json '{"architect":[{"at":1060,"text":"'"$text"'"}],"others":[]}'
  expect "does not name the agent" told.json '{"architect":[{"at":1065,"text":"read-only store"}],"others":[]}'
  expect "does not give the word of the store" told.json '{"architect":[{"at":1065,"text":"legion-x-1-implementer"}],"others":[]}'
  expect "UNKNOWN the store refused no write in the 30 seconds" refused-short.json '{"agent":"a","error":"e","at":[]}'
  expect "UNKNOWN the store refused no write in the 3 minutes" refused.json '{"agent":"a","error":"e","at":[]}'
  expect "UNKNOWN the refusals lasted less" refused.json '{"agent":"a","error":"e","at":[1000,1040]}'
  expect "UNKNOWN the agent or the word" refused.json '{"agent":"a","at":[1000,1178]}'
  expect "UNKNOWN who was told" told.json '{"architect":[]}'
  expect "UNKNOWN who was told" told-short.json null
  local frozen
  frozen=$(self_test_frozen) || frozen='the judge of frozen-pod does not run'
  if [ -n "$frozen" ]; then
    printf 'FAIL self-test of frozen-pod: %s\n' "$frozen" >&2
    faults=1
  fi
  local hung
  hung=$(self_test_hung) || hung='the judge of hung-call does not run'
  if [ -n "$hung" ]; then
    printf 'FAIL self-test of hung-call: %s\n' "$hung" >&2
    faults=1
  fi
  local pods
  pods=$(self_test_pod_restart) || pods='the judge of daemon-restart on pods does not run'
  if [ -n "$pods" ]; then
    printf 'FAIL self-test of daemon-restart on pods: %s\n' "$pods" >&2
    faults=1
  fi
  local readings
  readings=$(self_test_readings) || readings='the readings cannot be joined'
  if [ -n "$readings" ]; then
    printf 'FAIL self-test of the readings: %s\n' "$readings" >&2
    faults=1
  fi
  self_test_begins "$work" || faults=1
  rm -rf "$work"
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

program='' case='' spec='' dir='' only=''
while [ $# -gt 0 ]; do
  case $1 in
    --self-test) self_test; exit ;;
    --runtime) runtime=$2; shift 2 ;;
    --config) config=$2; shift 2 ;;
    --program) program=$2; shift 2 ;;
    --case) case=$2; shift 2 ;;
    --spec-file) spec=$2; shift 2 ;;
    --run-dir) dir=$2; shift 2 ;;
    --run) only=$2; shift 2 ;;
    *) unknown "argument $1" ;;
  esac
done
on_staging=''
case $runtime:$case in
  pods:save-failure | tmux:daemon-restart) each='' ;;
  pods:frozen-pod) each=$runs on_staging=yes ;;
  pods:hung-call) each=$calls on_staging=yes ;;
  pods:daemon-restart) each=$restarts on_staging=yes ;;
  *) unknown "case '$case' with --runtime $runtime" ;;
esac
[ -n "$program" ] && [ -n "$dir" ] || unknown "--program and --run-dir are needed"
if [ -n "$on_staging" ]; then
  case $program in
    omp | claude-code) ;;
    *) unknown "the conversation of $program cannot be read, only those of omp and claude-code" ;;
  esac
  [ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
  if [ -z "$spec" ] && [ -n "$only" ]; then
    spec=$root/scripts/e2e/agent-restart-texts/$only.md
    [ "$program" != omp ] || spec=${spec%.md}-omp.md
  fi
else
  [ -x "${AGENT_RESTART_FAULT:-}" ] || unknown "AGENT_RESTART_FAULT names no executable"
fi
[ -r "$spec" ] || { [ -n "$on_staging" ] && [ -z "$only" ] && [ -z "$spec" ]; } || unknown "--spec-file names no file"
[ "$runtime" != tmux ] || [ -r "$config" ] || unknown "--runtime tmux needs --config, the legion.yaml of the daemon of this machine"

self_test >/dev/null || unknown "the judge does not see its own faults"
trap - EXIT

if [ -n "$each" ] && [ -z "$only" ]; then
  status=0 ran=''
  for run in $each; do
    said=0
    "$0" --program "$program" --case "$case" --run "$run" --spec-file "$spec" --run-dir "$dir/$run" || said=$?
    if [ "$said" = 3 ]; then
      printf 'skipped %s %s: the project cannot show it\n' "$program" "$run"
      continue
    fi
    ran=yes
    [ "$said" -le 3 ] || exit "$said"
    if [ "$said" = 1 ] || { [ "$said" != 0 ] && [ "$status" = 0 ]; }; then status=$said; fi
  done
  [ -n "$ran" ] || exit 3
  [ "$case" != frozen-pod ] || echo 'not shown: a sandbox frozen from outside, a launcher that never releases its lock, a pod or an agent that cannot start, a node that does not report, a suspended pod'
  exit "$status"
fi
what=$case
if [ -n "$each" ]; then
  what=$only
  [[ " $each " == *" $only "* ]] || unknown "run '$only'"
fi

runner() { bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir" "${@:2}"; }
fault() { env "$AGENT_RESTART_FAULT" "$1" "$what" "$issue"; }
works() {
  if [ "$role" = architect ]; then
    staging read agents >"$dir/agents.json" && jq -e 'any(.[]; .role == "architect")' "$dir/agents.json" >/dev/null
    return
  fi
  if [ -n "$on_staging" ]; then staging read work; else fault work; fi >"$dir/workflow.json" &&
    jq -e 'any(.attempts[]; .definition.role == "implementer" and (.launches | length) > 0 and .report == null)' "$dir/workflow.json" >/dev/null
}

# reached TEXT: the implementer's conversation holds the person's message TEXT now. A read that fails, or that does
# not end within 2 seconds, ends the run, and the exit starts the daemon again. The bound keeps the seconds between
# two looks under the 5 that the judge allows.
reached() {
  local status=0
  timeout -k 1 2 env "$AGENT_RESTART_FAULT" read "$case" "$issue" >"$dir/read-down.json" || status=$?
  case $status in
    0) ;;
    124 | 137) unknown "the read of the run did not end within 2 seconds while the daemon was down" ;;
    *) unknown "nobody can read the run while the daemon is down" ;;
  esac
  jq -e --arg text "$1" 'any(.heard[]?; contains($text))' "$dir/read-down.json" >/dev/null
}

# refuses SECONDS SUFFIX: the store refuses writes for so long, and two minutes later nobody can still be told of it.
refuses() {
  faulty=yes
  fault on || unknown "the fault did not start"
  sleep "$1"
  fault refused >"$dir/refused$2.json" || unknown "nobody can read what the store refused"
  fault off || unknown "the fault did not end"
  faulty=''
  works || unknown "the implementer ended its work during the fault"
  sleep 120
  fault told >"$dir/told$2.json" || unknown "nobody can read who was told"
}

staging() { env STAGING_RUN_MANIFEST="$dir/manifest.json" "$AGENT_STAGING" "$1" "$issue" "${@:2}"; }

# take READING... writes each reading to DIR/READING.json. A pod that just started cannot be read yet.
take() {
  local each end=$((SECONDS + 120))
  for each in "$@"; do
    until if [ "$each" = conversation ]; then staging read conversation "$role"; else staging read "$each"; fi >"$dir/$each.json"; do
      [ "$SECONDS" -lt "$end" ] || unknown "nobody can read '$each' of $issue"
      sleep 5
    done
  done
}

# talks SECONDS JQ: reads the conversation until JQ holds, and fails after SECONDS. A read may fail, since the pod may
# be gone.
talks() {
  local end=$((SECONDS + $1))
  while :; do
    if staging read conversation "$role" >"$dir/conversation.new" 2>"$dir/conversation.err" &&
      mv -- "$dir/conversation.new" "$dir/conversation.json" &&
      jq -e --arg run "$what" --arg word "$word" --argjson from "${down_at:-null}" --argjson to "${up_at:-null}" \
        "$talk $2" "$dir/conversation.json" >/dev/null; then return; fi
    [ "$SECONDS" -lt "$end" ] || return 1
    sleep 5
  done
}

# reported SECONDS: reads the work of the issue until the task of the implementer has a report, and fails after SECONDS.
reported() {
  local end=$((SECONDS + $1))
  until staging read work >"$dir/work.json" 2>/dev/null &&
    jq -e 'any(.attempts[]; .definition.role == "implementer" and .report != null)' "$dir/work.json" >/dev/null; do
    [ "$SECONDS" -lt "$end" ] || return 1
    sleep 20
  done
}

# order_daemon stop|start|restart: the exit of the script starts a daemon that is down.
order_daemon() {
  [ "$1" = start ] || down=yes
  staging "do" daemon "$1" || unknown "the daemon did not $1"
  [ "$1" = stop ] || down=''
}

fault_on() {
  faulty=yes
  staging on "$@" || unknown "the fault did not start"
}

# take_met: how many requests or connections the fault met so far. It is read before the fault ends.
take_met() { met=$(staging met | jq 'map(.requests) | add // 0') || unknown "nobody can read what the fault met"; }

fault_off() {
  staging off || unknown "the fault did not end"
  faulty=''
}

# knows_work writes the task and the conversation of the agent to before.json, and says whether both are known.
# shellcheck disable=SC2016
knows_work() {
  take work agents
  jq -n --arg role "$role" --arg issue "$issue" --slurpfile work "$dir/work.json" --slurpfile agents "$dir/agents.json" \
    "$talk"' {task: task($work[0]; $role; $issue), conversation: agent($agents[0]; $role).conversation}' >"$dir/before.json"
  jq -e 'all(.task, .conversation; (. // "") != "")' "$dir/before.json" >/dev/null
}

# hung does the run of $what. The longest limit is 8 minutes, and each call that only takes long answers within 6.
# shellcheck disable=SC2016
hung() {
  local until
  talks 1800 'place($run) != null' || unknown "the agent did not begin the call"
  # A new agent can begin the call before the launcher's state names its conversation.
  until=$((SECONDS + 60))
  until knows_work || [ "$SECONDS" -ge "$until" ]; do sleep 5; done
  if [ "$what" = daemon-down ]; then
    order_daemon stop
    down_at=$(date +%s.%N)
  fi
  talks 720 'any(.[]; cancels) or call($run).answered != null' || true
  if [ -n "$faulty" ]; then
    take_met
    fault_off
  fi
  if [ "$what" = daemon-down ]; then
    up_at=$(date +%s.%N)
    order_daemon start
  fi
  sleep 180
  take conversation published work agents
  keeps_task || unknown "the architect's plan replaced the task while its agent made the call, so run this again"
  hung_reading "$what" "$role" "$issue" "$dir" >"$dir/run.json" || unknown "the readings cannot be joined"
}

take_before() {
  take work agents pod
  jq -n --slurpfile work "$dir/work.json" --slurpfile agents "$dir/agents.json" --slurpfile pod "$dir/pod.json" \
    "$talk$state"' state($work[0]; $agents[0]; $pod[0])' >"$dir/before.json"
}

watches() {
  local end=$((SECONDS + $1)) at
  while :; do
    at=$(date +%s)
    ! staging read pods >"$dir/pods.json" || jq -c --argjson at "$at" '{at: $at, pods: .}' "$dir/pods.json" >>"$dir/looks.jsonl"
    watched=$(date +%s)
    if jq -es --slurpfile before "$dir/before.json" --argjson from "$down_at" "$2" "$dir/looks.jsonl" >/dev/null; then return; fi
    [ "$SECONDS" -lt "$end" ] || return 1
    sleep 5
  done
}

# shellcheck disable=SC2016
freezes() {
  local again=(conversation published work agents pod claims) end
  begins 'place($run) != null' "$([ "$what" = tool-call ] && echo 0 || echo 60)" || unknown "the agent did not begin its call"
  : >"$dir/looks.jsonl"
  case $what in
    paused)
      down_at=$(date +%s)
      staging "do" pause-pod >"$dir/paused.json" || unknown "the pod is not paused"
      if ! watches 1800 'last.pods | length > 0 and all(.uid != $before[0].pod)' ||
        ! talks 1200 'any(.[]; .at > $from and acts)'; then
        again=(published work pod claims)
      fi
      ;;
    tool-call)
      down_at=$(jq "$talk"' call("tool-call").began' "$dir/conversation.json")
      watches 1200 'last.at > $from + 920' || true
      talks 300 'call($run).answered != null' || true
      up_at=$(jq "$talk"' call("tool-call").answered' "$dir/conversation.json")
      ;;
    no-daemon)
      order_daemon stop
      down_at=$(date +%s)
      : >"$dir/daemon.jsonl"
      end=$((SECONDS + 420))
      until [ "$SECONDS" -ge "$end" ]; do
        watches 5 false || true
        ! staging read daemon-pods >"$dir/daemon.json" || jq -c --argjson at "$(date +%s)" '{at: $at, pods: .}' "$dir/daemon.json" >>"$dir/daemon.jsonl"
      done
      up_at=$(date +%s)
      staging "do" daemon start &
      while kill -0 $! 2>/dev/null; do watches 5 false || true; done
      wait $! || unknown "the daemon did not start"
      down=''
      watches 180 false || true
      ;;
  esac
  take "${again[@]}"
  frozen_reading "$what" "$dir" >"$dir/run.json" || unknown "the readings cannot be joined"
}

# restarts_daemon does the run of $what. Each command of Claude Code runs for 4 minutes, and each one of Oh My Pi for 100
# seconds. The fault begins while the first one runs, so that the message reaches the agent at its end, and a later one
# runs at the end of the fault.
# shellcheck disable=SC2016
restarts_daemon() {
  local end held=150
  if [ "$what" = pod-ends ]; then held=60; elif [ "$program" = omp ]; then held=50; fi
  begins 'commands != []' "$held" || unknown "the agent did not begin its command"
  if [ "$what" = pod-ends ]; then
    down_at=$(date +%s)
    staging "do" end-pod || unknown "the pod was not deleted"
    talks 1200 'any(.[]; .at > $from and acts)' || true
    reported 2400 || true
    take conversation work agents pod
    restart_reading "$dir" >"$dir/run.json" || unknown "the readings cannot be joined"
    return
  fi
  word="agent-restart-$RANDOM$RANDOM"
  down_at=$(date +%s)
  case $what in
    daemon-stops) order_daemon stop ;;
    daemon-cut) fault_on daemon refuse ;;
    daemon-rollout) order_daemon restart & ;;
  esac
  [ "$what" != daemon-rollout ] || down=yes
  staging "do" say "$word: this message needs no answer and no work. Go on with your task." "$role" || unknown "the message was not sent"
  end=$((SECONDS + 120))
  if talks 420 'any(.[]; .kind == "message" and (.text | contains($word)))'; then
    heard_at=$(date +%s)
    talks 120 'any(commands[]; .at > $from)' || true
  fi
  [ "$SECONDS" -ge "$end" ] || sleep $((end - SECONDS))
  case $what in
    daemon-stops) up_at=$(date +%s) && order_daemon start ;;
    daemon-cut)
      take_met
      up_at=$(date +%s)
      fault_off
      ;;
    daemon-rollout)
      wait $! || unknown "the daemon did not restart"
      down='' up_at=$(date +%s)
      ;;
  esac
  talks 600 '[.[] | select(.kind == "result") | .id] as $done | commands | all(.[] | select(.at <= $to); .id | IN($done[]))' || true
  [ -n "$heard_at" ] || ! talks 5 'any(.[]; .kind == "message" and (.text | contains($word)))' || heard_at=$(date +%s)
  sleep 60
  take conversation work agents pod
  restart_reading "$dir" >"$dir/run.json" || unknown "the readings cannot be joined"
}

# show prints the last messages that the daemon sent, with the answer of Envoy to each, since run.json has only those that
# Envoy took. Then it prints run.json, which the judge reads, or the last readings of a run that ended before it. Where a
# Job runs the script, its log is all that stays of DIR.
show() {
  [ ! -s "$dir/published.json" ] || jq -c '.[-10:][] | {at, to, status, text: (.text // "" | .[:120])}' "$dir/published.json"
  if [ -s "$dir/run.json" ]; then
    jq -c '.calls[]?.ticks |= {count: length, first: .[0], last: .[-1]}' "$dir/run.json"
    return
  fi
  [ ! -s "$dir/workflow.json" ] ||
    jq -c '.attempts[] | {role: .definition.role, launches: (.launches | length), reported: (.report != null)}' "$dir/workflow.json"
  [ ! -s "$dir/conversation.json" ] || jq -c '.[-5:][] | .text |= .[:200]' "$dir/conversation.json"
  [ ! -s "$dir/conversation.err" ] || tail -n 3 "$dir/conversation.err"
}

[ ! -e "$dir" ] || unknown "$dir is there already"
issue='' faulty='' down='' down_at='' up_at='' heard_at='' met='' word='' watched='' role=implementer
[ "$what" != architect-hangs ] || role=architect
finish() {
  trap '' INT TERM HUP
  trap - EXIT
  local status=$1
  [ -z "$on_staging" ] || show || true
  if [ -n "$sender" ]; then
    kill -TERM -- "-$sender" 2>/dev/null || :
    wait "$sender" 2>/dev/null || :
    kill -KILL -- "-$sender" 2>/dev/null || :
  fi
  if [ -n "$faulty" ] && ! if [ -n "$on_staging" ]; then staging off; else fault off; fi; then
    printf 'the fault is still on for %s\n' "$issue" >&2
  fi
  if [ -n "$down" ] && [ -n "$on_staging" ]; then
    staging "do" daemon start || printf 'the daemon of the project is still down\n' >&2
  elif [ -n "$down" ] && ! recover; then
    printf 'the daemon is still down or does not answer: start it with legion start --config %s\n' "$config" >&2
  fi
  if [ -n "$turn_dir" ]; then
    [ ! -d "$dir" ] || cp -- "$turn_dir/turn" "$dir/turn.txt" 2>/dev/null || true
    rm -rf -- "$turn_dir"
  fi
  if [ -e "$dir/manifest.json" ]; then
    # A signal can end staging-run.ts before it removes its lock, and each later command then fails.
    rmdir "$dir/.lock" 2>/dev/null || true
    timeout --signal=KILL 120 bun "$root/scripts/e2e/staging-run.ts" capture --run-dir "$dir" --label end >/dev/null ||
      rmdir "$dir/.lock" 2>/dev/null || true
    runner cleanup --abort || printf 'cleanup of the issue in %s failed\n' "$dir/manifest.json" >&2
  fi
  exit "$status"
}
trap 'finish $?' EXIT
# Without these, a signal can end bash before the EXIT trap has run, so the daemon stays down, and a Ctrl-C during a
# command that succeeds ends the script with 0. They call finish and not exit, since an exit in a signal's trap ends an
# EXIT trap that has just begun.
trap 'finish 129' HUP
trap 'finish 130' INT
trap 'finish 143' TERM
[ "$runtime" != tmux ] || restart_on_tmux

runner create --case "agent-restart-$program-$what" --spec-file "$spec" || unknown "the issue was not made"
issue=$(jq -er .issue "$dir/manifest.json") || unknown "the issue was not made"
if [ -n "$on_staging" ]; then
  take setting
  if ! jq -e --arg role "$role" '.acp_roles | index($role) != null' "$dir/setting.json" >/dev/null; then
    printf 'skipped %s %s: acp_roles of the project has no %s\n' "$program" "$what" "$role" >&2
    exit 3
  fi
  if [[ $case =~ ^(frozen-pod|hung-call)$ ]] && jq -e '.role_service == true' "$dir/setting.json" >/dev/null; then
    unknown "$program $what: role_service is true, so the daemon sends its notices over NATS, where nobody sees them"
  fi
  limits=$(jq -c '[.tool_call_limit_seconds, .model_call_limit_seconds, .wait_call_limit_seconds]' "$dir/setting.json")
  [ "$case" != hung-call ] || [ "$limits" = '[120,240,480]' ] ||
    unknown "$program $what: the limits of the deployment are $limits, want 120, 240 and 480 seconds"
  limit=$(jq '.tool_call_limit_seconds // 3600' "$dir/setting.json")
  if [ "$what" = tool-call ] && [ "$limit" -lt 960 ]; then
    printf 'skipped %s %s: the project cancels a tool call after %s seconds\n' "$program" "$what" "$limit" >&2
    exit 3
  fi
fi
# A fault of the model stands before the agent starts, so that no call of the model is ahead of it. Only a request that
# holds the answer of the first command meets it.
case $what in
  model-call-hangs) fault_on model hold --from pod --body agent-restart-ready-42 ;;
  slow-model) fault_on model delay:180 --from pod --body agent-restart-ready-42 ;;
esac
runner start || unknown "the issue was not started"
end=$((SECONDS + 3600))
until works; do
  [ "$SECONDS" -lt "$end" ] || unknown "no implementer started"
  sleep 5
done
if [ "$case" = frozen-pod ]; then
  freezes
  wrong=$(judge_frozen "$what" "$dir/run.json") || unknown "the observations cannot be read"
elif [ "$case" = hung-call ]; then
  hung
  wrong=$(judge_hung "$what" "$dir/run.json") || unknown "the observations cannot be read"
elif [ "$case" = daemon-restart ]; then
  restarts_daemon
  wrong=$(judge_pod_restart "$what" "$dir/run.json") || unknown "the observations cannot be read"
else
  refuses 30 -short
  refuses 180 ''
  wrong=$(judge "$dir") || unknown "the observations cannot be read"
fi
case $wrong in
  '') printf 'ok %s %s\n' "$program" "$what" ;;
  UNKNOWN*) unknown "$program $what: ${wrong#UNKNOWN }" ;;
  *)
    printf 'FAIL %s %s\n%s\n' "$program" "$what" "$wrong" >&2
    exit 1
    ;;
esac
