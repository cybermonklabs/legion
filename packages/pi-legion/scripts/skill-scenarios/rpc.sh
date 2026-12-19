# shellcheck shell=bash
# The run's RPC session (launch_rpc), which rig.sh and rig.test.ts's rpcRun both source: the
# label's Oh My Pi in RPC mode, the prompts the rig sends it, and the facts its run ends on.
# rpc-sent.jsonl holds each command sent and rpc-events.jsonl each frame Oh My Pi printed, each line
# `{at, ms, sent|got}`, `ms` its epoch milliseconds, and rpc.jsonl both in time order once the
# session ends.
#
# What it takes from the script that sources it: R, the run's directory; pin and pin_sha256, the
# label's Oh My Pi and the sha256 of its release archive (rig.sh's load_label); omp_pid and rpc_fd,
# which launch_rpc sets and rpc_end clears; rig.sh's fail and rig_omp, with the pinned_omp and
# pinned_omp_sha256 it calls and the work directory the latter keeps its answer in (work); and
# scripts/e2e/lib/rig.sh's start_process and stop_tree; and LEGION_PROOF_DEADLINE_MS, epoch
# milliseconds, the one deadline the caller sets (rig.sh's run_deadline), which rpc_ready waits
# until. A test sets rpc_poll again after it sources this file. rpc_cwd, empty unless the caller
# sets it, is the directory Oh My Pi runs in in place of $R/cwd: an owner-cases run's case checkout
# (owner-cases.sh owner_cases_session).
# rpc_session, empty unless the caller sets it, is the id Oh My Pi starts its session under
# (`--session-id`) in place of one it makes: an owner-cases run's replay's session, whose reads of
# itself the replay's Dispatch answers. rpc_sessions, empty unless the caller sets it, is the
# directory Oh My Pi keeps its session in (`--session-dir`) in place of $R/sessions: an owner-cases
# question turn's, the owner's run's sessions/, where Oh My Pi finds the owner's transcript under
# rpc_session and resumes it.
# A controller sets rpc_reports_activity=0 in its run; other claims report activity.
# rpc_part_done, empty unless the caller sets it, is a command, as a bash array, that exits 0 once
# the planning part of a notice-started turn is done, 1 while it is not, and at each look prints
# where the part ends: an owner-cases owner's check that each planned issue made its act, which
# prints the lines of the run's records that are the part's (owner-cases.sh owner_cases_session,
# acts-made.ts). launch_rpc ends that turn there (rpc_part), and keeps what the look that ended the
# part printed.
# rpc_notice_publish, empty unless the caller sets it, is a command, as a bash array, that launch_rpc
# runs in the background after the stand-in's claims/ready and reaps at the session's end
# (rpc_notice_pid): an owner-cases owner's publish of its catch-up to its role topic, retried until
# the owner holds the role, so the card reaches it live with no kept_at, as a head daemon's wake
# does (owner-cases.sh owner_cases_publish_notice). It runs while launch_rpc waits for the notice
# turn that card starts, and each look at the run's end reads its exit: a failure fails the run at
# once, naming its log (rpc_notice_check).

# launch_rpc's clock: the most seconds between two looks at a run's end (a turn's agent_end wakes
# the look sooner, rpc_rest).
rpc_poll=10
# The directory Oh My Pi runs in, when it is not $R/cwd, the id of its session, when it does not
# make one, and the directory of its session, when it is not $R/sessions (the header).
rpc_cwd=''
rpc_session=''
rpc_sessions=''
rpc_reports_activity=1
rpc_part_done=()
rpc_notice_publish=()
rpc_notice_pid=''
# The rig's end of $R/rpc.wake, which launch_rpc opens and rpc_end closes (rpc_rest).
rpc_wake=''

