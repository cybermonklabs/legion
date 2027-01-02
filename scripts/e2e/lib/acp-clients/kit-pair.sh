# shellcheck shell=bash

has() { declare -F "$1" >/dev/null; }

pair_cleanup() {
  local f
  tmux -S "$pair/tmux.sock" kill-server 2>/dev/null || true
  for f in "$pair"/pids/*.tap "$pair"/pids/*.agent "$pair"/pids/*.agent-part; do
    if [ -e "$f" ] && alive "$f"; then kill -TERM "$(cut -d' ' -f1 "$f")" 2>/dev/null || true; fi
  done
}

pair_install() {
  local prefix bin
  prefix=$cache/$client-$(client_version)
  if [ ! -s "$prefix/.kit-bin" ]; then
    [ "${ACP_KIT_OFFLINE:-}" != 1 ] || { echo "harness-acp-clients: missing pinned offline client $client" >&2 && return 1; }
    echo "harness-acp-clients: installing $client $(client_version) into $prefix" >&2
    bin=$(client_install "$prefix") && [ -n "$bin" ] && echo "$bin" >"$prefix/.kit-bin" ||
      { echo "harness-acp-clients: the install of $client failed" >&2 && return 1; }
  fi
  KIT_CLIENT_BIN=$(cat "$prefix/.kit-bin")
  jq -n --arg n "$client" --arg v "$(client_version)" --arg k "$(client_kind)" --arg l "$(client_licence)" \
    --arg r "$(client_released)" '{($n): {version: $v, kind: $k, licence: $l, released: $r}}' >"$pair/client.json"
}

pair_setup() {
  work=$(cd "$pair/work" && pwd -P)
  KIT_CLIENT_DIR=$pair/client
  ! has client_tmux_options || client_tmux_options >>"$pair/tmux.conf"
  pair_install
  mapfile -t client_envs < <(client_env "$pair/client")
  write_agent_script "$agent" "$pair" >"$pair/agent.sh"
  chmod +x "$pair/agent.sh"
  agent_cmd=$pair/agent.sh
  holds_turn=false turn_timeout=60 harness=false
  case $agent in omp | claude | legion | legion-split) holds_turn=true turn_timeout=240 ;; esac
  case $agent in legion | legion-split) harness=true ;; esac
  nonce=$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
  n1=${nonce}a n2=${nonce}b n3=${nonce}c
  p2="Reply with the word ok-$n1."
  p3="Run sleep 20 with your shell tool, then reply done-$n1."
  p3b="Also reply extra-$n1."
  p6="Reply with the word again-$KIT_NONCE."
  submit_keys=${ACP_KIT_SUBMIT_KEY:-$(client_keys_submit)}
  busy=''
  if has client_busy_pattern; then busy=$(client_busy_pattern); fi
  step='' run='' notes='{}' probe_id='' history_session='' sid='' call='' planned='' result_seq=''
  declare -gA mark=() pressed=()
}

pair_steps() {
  run1_steps
  if [ "$harness" = true ]; then definition_check; fi
  quit_step s6-quit
  sid=$(session_id)
  if [ "$harness" = true ]; then legion_catalog || exit 1; fi
  catalog_step
  s6_steps
  if [ "$harness" = true ] && [[ $client == nori || $client == acp-tui ]]; then
    s7_step
    s8_steps
  fi
  if [ "$harness" = true ]; then s9_steps; fi
  s5_steps
}
