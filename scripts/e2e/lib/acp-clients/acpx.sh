# shellcheck shell=bash
# acpx (npm), a headless ACP client in TypeScript: the adapter that harness-acp-clients.sh sources
# for --client acpx, and, run as `bash acpx.sh repl BIN AGENT WORKDIR [SESSION_ID]`, the line REPL
# the kit types into. acpx has no screen of its own: each command connects to the cwd's session
# through a queue owner that holds the agent, so the REPL makes each line one `acpx prompt`, run in
# the background so that a line typed during a turn reaches acpx at once, as a second terminal
# would. The kit's scripted baseline, never ranked.

client_version() { echo 0.27.1; }
client_kind() { echo headless; }
client_licence() { echo MIT; }
client_released() { echo 2026-12-19; }

client_install() {
  local prefix=$1
  kit_npm_install "$prefix" acpx@0.27.1 || return 1
  echo "$prefix/node_modules/.bin/acpx"
}

# acpx keeps its sessions, queues and config under ~/.acpx.
client_env() { echo "HOME=$1/home"; }

# With a session id the REPL creates nothing: acpx finds the cwd's session in its own store, and
# loads it into the agent only with the next prompt, so the REPL prints that store's history.
client_launch() {
  local agent=$1 work=$2 session=${3:-}
  printf '%q ' bash "$KIT_LIB/acpx.sh" repl "$KIT_CLIENT_BIN" "$agent" "$work" ${session:+"$session"}
}

# The REPL's own lines.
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