# rpc_now prints the time now as `<UTC instant, microseconds> <epoch milliseconds>`.
rpc_now() {
  local t=$EPOCHREALTIME
  local s=${t%.*} u=${t#*.}
  printf '%(%Y-%m-%dT%H:%M:%S)T.%sZ %s\n' "$s" "$u" "$s${u:0:3}"
}

# rpc_send COMMAND writes one RPC command to the session's stdin and records it.
rpc_send() {
  local now
  now=$(rpc_now)
  printf '%s\n' "$1" >&"$rpc_fd"
  printf '{"at":"%s","ms":%s,"sent":%s}\n' "${now% *}" "${now#* }" "$1" >>"$R/rpc-sent.jsonl"
}

# rpc_answer ID FIELD prints FIELD of the session's response to the command ID, waiting up to 30 s,
# or nothing when none came.
rpc_answer() {
  local i answer
  for ((i = 0; i < 120; i++)); do
    answer=$(jq -rs --arg id "$1" --arg field "$2" \
      '[.[] | .got | objects | select(.type == "response" and .id == $id)] | last
       | if . == null then "" else (getpath($field | split(".")) | tostring) end' "$R/rpc-events.jsonl")
    [ -z "$answer" ] || break
    sleep 0.25
  done
  printf '%s\n' "$answer"
}

# rpc_state prints get_state's isStreaming, true or false, or `unanswered`.
rpc_state() {
  local id=state-${EPOCHREALTIME/./} answer
  rpc_send "$(jq -cn --arg id "$id" '{type: "get_state", id: $id}')"
  answer=$(rpc_answer "$id" data.isStreaming)
  printf '%s\n' "${answer:-unanswered}"
}

# rpc_ms is the jq definition of an instant's epoch milliseconds, for the stand-in's `at`.
rpc_ms='def ms: capture("^(?<s>[^.Z]+)(\\.(?<f>[0-9]+))?Z$") | ((.s + "Z") | fromdateiso8601) * 1000 + ((.f // "") + "000" | .[0:3] | tonumber);'

# rpc_turn SINCE prints `<state> <agent_end ms> <agent_start ms>` and, for a fresh end that has
# more work, `awaitingAsyncWork` or `willContinue` from that end. The state is none (no turn yet),
# running (agent_start last), ended (agent_end last, with both frames at or after SINCE in epoch
# milliseconds), or before (its last turn ran before SINCE).
rpc_turn() {
  jq -rs --argjson since "$1" '
    [.[] | select((.got | type) == "object" and (.got.type == "agent_start" or .got.type == "agent_end"))] as $turns
    | ($turns | last) as $last | ([$turns[] | select(.got.type == "agent_start")] | last) as $start
    | if $last == null then "none 0 0"
      elif $last.got.type == "agent_start" then "running 0 \($start.ms)"
      elif $last.ms >= $since and $start.ms >= $since then
        "ended \($last.ms) \($start.ms)" +
        (if $last.got.awaitingAsyncWork == true then " awaitingAsyncWork"
         elif $last.got.willContinue == true then " willContinue"
         else "" end)
      else "before \($last.ms) \($start.ms // 0)" end' "$R/rpc-events.jsonl"
}

# rpc_activity AFTER prints the session's newest claims/activity report in the stand-in's log at or
# after AFTER (epoch milliseconds) as `<running> <nextReminderAt or null> <kinds, comma-separated>`,
# or `none`.
rpc_activity() {
  [ -f "$evidence/daemon.log" ] || { echo none && return 0; }
  jq -rRs --argjson after "$1" "$rpc_ms"'
    [split("\n")[] | select(. != "") | fromjson? | objects
     | select(.path == "/legion/v1/claims/activity" and (.body | type) == "object" and (.at | ms) >= $after)] | last
    | if . == null then "none"
      else "\(.body.backgroundWork.running) \(.body.phase.nextReminderAt // "null") \((.body.backgroundWork.kinds // []) | join(", "))" end' \
    "$evidence/daemon.log"
}

# rpc_settled SINCE [EPOCH_DEADLINE] succeeds when the last turn began and ended at or after
# SINCE, ended before EPOCH_DEADLINE if given, and get_state says no turn runs. For a claim
# that reports activity, the newest report since the turn began must say no background work
# runs and name no reminder. The plugin reports at session_stop, before agent_end.
# For a claim that sends no activity report, the latest end must be terminal.
rpc_settled() {
  local state ended started continuation activity
  read -r state ended started continuation < <(rpc_turn "$1")
  [ "$state" = ended ] || return 1
  [ -z "${2:-}" ] || [ "$ended" -lt "$2" ] || return 1
  [ "$(rpc_state)" = false ] || return 1
  if [ "$rpc_reports_activity" = 0 ]; then
    [ -z "$continuation" ]
    return
  fi
  activity=$(rpc_activity "$started")
  [[ $activity == "false null"* ]]
}

# rpc_ready waits until LEGION_PROOF_DEADLINE_MS for the stand-in's log to show the claim's
# claims/ready. It fails when Oh My Pi exits first, and at the deadline, naming what it waited for.
rpc_ready() {
  local now left
  [[ ${LEGION_PROOF_DEADLINE_MS:-} =~ ^[1-9][0-9]*$ ]] ||
    fail "rpc_ready needs LEGION_PROOF_DEADLINE_MS, epoch milliseconds, not '${LEGION_PROOF_DEADLINE_MS:-}'"
  while :; do
    [ -f "$evidence/daemon.log" ] &&
      jq -e -s 'any(.[]; .path == "/legion/v1/claims/ready" and .status < 300)' "$evidence/daemon.log" >/dev/null 2>&1 && return 0
    kill -0 "$omp_pid" 2>/dev/null || fail "Oh My Pi exited before its claim was ready; see $R/omp-stderr.txt"
    now=$(rpc_now)
    left=$((LEGION_PROOF_DEADLINE_MS - ${now#* }))
    [ "$left" -gt 0 ] ||
      fail "the session's claim was not ready by LEGION_PROOF_DEADLINE_MS ($LEGION_PROOF_DEADLINE_MS): $evidence/daemon.log holds no claims/ready; see $R/omp-stderr.txt"
    [ "$left" -lt 500 ] || left=500
    sleep "$(printf '%d.%03d' "$((left / 1000))" "$((left % 1000))")"
  done
}

# rpc_rest waits for the next turn's end, and rpc_poll seconds at most: the frame loop writes one
# byte to $R/rpc.wake once each agent_end frame's line is in rpc-events.jsonl, so the look at a
# run's end that follows comes as the turn ends rather than up to rpc_poll after it. A byte an
# earlier end left costs one look more, no more. rpc_poll stays the bound for what no frame
# announces: a get_state that still says a turn runs, or a frame the loop's match misses.
rpc_rest() {
  read -r -t "$rpc_poll" -N 1 -u "$rpc_wake" _ || :
}

# rpc_prompt FILE DEADLINE sends FILE's text, unchanged, as one RPC prompt. A prompt Oh My Pi
# refuses while a turn runs is sent again once get_state answers that none runs, looked at as each
# turn ends and every rpc_poll seconds at most (rpc_rest); past DEADLINE (bash's SECONDS) it fails.
rpc_prompt() {
  local id answer
  while :; do
    id=prompt-${EPOCHREALTIME/./}
    rpc_send "$(jq -cn --arg id "$id" --rawfile message "$1" '{type: "prompt", id: $id, message: $message}')"
    answer=$(rpc_answer "$id" success)
    case $answer in
    true) return 0 ;;
    false) ;;
    *) fail "Oh My Pi did not answer the prompt of $1 within 30 s; see $R/rpc-events.jsonl" ;;
    esac
    while [ "$(rpc_state)" != false ]; do
      [ "$SECONDS" -lt "$2" ] || return 1
      rpc_rest
    done
  done
}

# rpc_wait SINCE DEADLINE [epoch-ms] looks for settlement as each turn ends, and every rpc_poll
# seconds at most (rpc_rest). DEADLINE uses Bash's SECONDS unless marked epoch-ms, in which case
# the recorded agent_end must precede it.
rpc_wait() {
  local end_before='' now
  [ "${3:-}" != epoch-ms ] || end_before=$2
  while :; do
    rpc_settled "$1" "$end_before" && return 0
    if [ -n "$end_before" ]; then
      now=$(rpc_now)
      [ "${now#* }" -lt "$end_before" ] || return 1
    fi
    kill -0 "$omp_pid" 2>/dev/null || fail "Oh My Pi exited before the run ended; see $R/omp-stderr.txt"
    rpc_notice_check
    [ -n "$end_before" ] || [ "$SECONDS" -lt "$2" ] || return 1
    rpc_rest
  done
}

# rpc_abort sends Oh My Pi's RPC abort, which ends the turn that runs, as rpc_prompt sends a
# prompt: through the session's stdin, recorded in rpc-sent.jsonl.
rpc_abort() {
  rpc_send "$(jq -cn --arg id "abort-${EPOCHREALTIME/./}" '{type: "abort", id: $id}')"
}

# rpc_part_look runs rpc_part_done once, sets rpc_part_mark (rpc_part's own) to what it printed,
# and answers its exit: 0 where the part is done, 1 where it is not. A check that exits otherwise
# fails the run, naming it.
rpc_part_look() {
  local status=0
  rpc_part_mark=$("${rpc_part_done[@]}") || status=$?
  case $status in
  0 | 1) return "$status" ;;
  *) fail "the check of the planning part's end, ${rpc_part_done[*]}, exited $status" ;;
  esac
}

