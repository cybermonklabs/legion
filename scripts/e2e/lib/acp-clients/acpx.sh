# shellcheck shell=bash

client_version() { echo 0.27.1; }
client_kind() { echo headless; }
client_licence() { echo MIT; }
client_released() { echo 2026-12-19; }

client_install() {
  local prefix=$1
  kit_npm_install "$prefix" acpx@0.27.1 || return 1
  echo "$prefix/node_modules/.bin/acpx"
}

client_env() { echo "HOME=$1/home"; }

client_launch() {
  local agent=$1 work=$2 session=${3:-}
  printf '%q ' bash "$KIT_LIB/acpx.sh" repl "$KIT_CLIENT_BIN" "$agent" "$work" ${session:+"$session"}
}

client_ready_pattern() { echo '^acpx-repl ready'; }
client_idle_pattern() { echo '^acpx-repl ready'; }

client_keys_submit() { echo Enter; }
client_keys_cancel() { echo /cancel Enter; }
client_keys_quit() { echo C-d; }
client_keys_permit() { :; }
client_keys_resume_picker() { :; }

acpx_repl() {
  local bin=$1 agent=$2 work=$3 session=${4:-} line
  cd "$work" || return 1
  if [ -z "$session" ]; then
    "$bin" --agent "$agent" sessions new || echo "acpx-repl: sessions new failed"
  else
    "$bin" --agent "$agent" sessions history || echo "acpx-repl: sessions history failed"
  fi
  echo "acpx-repl ready"
  while IFS= read -r line; do
    case $line in
      '') ;;
      /cancel) "$bin" --agent "$agent" cancel ;;
      *) "$bin" --agent "$agent" --approve-all prompt "$line" & ;;
    esac
  done
  wait
  "$bin" --agent "$agent" sessions close
  echo "acpx-repl closed"
}

if [ "${BASH_SOURCE[0]}" = "$0" ] && [ "${1:-}" = repl ]; then
  shift
  acpx_repl "$@"
fi
