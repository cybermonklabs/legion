# shellcheck shell=bash

rpc_poll=10
rpc_cwd=''
rpc_session=''
rpc_sessions=''
rpc_reports_activity=1
rpc_part_done=()
rpc_notice_publish=()
rpc_notice_pid=''
rpc_wake=''
rpc_answered=''
rpc_ended=''
rpc_controller_start=''
rpc_card_wakes=''

rpc_now() {
  local t=$EPOCHREALTIME
  local s=${t%.*} u=${t#*.}
  printf '%(%Y-%m-%dT%H:%M:%S)T.%sZ %s\n' "$s" "$u" "$s${u:0:3}"
}

rpc_error() {
  printf 'skill-scenarios: %s\n' "$*" >&2
  return 2
}

rpc_pending() {
  if "$@"; then return 0; else
    case $? in 1) return 3 ;; *) return 2 ;; esac
  fi
}

rpc_send() {
  local now
  now=$(rpc_now)
  printf '%s\n' "$1" >&"$rpc_fd" ||
    rpc_error "could not write RPC command to $R/rpc.in (descriptor $rpc_fd)" || return
  printf '{"at":"%s","ms":%s,"sent":%s}\n' "${now% *}" "${now#* }" "$1" >>"$R/rpc-sent.jsonl" ||
    rpc_error "could not append $R/rpc-sent.jsonl"
}