# rpc_part_end WHY writes where the planning part ended: part-end.json, what the look that ended
# it printed (rpc_part_mark, rpc_part's own), and part-ended.txt, one line, rpc_now's time and WHY.
# Each write is checked: rpc_part runs in launch_rpc's `if`, where `set -e` stops nothing, and a run
# that goes on with no part-ended.txt is scored on every write its owner made, its answer to the
# question among them (run-files.ts partEndOf).
rpc_part_end() {
  printf '%s\n' "$rpc_part_mark" >"$R/part-end.json" || fail "could not write $R/part-end.json"
  printf '%s %s\n' "$(rpc_now)" "$1" >"$R/part-ended.txt" || fail "could not write $R/part-ended.txt"
}

# rpc_part SINCE DEADLINE checks the notice-started turn's acts first at each look, as each turn
# ends and every rpc_poll seconds at most (rpc_rest). Once a look finds them made, it writes the
# part's end before aborting or waiting, so the cut survives a session that does not settle before
# its bound. If the turn settles without that look finding every act, one final look reads its
# final records: acts made since the last look still end the part as made; otherwise the turn's
# end does. Before either event a deadline writes no cut.
rpc_part() {
  local rpc_part_mark=''
  while :; do
    if rpc_part_look; then
      rpc_part_end 'each act of the case was made'
      rpc_settled "$1" || {
        rpc_abort
        rpc_wait "$1" "$2"
      }
      return
    fi
    if rpc_settled "$1"; then
      if rpc_part_look; then
        rpc_part_end 'each act of the case was made'
      else
        rpc_part_end 'the turn ended'
      fi
      return 0
    fi
    kill -0 "$omp_pid" 2>/dev/null || fail "Oh My Pi exited before the run ended; see $R/omp-stderr.txt"
    rpc_notice_check
    [ "$SECONDS" -lt "$2" ] || return 1
    rpc_rest
  done
}

