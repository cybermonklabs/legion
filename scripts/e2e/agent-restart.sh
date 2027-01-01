#!/usr/bin/env bash
# One case of "Legion notices that an agent is stuck" on staging, with a real agent.
#
#   agent-restart.sh --program NAME --case CASE --spec-file FILE --run-dir DIR
#   agent-restart.sh --runtime tmux --config LEGION_YAML --program NAME --case daemon-restart --spec-file FILE
#                    [--plan-file PLAN] [--start START] --run-dir DIR
#   agent-restart.sh --self-test
#
# CASE is:
#   daemon-restart  with --runtime tmux alone, where the daemon and its panes run on this machine: the daemon of
#                 LEGION_YAML is killed with SIGKILL while the implementer runs a command, a person's message goes to the
#                 implementer, and a minute after the kill the daemon starts again with `legion start`. FILE asks the
#                 implementer to run, as one tool call with a time limit of at least 480 seconds, `end=$(($(date +%s) +
#                 480)); while [ "$(date +%s)" -lt "$end" ]; do date +%s.%N >>{{TURN}}; sleep 1; done`, and then to
#                 report. The script puts a file of its own for {{TURN}}, in FILE and in PLAN. PLAN, when given, is
#                 the plan of the issue, and its task asks for the command instead of FILE. START, when given, is an
#                 absolute executable that starts the daemon again, in place of `legion start`, and returns within 5
#                 minutes; with it the daemon may take its socket from another process (LEGION_LISTEN_FD)
#   save-failure  the store that keeps the agent's conversation outside its pod refuses each write, first for
#                 30 seconds and then for 3 minutes, while the agent works. FILE asks for work of 15 minutes or more
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
# AGENT_RESTART_FAULT is an absolute executable of the staging environment. It is called as
#   FAULT on|off CASE ISSUE     starts or ends the fault: the store refuses each write of a conversation of ISSUE's
#                               agents, and every other request works
#   FAULT work CASE ISSUE       prints the answer of the staging Dispatch to GET /api/v2/issues/ISSUE/workflow
#   FAULT refused CASE ISSUE    prints {"agent": CLAIM, "error": TEXT, "at": [SECONDS...]}: the implementer's agent, and
#                               the store's word and the Unix time of each write that it refused since the last "on"
#   FAULT told CASE ISSUE       prints {"architect": [{"at": SECONDS, "text": TEXT}...], "others": [TEXT...]}: each
#                               notice about a conversation that is not saved, to the architect of ISSUE and to
#                               anybody else, the controller and people among them
#
# and in the case daemon-restart, with the same "work" call, as
#   FAULT read daemon-restart ISSUE   prints {"session": ID of the implementer's conversation, "heard": [TEXT...] of
#                               each person's message that this conversation holds}; it is called each second
#                               while the daemon is down and must end within 2 seconds there, so it reads the
#                               conversation that the agent program keeps on disk and never asks the daemon
# The person's own dispatch login sends the message, as in agent-stop.sh.
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
unknown() { printf 'UNKNOWN %s\n' "$*" >&2; exit 2; }

