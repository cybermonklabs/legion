# shellcheck shell=bash
# Toad (batrachian-toad on PyPI), Python on Textual: the adapter that harness-acp-clients.sh
# sources for --client toad. Patterns and keys were read from Toad 0.6.20's own screen in a
# 140x42 tmux pane.

client_version() { echo 0.6.20; }
client_kind() { echo tui; }
client_licence() { echo AGPL-3.0; }
client_released() { echo 2026-05-26; }

# Toad needs Python 3.14 or newer, which uv fetches into the prefix with Toad itself.
client_install() {
  local prefix=$1
  UV_TOOL_DIR=$prefix/tools UV_PYTHON_INSTALL_DIR=$prefix/python UV_TOOL_BIN_DIR=$prefix/bin UV_NO_CACHE=1 \
    uv tool install --python 3.14 batrachian-toad==0.6.20 >&2 || return 1
  echo "$prefix/bin/toad"
}

# Toad keeps its settings, its session store (toad.db) and its logs in the XDG directories.
client_env() {
  local dir=$1
  echo "XDG_CONFIG_HOME=$dir/config"
  echo "XDG_DATA_HOME=$dir/data"
  echo "XDG_STATE_HOME=$dir/state"
  echo "XDG_CACHE_HOME=$dir/cache"
}

# Toad has no flag that opens a session by id: it resumes only from its own store, through the
# picker its home screen opens.
client_launch() {
  local agent=$1 work=$2 session=${3:-}
  [ -z "$session" ] || return 0
  printf '%q ' "$KIT_CLIENT_BIN" acp "$agent" "$work"
}

# The home screen, whose footer offers "^r Resume".
client_launch_picker() {
  local work=$2
  printf '%q ' "$KIT_CLIENT_BIN" "$work"
}
client_picker_ready_pattern() { echo '\^r Resume'; }

# The empty prompt box: "❯ How can I help you today?". A permission dialog replaces it.
client_ready_pattern() { echo 'How can I help you today\?'; }
client_idle_pattern() { echo 'How can I help you today\?'; }
# The footer while a turn runs: "^c Interrupt".
client_busy_pattern() { echo '\^c Interrupt'; }

client_keys_submit() { echo Enter; }
# ctrl+c is action_interrupt, which interrupts Toad's own shell; escape is action_cancel, whose
# first press flashes "Press esc again to cancel agent's turn" and whose second within 3 s sends
# session/cancel (toad/widgets/conversation.py, action_cancel).
client_keys_cancel() { echo Escape Escape; }
# ctrl+q prints "Thanks for trying out Toad!" and exits.
client_keys_quit() { echo C-q; }
# The permission dialog lists "a Allow once" and "r Reject once".
client_keys_permit() { echo a; }
# On the home screen ctrl+r opens "Session Resume", the sessions of its store, oldest first; Enter
# opens the highlighted one, which is the only one when S6 runs.
client_keys_resume_picker() { echo C-r Enter; }