# rpc_notice_check reads the background catch-up publisher's end (rpc_notice_pid), where one ran
# and has exited: one that published exits 0 and is reaped, and one that failed fails the run at
# once, naming its log, since the owner then gets no catch-up and no turn of it could start before
# the run's bound. A publisher that still runs is left to run.
rpc_notice_check() {
  local status=0
  [ -n "$rpc_notice_pid" ] || return 0
  ! kill -0 "$rpc_notice_pid" 2>/dev/null || return 0
  wait "$rpc_notice_pid" 2>/dev/null || status=$?
  rpc_notice_pid=''
  [ "$status" = 0 ] || fail "the owner's catch-up publisher exited $status; see $evidence/logs/notice.log"
}

# rpc_reminders prints how many reminders of Legion's the session's transcripts hold
# (`legion-phase-reminder` messages), in the directory Oh My Pi keeps its session in (launch_rpc's
# --session-dir): rpc_sessions when it is set, else the run's sessions/. An owner-cases question
# turn's is the owner's run's sessions/, whose transcript it resumes, so its count holds the owner's
# reminders and its own.
rpc_reminders() {
  find "${rpc_sessions:-$R/sessions}" -name '*.jsonl' -type f -exec cat {} + 2>/dev/null |
    jq -R 'fromjson? | objects | select(.customType == "legion-phase-reminder")' | jq -s length
}