runtime=pods config='' down='' turn_dir='' port='' before='' start_file='' plan=''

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
# config nobody can read: its arguments, or the directory of a config that it names by a relative path.
one_daemon() {
  local start path i
  local -a argv
  start=$(start_of "$1")
  [ -n "$start" ] || return 0
  if ! mapfile -d '' -t argv 2>/dev/null <"/proc/$1/cmdline"; then
    [ "$(start_of "$1")" != "$start" ]
    return
  fi
  for ((i = 1; i < ${#argv[@]}; i++)); do
    case ${argv[i]} in
      --config) path=${argv[i + 1]:-} ;;
      --config=*) path=${argv[i]#--config=} ;;
      *) continue ;;
    esac
    if [[ $path != /* ]]; then
      if ! realpath -e -- "/proc/$1/cwd" >/dev/null 2>&1; then
        [ "$(start_of "$1")" != "$start" ]
        return
      fi
      path=/proc/$1/cwd/$path
    fi
    # A path that names no file now is not CONFIG, which does.
    if [ "$(realpath -e -- "$path" 2>/dev/null)" = "$2" ]; then
      printf '%s:%s\n' "$1" "$start"
      return 0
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
# directory and environment, in a session of its own, and writing where it wrote. With --start it runs that program
# instead, for 5 minutes at most. It is the one place that starts a daemon. Its success says only that the start
# began: ready says whether a new daemon of the config answers.
again() {
  if [ -n "$start_file" ]; then
    timeout -k 5 300 "$start_file" >>"$daemon_log" 2>&1 </dev/null
    return
  fi
  (cd "$daemon_dir" && exec env -i "${daemon_environ[@]}" setsid -f "$daemon_legion" "${daemon_argv[@]:1}" \
    >>"$daemon_log" 2>&1 </dev/null)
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
# replacement. A scan that is not whole starts nothing, since it may have missed a daemon that runs; it is tried for
# ten seconds.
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
          {pid: 30, start: 800, name: "claude", command: "claude"}, {pid: 20, start: 700, name: "legion", command: "legion worker-shim launcher"},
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
  local sender running
  local reported=false wrong
  local -a alive=()
  port=$(awk -F: '$1 == "port" { gsub(/[ "'\'']/, "", $2); print $2; exit }' "$config")
  [[ $port =~ ^[0-9]+$ ]] || unknown "$config names no port, so nobody can ask the daemon whether it answers"
  daemon_of "$config" >/dev/null || unknown "not one legiond of this machine runs with --config $config"
  text=$(cat "$spec")
  [ -z "$plan" ] || text+=$(cat "$plan")
  [[ $text == *'{{TURN}}'* ]] || unknown "$spec${plan:+ and $plan} name no {{TURN}}, so the implementer's command writes nowhere that the script reads"
  turn_dir=$(mktemp -d /tmp/agent-restart.XXXXXXXX)
  chmod 1777 "$turn_dir"
  scratch=$(mktemp -d)
  text=$(cat "$spec")
  printf '%s\n' "${text//'{{TURN}}'/$turn_dir/turn}" >"$scratch/spec.md"
  if [ -n "$plan" ]; then
    text=$(cat "$plan")
    printf '%s\n' "${text//'{{TURN}}'/$turn_dir/turn}" >"$scratch/plan.md"
  fi
  runner create --case "agent-restart-$program-$case" --spec-file "$scratch/spec.md" ${plan:+--plan-file "$scratch/plan.md"} ||
    unknown "the issue was not made"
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
  if [ -z "$start_file" ]; then
    [ -x "$daemon_legion" ] || unknown "there is no legion beside $daemon_exe to start the daemon again"
    for each in "${daemon_environ[@]}"; do
      [[ $each != LEGION_LISTEN_FD=* ]] ||
        unknown "the daemon took its socket from another process (LEGION_LISTEN_FD), which this script cannot give a new daemon; name a --start program that can"
    done
  fi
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
  (timeout -k 5 30 dispatch send-to-agent --session "$session" --delivery aside --body "$text" >"$dir/sent.txt" 2>&1 &&
    date +%s.%N >"$dir/sent.at") &
  sender=$!
  # Until a minute after the kill, one look each second, and a read until the message has reached the agent.
  while awk -v k="$killed" -v n="$(date +%s.%N)" 'BEGIN { exit !(n < k + 60) }'; do
    look
    [ -n "$sent" ] || [ ! -s "$dir/sent.at" ] || sent=$(<"$dir/sent.at")
    if [ -n "$sent" ] && [ -z "$received" ] && reached "$text"; then received=$(date +%s.%N); fi
    sleep 1
  done
  wait "$sender" || :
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
  rm -rf "$work"
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

program='' case='' spec='' dir=''
while [ $# -gt 0 ]; do
  case $1 in
    --self-test) self_test; exit ;;
    --runtime) runtime=$2; shift 2 ;;
    --config) config=$2; shift 2 ;;
    --program) program=$2; shift 2 ;;
    --case) case=$2; shift 2 ;;
    --spec-file) spec=$2; shift 2 ;;
    --plan-file) plan=$2; shift 2 ;;
    --start) start_file=$2; shift 2 ;;
    --run-dir) dir=$2; shift 2 ;;
    *) unknown "argument $1" ;;
  esac
done
case $runtime:$case in pods:save-failure | tmux:daemon-restart) ;; *) unknown "case '$case' with --runtime $runtime" ;; esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
[ -x "${AGENT_RESTART_FAULT:-}" ] || unknown "AGENT_RESTART_FAULT names no executable"
[ "$runtime" != tmux ] || [ -r "$config" ] || unknown "--runtime tmux needs --config, the legion.yaml of the daemon of this machine"
[ -z "$start_file$plan" ] || [ "$runtime:$case" = tmux:daemon-restart ] || unknown "--start and --plan-file belong to the case daemon-restart"
[ -z "$start_file" ] || [[ $start_file == /* && -x $start_file ]] || unknown "--start names no absolute executable"
[ -z "$plan" ] || [ -r "$plan" ] || unknown "--plan-file names no file that can be read"

self_test >/dev/null || unknown "the judge does not see its own faults"
trap - EXIT

runner() { bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir" "${@:2}"; }
fault() { env "$AGENT_RESTART_FAULT" "$1" "$case" "$issue"; }
works() { fault work >"$dir/workflow.json" && jq -e 'any(.attempts[]; .definition.role == "implementer" and (.launches | length) > 0 and .report == null)' "$dir/workflow.json" >/dev/null; }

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

[ ! -e "$dir" ] || unknown "$dir is there already"
issue='' faulty=''
finish() {
  local status=$?
  trap '' INT TERM HUP
  if [ -n "$faulty" ] && ! fault off; then printf 'the fault is still on for %s\n' "$issue" >&2; fi
  if [ -n "$down" ] && ! recover; then
    printf 'the daemon is still down or does not answer: start it with legion start --config %s\n' "$config" >&2
  fi
  if [ -n "$turn_dir" ]; then
    [ ! -d "$dir" ] || cp -- "$turn_dir/turn" "$dir/turn.txt" 2>/dev/null || true
    rm -rf -- "$turn_dir"
  fi
  if [ -e "$dir/manifest.json" ]; then
    runner capture --label end >/dev/null || true
    runner cleanup --abort || printf 'cleanup of the issue in %s failed\n' "$dir/manifest.json" >&2
  fi
  exit "$status"
}
trap finish EXIT
[ "$runtime" != tmux ] || restart_on_tmux

runner create --case "agent-restart-$program-$case" --spec-file "$spec" || unknown "the issue was not made"
issue=$(jq -er .issue "$dir/manifest.json") || unknown "the issue was not made"
runner start || unknown "the issue was not started"
end=$((SECONDS + 3600))
until works; do
  [ "$SECONDS" -lt "$end" ] || unknown "no implementer started"
  sleep 5
done
refuses 30 -short
refuses 180 ''

wrong=$(judge "$dir") || unknown "the observations cannot be read"
case $wrong in
  '') printf 'ok %s %s\n' "$program" "$case" ;;
  UNKNOWN*) unknown "$program $case: ${wrong#UNKNOWN }" ;;
  *)
    printf 'FAIL %s %s\n%s\n' "$program" "$case" "$wrong" >&2
    exit 1
    ;;
esac
