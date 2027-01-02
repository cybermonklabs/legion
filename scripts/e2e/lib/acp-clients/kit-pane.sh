# shellcheck shell=bash

tmx() { tmux -S "$pair/tmux.sock" -f "$pair/tmux.conf" "$@"; }
pane() { tmx capture-pane -p -J -S - -t kit 2>/dev/null || true; }
client_exited() { pane | grep -q '^kit-client-exited '; }
matches() { grep -Eq -- "$1"; }

send_keys() {
  local key
  for key in $1; do
    if [ "$key" = kit-wait ]; then sleep 2; else tmx send-keys -t kit "$key" && sleep 0.3; fi
  done
}

submit() { tmx send-keys -t kit -l "$1" && sleep 0.5 && send_keys "${2:-$submit_keys}"; }

wait_pane() {
  local want=$1 timeout=$2 avoid=${3:-} deadline text
  deadline=$((SECONDS + timeout))
  while :; do
    text=$(pane)
    if matches "$want" <<<"$text" && { [ -z "$avoid" ] || ! matches "$avoid" <<<"$text"; }; then return 0; fi
    { client_exited || [ $SECONDS -ge $deadline ]; } && return 1
    sleep 0.5
  done
}

timed_out() {
  local what=$1
  client_exited && what="$what: it ended early because the client exited"
  echo "harness-acp-clients: $client-$agent $step: $what" >&2
  notes=$(jq -c --arg w "$what" '.timeouts = ((.timeouts // []) + [$w])' <<<"$notes")
}

wait_idle() { wait_pane "$(client_idle_pattern)" "$1" "$busy" || { timed_out "idle pattern not seen (wait of $1 s)"; return 1; }; }

after_key_pane() {
  sleep 1
  pane >"$pair/panes/$step-after-key.txt"
  note after_key_pane "\"panes/$step-after-key.txt\""
}

launch() {
  printf '%s\n%s\n' "$1" "$2" >"$pair/run"
  run=$1
  tmx kill-session -t kit 2>/dev/null || true
  local envs=''
  [ ${#client_envs[@]} -eq 0 ] || envs="env $(printf '%q ' "${client_envs[@]}")"
  tmx new-session -d -s kit -x 140 -y 42 -c "$work" "$envs $3; echo kit-client-exited \$?; exec sleep 86400"
}

launch_ready() {
  launch "$@"
  if wait_pane "$(client_ready_pattern)" 120; then note ready true; else note ready false && timed_out "ready pattern not seen (wait of 120 s)"; fi
}
