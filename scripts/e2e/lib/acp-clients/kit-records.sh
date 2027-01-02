# shellcheck shell=bash

records() {
  local f s n
  for f in "$pair"/tap*.jsonl; do
    [ -e "$f" ] || continue
    s=${mark[$f]:-0} n=$(wc -l <"$f")
    [ "$n" -gt "$s" ] || continue
    sed -n "$((s + 1)),${n}p" "$f" | jq -nRc --arg f "${f##*/}" --argjson s "$s" \
      'foreach inputs as $l (0; . + 1; ($l | try fromjson catch null) as $r | if $r then {file: $f, line: ($s + .)} + $r else empty end)'
    [ "$1" = peek ] || mark[$f]=$n
  done
}

step_begin() { step=$1 notes='{}'; }
note() { notes=$(jq -c --arg k "$1" --argjson v "$2" '.[$k] = $v' <<<"$notes"); }

step_end() {
  pane >"$pair/panes/$step.txt"
  records slice >"$pair/steps/$step.records.jsonl"
  jq -n --arg step "$step" --arg run "$run" --argjson notes "$notes" --rawfile pane "$pair/panes/$step.txt" \
    --slurpfile records "$pair/steps/$step.records.jsonl" \
    '{step: $step, run: $run, notes: $notes, records: $records, pane: $pane, pane_file: "panes/\($step).txt"}' \
    >"$pair/steps/$step.json"
  echo "$step" >>"$pair/steps/order"
}

wait_session() {
  local deadline=$((SECONDS + $1))
  while :; do
    if records peek | jq -se 'map(select(.frame != null)) as $r
      | any($r[]; .dir == "c2a" and .frame.id != null and (.frame.method | IN("session/new", "session/load", "session/resume"))
          and (. as $q | any($r[]; .dir == "a2c" and .file == $q.file and (.frame | has("method") | not)
            and .frame.id == $q.frame.id and .frame.result != null)))' >/dev/null; then
      note session true && wait_idle 20 || true
      return 0
    fi
    if client_exited || [ $SECONDS -ge $deadline ]; then note session false && timed_out "no session answered (wait of $1 s)" && return 1; fi
    sleep 1
  done
}

answer_requests() {
  local key method mode keys any=1
  while IFS=$'\t' read -r key method mode; do
    [ -n "$key" ] || continue
    [ $((SECONDS - ${pressed[$key]:-0})) -ge 10 ] || continue
    keys=''
    case $method in
      session/request_permission) keys=$(client_keys_permit) ;;
      elicitation/create) if has client_keys_elicit; then keys=$(client_keys_elicit "$mode"); else keys=Escape; fi ;;
    esac
    [ -n "$keys" ] || continue
    pressed[$key]=$SECONDS any=0
    send_keys "$keys"
  done < <(records peek | jq -rs '(map(select(.frame != null))) as $r | $r[]
    | select(.dir == "a2c" and .frame.method != null and .frame.id != null) | . as $q
    | select(any($r[]; .dir == "c2a" and .file == $q.file and (.frame | has("method") | not) and .frame.id == $q.frame.id) | not)
    | "\(.file):\(.frame.id | tostring)\t\(.frame.method)\t\(.frame.params.mode // "")"')
  return $any
}

turn_state() {
  jq -rs '(map(select(.frame != null))) as $r
    | [.[] | select(.dir == "exit")] as $exits
    | [$r[] | select(.dir == "c2a" and .frame.method == "session/prompt" and .frame.id != null)] as $p
    | [$p[] | . as $q | select(any($r[]; .dir == "a2c" and .file == $q.file and (.frame | has("method") | not) and .frame.id == $q.frame.id) | not)] as $open
    | [$open[] | select(.file as $f | any($exits[]; .file == $f))] as $cut
    | [$exits[] | select(.file as $f | any($cut[]; .file == $f)) | .exit] as $codes
    | "\($p | length) \(($open | length) - ($cut | length)) \($cut | length) \($codes | map(tostring) | join(",") | if . == "" then "-" else . end)"'
}

wait_turns() {
  local deadline=$((SECONDS + $1)) started=$SECONDS state
  while :; do
    answer_requests || true
    state=$(records peek | turn_state)
    set -- $state
    if [ "$3" -gt 0 ]; then
      note agent_exit "$(jq -nc --arg c "$4" '$c | split(",") | map(tonumber)')"
      return 4
    fi
    [ "$1" -gt 0 ] && [ "$2" -eq 0 ] && return 0
    [ "$1" -eq 0 ] && [ $((SECONDS - started)) -ge 60 ] && return 2
    client_exited && return 3
    [ $SECONDS -ge $deadline ] && return 1
    sleep 0.5
  done
}

wait_tool() {
  local start=$SECONDS quiet='' state
  while [ $((SECONDS - start)) -lt "$1" ]; do
    if answer_requests; then
      quiet='' && sleep 1.5 && continue
    fi
    state=$(records peek | jq -rs --arg required "${2:-called}" '(map(select(.frame != null))) as $r
      | ([$r[] | select(.dir == "a2c" and .frame.method == "session/update") | .frame.params.update]) as $u
      | ([$r[] | select(.dir == "a2c" and (.frame.method == "session/request_permission" or .frame.method == "elicitation/create")) | . as $q
          | select(any($r[]; .dir == "c2a" and .file == $q.file and (.frame | has("method") | not) and .frame.id == $q.frame.id) | not)] | length) as $open
      | if any($u[]; .sessionUpdate == "tool_call_update" and .status == "in_progress") then "running"
        elif $required == "called" and $open == 0 and any($u[]; .sessionUpdate == "tool_call") then "called" else "wait" end')
    if [ $((SECONDS - start)) -ge 3 ]; then
      case $state in
        running) sleep 1 && return 0 ;;
        called)
          [ -n "$quiet" ] || quiet=$SECONDS
          [ $((SECONDS - quiet)) -lt 1 ] || return 0 ;;
        *) quiet='' ;;
      esac
    fi
    sleep 0.5
  done
  return 1
}

turn() {
  local rc=0
  wait_turns "$1" || rc=$?
  note turns "$(jq -n --argjson rc $rc '["answered", "deadline", "no prompt", "client exited", "agent exited"][$rc]')"
  case $rc in
    1) timed_out "a prompt had no answer within $1 s" ;;
    2) timed_out "no prompt was sent within 60 s" ;;
    3) timed_out "the turn did not end" ;;
  esac
  wait_idle 20 || true
}

first_answered() {
  records peek | jq -rs '(map(select(.frame != null))) as $r
    | (first($r[] | select(.dir == "c2a" and .frame.method == "session/prompt" and .frame.id != null)) // null) as $p
    | if $p == null then "null"
      else any($r[]; .dir == "a2c" and .file == $p.file and (.frame | has("method") | not) and .frame.id == $p.frame.id) | tostring end'
}

session_id() {
  jq -rs '(map(select(.frame != null))) as $r
    | (first($r[] | select(.dir == "c2a" and .frame.method == "session/new")) // null) as $n
    | (if $n then first($r[] | select(.dir == "a2c" and .file == $n.file and .frame.id == $n.frame.id) | .frame.result.sessionId // empty) else empty end)
      // first($r[] | select(.dir == "c2a" and .frame.method == "session/prompt") | .frame.params.sessionId)
      // empty' "$pair/steps/s1.records.jsonl" "$pair/steps/s2.records.jsonl" | sed -n 1p
}