# rpc_bound BOUND SINCE [EPOCH_DEADLINE] ends a run at its bound: held.txt says what held it
# and out.txt ends exit=bound.
rpc_bound() {
  local state ended started continuation activity running at kinds reason
  read -r state ended started continuation < <(rpc_turn "$2")
  activity=none
  if [ "$rpc_reports_activity" != 0 ] && [ "$state" != none ]; then
    activity=$(rpc_activity "$started")
  fi
  read -r running at kinds <<<"$activity"
  if [ -n "${3:-}" ] && [ "$state" = ended ] && [ "$ended" -ge "$3" ]; then
    reason="the turn ended at or after the deadline"
  elif [ "$state" = running ] || [ "$(rpc_state)" = true ]; then
    reason="a turn running"
  elif [ "$running" = true ]; then
    reason="background work running: ${kinds:-of no kind it names}"
  elif [ -n "${at:-}" ] && [ "$at" != null ]; then
    reason="a reminder armed for $at, after $(rpc_reminders) reminders"
  elif [ "$state" = none ] || [ "$state" = before ]; then
    reason="no turn started"
  elif [ "$rpc_reports_activity" = 0 ]; then
    case $continuation in
    willContinue) reason="Oh My Pi said it would continue after agent_end" ;;
    awaitingAsyncWork) reason="Oh My Pi was waiting for async work after agent_end" ;;
    *) reason="get_state did not confirm the session was idle" ;;
    esac
  else
    reason="no activity report of the session since its turn began"
  fi
  printf 'the run did not end within %s seconds: %s\n' "$1" "$reason" >"$R/held.txt"
  echo exit=bound >>"$R/out.txt"
  rpc_end
}

# rpc_end closes the session's stdin, waits up to 15 s for Oh My Pi to exit, stops what is left,
# removes $R/rpc.wake, and writes rpc.jsonl.
rpc_end() {
  local i
  [ -z "$rpc_fd" ] || { exec {rpc_fd}>&- && rpc_fd=''; }
  for ((i = 0; i < 30; i++)); do
    kill -0 "$omp_pid" 2>/dev/null || break
    sleep 0.5
  done
  stop_tree "$omp_pid" || true
  wait "$omp_pid" 2>/dev/null || true
  omp_pid=''
  # The background notice publisher (rpc_notice_publish), where one ran: it has usually published
  # and exited long before now, but a run that ended before the owner held its role leaves it still
  # polling.
  [ -z "$rpc_notice_pid" ] || { stop_tree "$rpc_notice_pid" || true; wait "$rpc_notice_pid" 2>/dev/null || true; rpc_notice_pid=''; }
  # The frame loop went with Oh My Pi, so nothing writes the wake FIFO any more, and only the rig
  # read it: a run's pack would name the FIFO as an entry it leaves out.
  [ -z "$rpc_wake" ] || { exec {rpc_wake}>&- && rpc_wake=''; }
  rm -f "$R/rpc.wake"
  jq -cs 'sort_by(.ms)[]' "$R/rpc-sent.jsonl" "$R/rpc-events.jsonl" >"$R/rpc.jsonl"
}

