# shellcheck shell=bash
# Martty (npm), Rust on ratatui: the adapter that harness-acp-clients.sh sources for
# --client martty. Patterns and keys were read from Martty 0.3.3's own screen in a 140x42 tmux
# pane.

client_version() { echo 0.3.3; }
client_kind() { echo tui; }
client_licence() { echo MIT; }
client_released() { echo 2026-11-18; }

# The npm package "martty" is a Node launcher that also pulls a bundled DeepSeek agent, icon sets
# and an SVG renderer; the client itself is the native binary of its platform package, which is
# all the install takes.
client_install() {
  local prefix=$1 platform
  case $(uname -m) in
    x86_64) platform=linux-x64 ;;
    aarch64 | arm64) platform=linux-arm64 ;;
    *) echo "martty: no native package for $(uname -m)" >&2 && return 1 ;;
  esac
  kit_npm_install "$prefix" "@openma/martty-$platform@0.3.3" || return 1
  echo "$prefix/node_modules/@openma/martty-$platform/bin/martty"
}

client_env() { echo "MARTTY_HOME=$1/martty-home"; }

# --session-id resumes a session of Martty's own durable store, which an ACP agent's sessions never
# enter: given the agent's session id it sends session/new. Martty reopens an agent's session
# through /resume instead, a picker over session/list.
client_launch() {
  local agent=$1 work=$2 session=${3:-}
  [ -z "$session" ] || return 0
  printf '%q ' "$KIT_CLIENT_BIN" --workspace "$work" --agent "$agent"
}

# tmux sends ctrl+enter as a plain Enter unless extended keys are on.
client_tmux_options() {
  echo 'set-option -s extended-keys always'
  echo 'set-option -s extended-keys-format csi-u'
}

# The empty composer: "❯ describe what you want to build…". While a turn runs it reads
# "❯ queue a follow-up — ctrl+enter steers now".
client_ready_pattern() { echo 'describe what you want to build'; }
client_idle_pattern() { echo 'describe what you want to build'; }
client_busy_pattern() { echo 'queue a follow-up'; }

client_keys_submit() { echo Enter; }
# "enter queues a follow-up; ctrl+enter steers the active turn now".
client_keys_submit_busy() { echo C-Enter; }
client_keys_cancel() { echo Escape; }
# The first ctrl+c says "press ctrl+c again to exit", for about two seconds.
client_keys_quit() { echo C-c C-c; }
# The approval box highlights "Allow this change  allow_once"; a form says "enter next/submit" and
# a link "enter done".
client_keys_permit() { echo Enter; }
client_keys_elicit() { echo Enter; }
# "/resume" opens "resume session · N sessions · enter select · esc close", newest first.
client_keys_resume_picker() { echo /resume Enter kit-wait Enter; }
