# shellcheck shell=bash
# acp-tui (npm), TypeScript on Bun and OpenTUI: the adapter that harness-acp-clients.sh sources
# for --client acp-tui. Patterns and keys were read from acp-tui 0.12.0's own screen in a 140x42
# tmux pane.

client_version() { echo 0.12.0; }
client_kind() { echo tui; }
client_licence() { echo Apache-2.0; }
client_released() { echo 2026-12-19; }

# Its bin is a Bun script, and the package asks for Bun 1.3.14 or newer.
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

# Installed as a package it takes the directory first and the agent's command after "--"; on exit
# it prints "resume: acp-tui --resume <id> -- <command>". With --resume it refuses a directory:
# "--resume with a session ID opens the session in its own directory and takes no directory
# argument".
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

# The status line: "<cwd>  idle  / commands  ? help  ctrl+d detach ... connected" with an agent
# that offers no modes (sdk-example), "<cwd>  idle  shift+tab mode  / commands ..." with one that
# does (claude, omp); a running turn shows its state there instead ("running", "requires_action").
client_ready_pattern() { echo '  idle  .*/ commands'; }
client_idle_pattern() { echo '  idle  .*/ commands'; }

client_keys_submit() { echo Enter; }
# The status line names "esc esc interrupt".
client_keys_cancel() { echo Escape Escape; }
client_keys_quit() { echo C-d; }
# "1 allow once   2 reject once", and "1-9 select  enter answer".
client_keys_permit() { echo 1 Enter; }
# A form shows its fields, then "Review your answers" ("enter submit"); a link offers
# "1 open   2 copy   3 accept   4 decline".
client_keys_elicit() {
  case $1 in
    form) echo Enter Enter ;;
    url) echo 3 Enter ;;
  esac
}
client_keys_resume_picker() { :; }