# launch_rpc BOUND [START...] -- [THEN...] runs the label's Oh My Pi as the runtime starts a
# pane: `--model @default --mode rpc --append-system-prompt $R/system-prompt.md`, with the run's
# --session-dir (rpc_sessions when it is set, and `--session-id $rpc_session` when that is set),
# in $R/cwd (rpc_cwd when it is set) under $R/pane.env alone. The pane's variables reach Oh My Pi
# through the launch file's environment, never through process arguments: an owner's pane can carry
# the launch answer's NATS URL, including a credential. The file starts itself again with an empty
# environment, exports each pane line, and execs Oh My Pi with the pane's lines as its whole
# environment. The frame loop takes TZ=UTC for itself alone. Once the stand-in's log shows
# claims/ready, it sends each START file's text as one RPC prompt, and then each THEN file's once
# the turn before it ended.
# A run with no start task waits for a notice turn, and with rpc_part_done set ends that turn at
# the end of its planning part (rpc_part) before the THEN files. Each turn has BOUND seconds. Its
# last out.txt line is `exit=0` once the last turn ended, or `exit=bound` (rpc_bound).
launch_rpc() {
  local bound=$1 starts=() thens=() omp file since launched session=''
  local -x TZ=UTC
  shift
  while [ $# -gt 0 ] && [ "$1" != -- ]; do
    starts+=("$1")
    shift
  done
  [ $# = 0 ] || shift
  thens=("$@")
  omp=$(rig_omp "$pin" "$pin_sha256") || exit 1
  [ -z "${rpc_session:-}" ] || session=" --session-id $(printf %q "$rpc_session")"
  : >"$R/rpc-events.jsonl"
  : >"$R/rpc-sent.jsonl"
  : >"$R/out.txt"
  rm -f "$R/rpc.in" "$R/rpc.wake"
  # The session's stdin carries every prompt the rig sends; it is its owner's alone, as the pane is.
  mkfifo -m 0600 "$R/rpc.in"
  # The rig's end of the session's stdin. Every child inherits it, so the script closes it first:
  # while any process held it open, rpc_end's close would give Oh My Pi no end of input, and it
  # would be killed rather than exit.
  exec {rpc_fd}<>"$R/rpc.in"
  # The frame loop's word to rpc_rest that a turn ended. The rig holds it open for reading and
  # writing, so the loop's open never waits for a reader and a byte no look took yet waits in it;
  # the launch file closes the rig's copy, which nothing of the session needs.
  mkfifo -m 0600 "$R/rpc.wake"
  exec {rpc_wake}<>"$R/rpc.wake"
  cat >"$R/launch-rpc.sh" <<EOF
#!/usr/bin/env bash
[ "\${1:-}" = clean ] || exec env -i "\$BASH" "\$0" clean
exec $rpc_fd>&- $rpc_wake>&-
cd $(printf %q "${rpc_cwd:-$R/cwd}") || exit 1
export -n PWD OLDPWD
mapfile -t vars <$(printf %q "$R/pane.env")
for var in "\${vars[@]}"; do export "\$var"; done
{ exec env -u SHLVL $(printf %q "$omp") --model @default --mode rpc --append-system-prompt $(printf %q "$R/system-prompt.md") \
  --session-dir $(printf %q "${rpc_sessions:-$R/sessions}")$session; } <$(printf %q "$R/rpc.in") 2>>$(printf %q "$R/omp-stderr.txt") |
  {
    export TZ=UTC
    while IFS= read -r frame || [ -n "\$frame" ]; do
      [ -n "\$frame" ] || continue
      t=\$EPOCHREALTIME s=\${t%.*} u=\${t#*.}
      case \$frame in '{'*) ;; *) frame=\$(jq -Rn --arg f "\$frame" '\$f') ;; esac
      printf '{"at":"%(%Y-%m-%dT%H:%M:%S)T.%sZ","ms":%s,"got":%s}\n' "\$s" "\$u" "\$s\${u:0:3}" "\$frame"
      # A turn's end, once its line is in the file, wakes the rig's look at it (rpc_rest).
      case \$frame in *'"type":"agent_end"'*) printf . >&3 ;; esac
    done
  } >>$(printf %q "$R/rpc-events.jsonl") 3>$(printf %q "$R/rpc.wake")
EOF
  launched=$(rpc_now)
  launched=${launched#* }
  # controller_session uses the actual launch clock, not the time spent preparing the pane.
  if [ "$rpc_reports_activity" = 0 ]; then
    # Read by controller_session in rig.sh through its local Bash scope.
    # shellcheck disable=SC2034
    rpc_controller_started_ms=$launched
  fi
  start_process omp bash "$R/launch-rpc.sh"
  rpc_ready
  # The owner-cases owner's catch-up, published once the owner holds its role, in the background so
  # it publishes while this waits for the notice turn it starts (rpc_notice_publish). start_process
  # logs it and gives it a process group of its own; rpc_end reaps it (rpc_notice_pid).
  if [ "${#rpc_notice_publish[@]}" -gt 0 ]; then
    start_process notice "${rpc_notice_publish[@]}"
    rpc_notice_pid=$notice_pid
  fi
  if [ ${#starts[@]} = 0 ]; then
    if [ "$rpc_reports_activity" = 0 ]; then
      local ready_at epoch_deadline
      ready_at=$(rpc_now)
      epoch_deadline=$((${ready_at#* } + bound * 1000))
      if ! rpc_wait "$launched" "$epoch_deadline" epoch-ms; then
        rpc_bound "$bound" "$launched" "$epoch_deadline"
        return 0
      fi
    elif [ ${#rpc_part_done[@]} -gt 0 ]; then
      if ! rpc_part "$launched" $((SECONDS + bound)); then
        rpc_bound "$bound" "$launched"
        return 0
      fi
    elif ! rpc_wait "$launched" $((SECONDS + bound)); then
      rpc_bound "$bound" "$launched"
      return 0
    fi
  fi
  for file in "${starts[@]}" "${thens[@]}"; do
    since=$(rpc_now)
    since=${since#* }
    local deadline=$((SECONDS + bound))
    if ! rpc_prompt "$file" "$deadline" || ! rpc_wait "$since" "$deadline"; then
      rpc_bound "$bound" "$since"
      return 0
    fi
  done
  rpc_end
  echo "exit=0" >>"$R/out.txt"
}
