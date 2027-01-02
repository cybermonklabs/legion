# shellcheck shell=bash

run_names() {
  local f base=tap-$1
  [ "$1" = run1 ] && base=tap
  for f in "$pair/pids/$base".agent "$pair/pids/$base"-[0-9]*.agent; do [ -e "$f" ] && basename "$f" .agent; done
  true
}

quit_step() {
  step_begin "$1"
  local names t0 now gone='' exits='' exited='' name all again='' again_pattern=''
  has client_quit_again_pattern && again_pattern=$(client_quit_again_pattern)
  mapfile -t names < <(run_names "$run")
  if client_exited; then
    note quit "$(jq -n --argjson n ${#names[@]} '{client_already_exited: true, agents: $n}')"
  else
    t0=$EPOCHREALTIME
    send_keys "$(client_keys_quit)"
    while :; do
      now=$(awk -v a="$t0" -v b="$EPOCHREALTIME" 'BEGIN { printf "%.2f", b - a }')
      if [ -n "$again_pattern" ] && [ -z "$again" ] && [ -z "$exited" ] && pane | matches "$again_pattern"; then
        again=$now
        send_keys "$(client_keys_quit_again)"
      fi
      if [ -z "$gone" ] && [ ${#names[@]} -gt 0 ]; then
        all=1
        for name in "${names[@]}"; do alive "$pair/pids/$name.agent" && all=''; done
        [ -z "$all" ] || gone=$now
      fi
      if [ -z "$exits" ] && [ ${#names[@]} -gt 0 ]; then
        all=1
        for name in "${names[@]}"; do grep -q '"dir":"exit"' "$pair/$name.jsonl" 2>/dev/null || all=''; done
        [ -z "$all" ] || exits=$now
      fi
      [ -n "$exited" ] || ! client_exited || exited=$now
      { [ -n "$gone" ] && [ -n "$exited" ]; } && break
      awk -v n="$now" 'BEGIN { exit !(n >= 10) }' && break
      sleep 0.2
    done
    [ -n "$exited" ] || timed_out "the quit keys did not end the client within 10 s"
    note quit "$(jq -n --argjson n ${#names[@]} --arg g "$gone" --arg x "$exits" --arg c "$exited" --arg a "$again" \
      '{agents: $n, agent_gone_s: ($g | tonumber? // null), exit_record_s: ($x | tonumber? // null), client_exited_s: ($c | tonumber? // null), second_key_s: ($a | tonumber? // null)}')"
  fi
  step_end
  tmx kill-session -t kit 2>/dev/null || true
}