rpc_until() {
  local now left
  now=$(rpc_now)
  left=$(($1 - ${now#* }))
  [ "$left" -gt 0 ] || return 1
  printf '%d.%03d\n' "$((left / 1000))" "$((left % 1000))"
}

rpc_framing='def framed:
  split("\n") as $lines
  | {rows: ($lines[:-1] | map(fromjson)), unfinished: (($lines[-1] // "") != "")};'

rpc_optional_absent() {
  local file=$1 parent=${1%/*}
  if [ -e "$file" ] || [ -L "$file" ]; then return 1; fi
  if [ -d "$parent" ] && [ -x "$parent" ]; then return 0; fi
  rpc_error "could not read completed records from $file"
}

rpc_listen() {
  local left=$1
  [ "${left%.*}" -eq 0 ] || left=1
  read -r -t "$left" -N 1 -u "$2" _ || :
}

rpc_records() {
  local file=$1 tail=$2 missing=$3 query=$4 value status
  shift 4
  if [ "$missing" = pending ]; then
    if rpc_optional_absent "$file"; then
      return 1
    else
      status=$?
      [ "$status" = 1 ] || return 2
    fi
  fi
  if [ -f "$file" ] && [ -r "$file" ]; then
    if value=$(jq -rRse --arg tail "$tail" "$@" "$rpc_framing"'
      framed | if $tail == "latest" and .unfinished then null
      else .rows | ('"$query"') end' "$file"); then
      printf '%s\n' "$value"
      return 0
    else
      status=$?
      [ "$status" != 1 ] || return 1
    fi
  fi
  rpc_error "could not read completed records from $file"
}

rpc_answer() {
  local answer left status deadline=${3:-}
  [ -n "$deadline" ] || { left=$(rpc_now) && deadline=$((${left#* } + 30000)); }
  while read -r -t 0 -u "$rpc_answered"; do read -r -N 1 -u "$rpc_answered" _; done
  while :; do
    status=0
    answer=$(rpc_records "$R/rpc-events.jsonl" prefix required \
      '[.[] | .got | objects | select(.type == "response" and .id == $id)] | last
       | if . == null then null else (getpath($field | split(".")) | tostring) end' \
      --arg id "$1" --arg field "$2") || status=$?
    case $status in
    0) printf '%s\n' "$answer"; return 0 ;;
    1) ;;
    *) return 2 ;;
    esac
    kill -0 "$omp_pid" 2>/dev/null && left=$(rpc_until "$deadline") || return 1
    rpc_listen "$left" "$rpc_answered"
  done
}

rpc_state() {
  local id=state-${EPOCHREALTIME/./} answer
  rpc_send "$(jq -cn --arg id "$id" '{type: "get_state", id: $id}')" || return 2
  answer=$(rpc_answer "$id" data.isStreaming) || return "$?"
  printf '%s\n' "$answer"
}

rpc_ms='def ms: capture("^(?<s>[^.Z]+)(\\.(?<f>[0-9]+))?Z$") | ((.s + "Z") | fromdateiso8601) * 1000 + ((.f // "") + "000" | .[0:3] | tonumber);'

rpc_turn() {
  rpc_records "$R/rpc-events.jsonl" latest required '
    [.[] | select((.got | type) == "object")] as $frames
    | [$frames[] | select(.got.type == "agent_start" or .got.type == "agent_end")] as $turns
    | ($turns | last) as $last | ([$turns[] | select(.got.type == "agent_start")] | last) as $start
    | ([range($frames | length) | select($frames[.].got.type == "message_end"
        and (try $frames[.].got.message.customType catch null) == "envoy-message"
        and ((try $frames[.].got.message.content catch null) | type == "string"
          and test("^[0-9]+ Envoy messages? above arrived with no turn to read (it|them): read (it|them) and act on (it|them)\\.$")))]
      | last) as $wake
    | ($wake != null and any($frames[$wake + 1:][]; .got.type == "agent_end")) as $wake_ended
    | (if $last == null then ["none", 0, 0]
       elif $last.got.type == "agent_start" then ["running", 0, $start.ms]
       elif $last.ms >= $since and $start.ms >= $since then ["ended", $last.ms, $start.ms]
       else ["before", $last.ms, ($start.ms // 0)] end) as $turn
    | ($turn + [$wake_ended] +
       (if $turn[0] != "ended" then []
        elif $last.got.awaitingAsyncWork == true then ["awaitingAsyncWork"]
        elif $last.got.willContinue == true then ["willContinue"]
        else [] end)) | map(tostring) | join(" ")' --argjson since "$1"
}

rpc_snapshot() {
  local -n into=$1
  local value
  value=$(rpc_turn "$2") || return "$?"
  read -r 'into[state]' 'into[ended]' 'into[started]' 'into[wake_ended]' 'into[continuation]' <<<"$value"
}

rpc_activity() {
  rpc_records "$evidence/daemon.log" latest pending "$rpc_ms"'
    [.[] | objects
     | select(.path == "/legion/v1/claims/activity" and (.body | type) == "object" and (.at | ms) >= $after)] | last
    | if . == null then "none"
      else "\(.body.backgroundWork.running) \(.body.phase.nextReminderAt // "null") \((.body.backgroundWork.kinds // []) | join(", "))" end' \
    --argjson after "$1"
}

rpc_settled() {
  local -A turn=()
  local activity answer
  rpc_pending rpc_snapshot turn "$1" || return "$?"
  [ "${turn[state]}" = ended ] || return 1
  [ -z "${2:-}" ] || [ "${turn[ended]}" -lt "$2" ] || return 1
  if [ -n "$rpc_controller_start" ]; then
    rpc_pending rpc_woke || return "$?"
    [ "${turn[wake_ended]}" = true ] || return 1
  fi
  answer=$(rpc_pending rpc_state) || return "$?"
  [ "$answer" = false ] || return 1
  if [ "$rpc_reports_activity" = 0 ]; then
    [ -z "${turn[continuation]}" ]
    return
  fi
  activity=$(rpc_pending rpc_activity "${turn[started]}") || return "$?"
  [[ $activity == "false null"* ]]
}

rpc_card_held() {
  rpc_records "$R/rpc-events.jsonl" prefix required \
    'any(.[]; (.got | type) == "object" and .got.type == "message_end"
      and (try .got.message.details.handOver catch null) == "startup")' >/dev/null
}

rpc_woke() {
  rpc_records "$rpc_card_wakes" prefix pending 'any(.[]; .woke == 1)' >/dev/null
}

rpc_await() {
  local deadline=$1 gone=$2 late=$3 left status
  shift 3
  while :; do
    if "$@"; then return 0; else status=$?; fi
    [ "$status" = 1 ] || return 2
    kill -0 "$omp_pid" 2>/dev/null || fail "$gone"
    left=$(rpc_until "$deadline") || fail "$late"
    rpc_listen "$left" "$rpc_wake"
  done
}

rpc_start_controller() {
  local id answer status
  rpc_await "$2" "Oh My Pi exited before the kept tick's card was held; see $R/omp-stderr.txt" \
    "the kept tick's card was not held by the run's deadline: $R/rpc-events.jsonl holds no message_end of a card with handOver \"startup\", so the controller's start was not sent" \
    rpc_card_held || return "$?"
  id=prompt-${EPOCHREALTIME/./}
  rpc_send "$(jq -cn --arg id "$id" --rawfile message "$1" '{type: "prompt", id: $id, message: $message}')" || return 2
  answer=$(rpc_answer "$id" success "$2") || {
    status=$?
    [ "$status" = 1 ] || return 2
  }
  [ "$answer" = true ] ||
    fail "Oh My Pi took no controller's start before it exited or the run's deadline passed; see $R/rpc-events.jsonl and $R/omp-stderr.txt"
}

rpc_claim_ready() {
  rpc_records "$evidence/daemon.log" prefix pending \
    'any(.[]; .path == "/legion/v1/claims/ready" and .status < 300)' >/dev/null
}

rpc_ready() {
  [[ ${LEGION_PROOF_DEADLINE_MS:-} =~ ^[1-9][0-9]*$ ]] ||
    fail "rpc_ready needs LEGION_PROOF_DEADLINE_MS, epoch milliseconds, not '${LEGION_PROOF_DEADLINE_MS:-}'"
  rpc_await "$LEGION_PROOF_DEADLINE_MS" "Oh My Pi exited before its claim was ready; see $R/omp-stderr.txt" \
    "the session's claim was not ready by LEGION_PROOF_DEADLINE_MS ($LEGION_PROOF_DEADLINE_MS): $evidence/daemon.log holds no claims/ready; see $R/omp-stderr.txt" \
    rpc_claim_ready
}

rpc_rest() {
  read -r -t "$rpc_poll" -N 1 -u "$rpc_wake" _ || :
}

rpc_prompt() {
  local id answer status gone="Oh My Pi exited before it answered the prompt of $1; see $R/omp-stderr.txt"
  while :; do
    id=prompt-${EPOCHREALTIME/./}
    rpc_send "$(jq -cn --arg id "$id" --rawfile message "$1" '{type: "prompt", id: $id, message: $message}')" || return 2
    answer=$(rpc_answer "$id" success) || {
      status=$?
      [ "$status" = 1 ] || return 2
    }
    case $answer in
    true) return 0 ;;
    false) ;;
    *)
      kill -0 "$omp_pid" 2>/dev/null || fail "$gone"
      fail "Oh My Pi did not answer the prompt of $1 within 30 s; see $R/rpc-events.jsonl"
      ;;
    esac
    while :; do
      status=0
      answer=$(rpc_state) || status=$?
      case $status in
      0) [ "$answer" != false ] || break ;;
      1) ;;
      *) return 2 ;;
      esac
      kill -0 "$omp_pid" 2>/dev/null || fail "$gone"
      rpc_until "$2" >/dev/null || return 1
      rpc_rest
    done
  done
}

rpc_wait() {
  local status
  while :; do
    if rpc_settled "$1" "$2"; then
      rpc_until "$2" >/dev/null
      return
    else status=$?; fi
    case $status in 1 | 3) ;; *) return 2 ;; esac
    kill -0 "$omp_pid" 2>/dev/null || fail "Oh My Pi exited before the run ended; see $R/omp-stderr.txt"
    rpc_notice_check
    rpc_until "$2" >/dev/null || return 1
    rpc_rest
  done
}

rpc_abort() {
  rpc_send "$(jq -cn --arg id "abort-${EPOCHREALTIME/./}" '{type: "abort", id: $id}')"
}

rpc_part_look() {
  local status=0
  rpc_part_mark=$("${rpc_part_done[@]}") || status=$?
  case $status in
  0 | 1) return "$status" ;;
  *) fail "the check of the planning part's end, ${rpc_part_done[*]}, exited $status" ;;
  esac
}

rpc_part_end() {
  printf '%s\n' "$rpc_part_mark" >"$R/part-end.json" || fail "could not write $R/part-end.json"
  printf '%s %s\n' "$(rpc_now)" "$1" >"$R/part-ended.txt" || fail "could not write $R/part-ended.txt"
}

rpc_part() {
  local rpc_part_mark='' marked=0 status
  while :; do
    if [ "$marked" = 0 ] && rpc_part_look; then
      rpc_part_end 'each act of the case was made'
      marked=1
    fi
    status=0
    rpc_settled "$1" || status=$?
    case $status in
    0)
      rpc_until "$2" >/dev/null || return 1
      if [ "$marked" = 0 ]; then
        if rpc_part_look; then
          rpc_part_end 'each act of the case was made'
        else
          rpc_part_end 'the turn ended'
        fi
      fi
      return 0
      ;;
    1)
      if [ "$marked" = 1 ]; then
        rpc_abort || return 2
        rpc_wait "$1" "$2"
        return "$?"
      fi
      ;;
    3) ;;
    *) return 2 ;;
    esac
    kill -0 "$omp_pid" 2>/dev/null || fail "Oh My Pi exited before the run ended; see $R/omp-stderr.txt"
    rpc_notice_check
    rpc_until "$2" >/dev/null || return 1
    rpc_rest
  done
}

rpc_notice_check() {
  local status=0
  [ -n "$rpc_notice_pid" ] || return 0
  ! kill -0 "$rpc_notice_pid" 2>/dev/null || return 0
  wait "$rpc_notice_pid" 2>/dev/null || status=$?
  rpc_notice_pid=''
  [ "$status" = 0 ] || fail "the owner's catch-up publisher exited $status; see $evidence/logs/notice.log"
}

rpc_reminders() {
  find "${rpc_sessions:-$R/sessions}" -name '*.jsonl' -type f -exec cat {} + 2>/dev/null |
    jq -R 'fromjson? | objects | select(.customType == "legion-phase-reminder")' | jq -s length
}

rpc_bound_reason() {
  local -A turn=()
  local activity=none running at kinds answer status
  rpc_pending rpc_snapshot turn "$1" || {
    [ "$?" = 3 ] || return 2
    echo "unfinished evidence in $R/rpc-events.jsonl"
    return 0
  }
  if [ "$rpc_reports_activity" != 0 ] && [ "${turn[state]}" != none ]; then
    activity=$(rpc_pending rpc_activity "${turn[started]}") || {
      [ "$?" = 3 ] || return 2
      if rpc_optional_absent "$evidence/daemon.log"; then
        activity=none
      else
        status=$?
        [ "$status" = 1 ] || return 2
        echo "unfinished evidence in $evidence/daemon.log"
        return 0
      fi
    }
  fi
  if [ -n "${2:-}" ] && [ "${turn[state]}" = ended ] && [ "${turn[ended]}" -ge "$2" ]; then
    echo "the turn ended at or after the deadline"
    return 0
  fi
  if [ "${turn[state]}" = running ]; then echo "a turn running"; return 0; fi
  answer=$(rpc_pending rpc_state) || [ "$?" = 3 ] || return 2
  if [ "$answer" = true ]; then echo "a turn running"; return 0; fi
  if [ -n "$rpc_controller_start" ]; then
    if rpc_pending rpc_woke; then
      if [ "${turn[wake_ended]}" != true ]; then
        echo "no turn that opened on the card wake's message ended"
        return 0
      fi
    else
      status=$?
      [ "$status" = 3 ] || return 2
      echo "the card wake wrote no {\"woke\":1} line to $rpc_card_wakes"
      return 0
    fi
  fi
  read -r running at kinds <<<"$activity"
  if [ "$running" = true ]; then
    echo "background work running: ${kinds:-of no kind it names}"
    return 0
  fi
  if [ -n "${at:-}" ] && [ "$at" != null ]; then
    echo "a reminder armed for $at, after $(rpc_reminders) reminders"
    return 0
  fi
  if [ "${turn[state]}" = none ] || [ "${turn[state]}" = before ]; then
    echo "no turn started"
    return 0
  fi
  if [ "$rpc_reports_activity" = 0 ]; then
    case ${turn[continuation]} in
    willContinue) echo "Oh My Pi said it would continue after agent_end"; return 0 ;;
    awaitingAsyncWork) echo "Oh My Pi was waiting for async work after agent_end"; return 0 ;;
    esac
  elif [ "$activity" = none ]; then
    echo "no activity report of the session since its turn began"
    return 0
  fi
  if [ "$answer" = false ]; then
    echo "no look saw the session settle before the deadline"
  else
    echo "get_state did not confirm the session was idle"
  fi
}

rpc_bound() {
  local reason
  reason=$(rpc_bound_reason "$2" "${3:-}") || return "$?"
  printf 'the run did not end within %s seconds: %s\n' "$1" "$reason" >"$R/held.txt" ||
    rpc_error "could not write $R/held.txt" || return
  echo exit=bound >>"$R/out.txt" ||
    rpc_error "could not append $R/out.txt" || return
  rpc_end
}

rpc_run_or_bound() {
  local since=$1 end=$2 status
  shift 2
  if "$@"; then return 0; else status=$?; fi
  [ "$status" = 1 ] || exit 1
  rpc_bound "$bound" "$since" "$end" || exit 1
  return 1
}

rpc_end() {
  local left stopped=0 status=0
  [ -z "$rpc_fd" ] || { exec {rpc_fd}>&- && rpc_fd=''; }
  if [ -n "${1:-}" ]; then
    left=$(rpc_until "$1") && { read -r -t "$left" -N 1 -u "$rpc_ended" _ || [ "$?" = 1 ]; } || stopped=1
  fi
  stop_tree "$omp_pid" || true
  wait "$omp_pid" 2>/dev/null || status=$?
  omp_pid=''
  [ -z "$rpc_notice_pid" ] || { stop_tree "$rpc_notice_pid" || true; wait "$rpc_notice_pid" 2>/dev/null || true; rpc_notice_pid=''; }
  [ -z "$rpc_wake" ] || { exec {rpc_wake}>&- && rpc_wake=''; }
  [ -z "$rpc_answered" ] || { exec {rpc_answered}>&- && rpc_answered=''; }
  [ -z "$rpc_ended" ] || { exec {rpc_ended}<&- && rpc_ended=''; }
  rm -f "$R/rpc.wake" "$R/rpc.answer" "$R/rpc.ended"
  jq -nc --rawfile sent "$R/rpc-sent.jsonl" --rawfile events "$R/rpc-events.jsonl" "$rpc_framing"'
    [$sent, $events] | map(framed | if .unfinished then error("unfinished final record") else .rows end)
    | add | sort_by(.ms)[]' >"$R/rpc.jsonl" ||
    rpc_error "could not merge $R/rpc-sent.jsonl and $R/rpc-events.jsonl into $R/rpc.jsonl" || return
  if [ -n "${1:-}" ] && [ "$stopped" = 0 ] && [ "$status" != 0 ]; then
    rpc_error "Oh My Pi's launcher exited $status once its input closed; see $R/omp-stderr.txt" || return
  fi
  return "$stopped"
}

rpc_network() {
  local bwrap resolver network=() view=(--bind / / --proc /proc --unshare-net) bound=()
  bwrap=$(command -v bwrap) || fail "bwrap is not on PATH: a run's agent needs a private network"
  pid_view
  if [ -d /run/systemd/resolve ]; then
    view+=(--tmpfs /run/systemd/resolve)
    resolver=$(realpath -e -- /etc/resolv.conf 2>/dev/null) || resolver=
    case $resolver in /run/systemd/resolve/*) view_bind --ro-bind "$resolver" ;; esac
  fi
  if [ -x "$P/key/hawk-token" ]; then fresh_gateway_key; fi
  launch_network "$R/home/.omp/profiles/$profile/agent/models.yml"
  printf '%s\0' "${view[@]}" >"$R/rpc-view"
  printf -v launcher '%q ' "${network[@]}" "$bwrap"
  launcher+='--args 3 --args 4 -- '
}

launch_rpc() {
  local bound=$1 starts=() thens=() omp file since launched session='' end_ms ended status launcher=''
  local -x TZ=UTC
  shift
  while [ $# -gt 0 ] && [ "$1" != -- ]; do
    starts+=("$1")
    shift
  done
  [ $# = 0 ] || shift
  thens=("$@")
  omp=$(rig_omp "$pin" "$pin_sha256") || exit 1
  rpc_network
  [ -z "${rpc_session:-}" ] || session=" --session-id $(printf %q "$rpc_session")"
  : >"$R/rpc-events.jsonl"
  : >"$R/rpc-sent.jsonl"
  : >"$R/out.txt"
  rm -f "$R/rpc.in" "$R/rpc.wake" "$R/rpc.answer" "$R/rpc.ended"
  mkfifo -m 0600 "$R/rpc.in"
  exec {rpc_fd}<>"$R/rpc.in"
  mkfifo -m 0600 "$R/rpc.wake" "$R/rpc.answer" "$R/rpc.ended"
  exec {rpc_wake}<>"$R/rpc.wake"
  exec {rpc_answered}<>"$R/rpc.answer"
  exec {rpc_ended}<>"$R/rpc.ended"
  cat >"$R/launch-rpc.sh" <<EOF
#!/usr/bin/env bash
[ "\${1:-}" = clean ] || exec env -i "\$BASH" "\$0" clean
exec $rpc_fd>&- $rpc_wake>&- $rpc_answered>&-
cd $(printf %q "${rpc_cwd:-$R/cwd}") || exit 1
export -n PWD OLDPWD
mapfile -t vars <$(printf %q "$R/pane.env")
for var in "\${vars[@]}"; do export "\$var"; done
set -o pipefail
{ exec env -u SHLVL ${launcher}$(printf %q "$omp") --model @default --mode rpc --append-system-prompt $(printf %q "$R/system-prompt.md") \
  --session-dir $(printf %q "${rpc_sessions:-$R/sessions}")$session; } <$(printf %q "$R/rpc.in") 2>>$(printf %q "$R/omp-stderr.txt") 3<$(printf %q "$R/rpc-view") 4< <(for var in "\${vars[@]}"; do [ -z "\$var" ] || [ "\${var%%=*}" = SHLVL ] || printf '%s\0' --setenv "\${var%%=*}" "\${var#*=}"; done) $rpc_ended>&- |
  {
    export TZ=UTC
    while IFS= read -r frame || [ -n "\$frame" ]; do
      [ -n "\$frame" ] || continue
      t=\$EPOCHREALTIME s=\${t%.*} u=\${t#*.}
      case \$frame in '{'*) ;; *) frame=\$(jq -Rn --arg f "\$frame" '\$f') ;; esac
      printf '{"at":"%(%Y-%m-%dT%H:%M:%S)T.%sZ","ms":%s,"got":%s}\n' "\$s" "\$u" "\$s\${u:0:3}" "\$frame"
      case \$frame in
      *'"type":"agent_end"'* | *'"type":"session_settled"'*) printf . >&3 ;;
      *'"type":"message_end"'*'"handOver":"startup"'*) printf . >&3 ;;
      *'"type":"response"'*) printf . >&4 ;;
      esac
    done
    printf . >&3
    printf . >&4
  } >>$(printf %q "$R/rpc-events.jsonl") 3>$(printf %q "$R/rpc.wake") 4>$(printf %q "$R/rpc.answer") $rpc_ended>&-
EOF
  launched=$(rpc_now)
  launched=${launched#* }
  if [ "$rpc_reports_activity" = 0 ]; then
    # shellcheck disable=SC2034
    rpc_controller_started_ms=$launched
  fi
  start_process omp bash "$R/launch-rpc.sh"
  exec {ended}<"$R/rpc.ended" {rpc_ended}>&-
  rpc_ended=$ended
  rpc_ready || exit 1
  if [ "${#rpc_notice_publish[@]}" -gt 0 ]; then
    start_process notice "${rpc_notice_publish[@]}"
    rpc_notice_pid=$notice_pid
  fi
  if [ ${#starts[@]} = 0 ]; then
    since=$(rpc_now)
    end_ms=$((${since#* } + bound * 1000))
    if [ "$rpc_reports_activity" = 0 ]; then
      if [ -n "$rpc_controller_start" ]; then
        rpc_start_controller "$rpc_controller_start" "$end_ms" || exit 1
      fi
      rpc_run_or_bound "$launched" "$end_ms" rpc_wait "$launched" "$end_ms" || return 0
    elif [ ${#rpc_part_done[@]} -gt 0 ]; then
      rpc_run_or_bound "$launched" '' rpc_part "$launched" "$end_ms" || return 0
    else
      rpc_run_or_bound "$launched" '' rpc_wait "$launched" "$end_ms" || return 0
    fi
  fi
  for file in "${starts[@]}" "${thens[@]}"; do
    since=$(rpc_now)
    since=${since#* }
    end_ms=$((since + bound * 1000))
    rpc_run_or_bound "$since" '' rpc_prompt "$file" "$end_ms" || return 0
    rpc_run_or_bound "$since" '' rpc_wait "$since" "$end_ms" || return 0
  done
  rpc_end "$end_ms" || {
    status=$?
    [ "$status" = 1 ] || return "$status"
    fail "Oh My Pi did not exit by the run's deadline once its input closed, so the rig stopped it; see $R/omp-stderr.txt"
  }
  echo "exit=0" >>"$R/out.txt"
}
