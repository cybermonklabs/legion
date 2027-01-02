# shellcheck shell=bash

client_version() { echo 0.12.0; }
client_kind() { echo tui; }
client_licence() { echo Apache-2.0; }
client_released() { echo 2026-12-19; }

client_install() {
  local prefix=$1
  command -v bun >/dev/null || { echo "acp-tui: needs bun on PATH" >&2 && return 1; }
  kit_npm_install "$prefix" acp-tui@0.12.0 || return 1
  echo "$prefix/node_modules/.bin/acp-tui"
}

client_env() {
  local dir=$1
  echo "XDG_CONFIG_HOME=$dir/config"
  echo "XDG_DATA_HOME=$dir/data"
  echo "XDG_STATE_HOME=$dir/state"
  echo "XDG_CACHE_HOME=$dir/cache"
}

client_launch() {
  local agent=$1 work=$2 session=${3:-}
  if [ -n "$session" ]; then
    printf '%q ' "$KIT_CLIENT_BIN" "--resume=$session" -- "$agent"
  else
    printf '%q ' "$KIT_CLIENT_BIN" "$work" -- "$agent"
  fi
}

client_launch_catalog() {
  printf '%q ' "$KIT_CLIENT_BIN" "$2" -r -- "$1"
}

client_ready_pattern() { echo '  idle  .*/ commands'; }
client_idle_pattern() { echo '  idle  .*/ commands'; }

client_keys_submit() { echo Enter; }
client_keys_cancel() { echo Escape Escape; }
client_keys_quit() { echo C-d; }
client_keys_permit() { echo 1 Enter; }

client_keys_elicit() {
  case $1 in
    form) echo Enter Enter ;;
    url) echo 3 Enter ;;
  esac
}

client_keys_resume_picker() { :; }
