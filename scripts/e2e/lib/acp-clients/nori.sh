# shellcheck shell=bash
# Nori CLI (@noriagentic/cli on npm), Rust, of Codex's TUI lineage: the adapter that
# harness-acp-clients.sh sources for --client nori. Patterns and keys were read from Nori 0.34.0's
# own screen in a 140x42 tmux pane.

client_version() { echo 0.34.0; }
client_kind() { echo tui; }
client_licence() { echo Apache-2.0; }
client_released() { echo 2026-12-20; }

# The npm package carries a binary for each of four platforms (104 MB); the release's tarball for
# one platform holds the same binary (its x86_64 build has the sha256 of the npm package's
# vendor/x86_64-unknown-linux-musl/nori/nori), so the install fetches that tarball alone.
client_install() {
  local prefix=$1 arch sum
  case $(uname -m) in
    x86_64) arch=x86_64 sum=36f18841799b62ceb1e33f3eda57b3cf223bb25f0884a0b69ed6103b9237f9b6 ;;
    aarch64 | arm64) arch=arm64 sum=849c442d2380348f605ad1e357fb1dff804bb2b8f671654344f73ad70b4ef0c2 ;;
    *) echo "nori: no release build for $(uname -m)" >&2 && return 1 ;;
  esac
  mkdir -p "$prefix" &&
    curl -fsSL -m 300 -o "$prefix/nori.tar.gz" \
      "https://github.com/tilework-tech/nori-cli/releases/download/nori-v0.34.0/nori-0.34.0-linux-$arch.tar.gz" &&
    echo "$sum  $prefix/nori.tar.gz" | sha256sum -c --quiet - >&2 &&
    tar -xzf "$prefix/nori.tar.gz" -C "$prefix" &&
    rm -f "$prefix/nori.tar.gz" &&
    chmod +x "$prefix/nori/nori" || return 1
  echo "$prefix/nori/nori"
}

# NORI_HOME holds config.toml, the session store and the trust list.
client_env() { echo "NORI_HOME=$1/nori-home"; }

# A custom agent is an [[agents]] entry of config.toml (docs/agents.md); the kit's is "kit".
nori_config() {
  local agent=$1 home=$KIT_CLIENT_DIR/nori-home
  mkdir -p "$home" &&
    printf 'check_for_update_on_startup = false\n\n[[agents]]\nname = "Kit Agent"\nslug = "kit"\ndistribution = { local = { command = "%s", args = [] } }\n' \
      "$agent" >"$home/config.toml"
}

# `nori resume <id>` takes an id of Nori's own session store, which it prints on exit, not the
# agent's session id; given the agent's it answers "No saved session found with ID …". The
# picker, `nori resume` with no id, lists that store's sessions for the working directory.
client_launch() {
  local agent=$1 work=$2 session=${3:-}
  [ -z "$session" ] || return 0
  nori_config "$agent" || return 1
  printf '%q ' "$KIT_CLIENT_BIN" -a kit --skip-welcome --skip-trust-directory -C "$work"
}
client_launch_picker() {
  local agent=$1 work=$2
  nori_config "$agent" || return 1
  printf '%q ' "$KIT_CLIENT_BIN" resume -a kit --skip-welcome --skip-trust-directory -C "$work"
}
# "Resume a previous session / Saved sessions for this working directory", newest first.
client_picker_ready_pattern() { echo 'Resume a previous session'; }

# The composer's footer, under the "〉" prompt: "/ commands · ! shell · @ files · ? help".
client_ready_pattern() { echo '/ commands · ! shell'; }
client_idle_pattern() { echo '/ commands · ! shell'; }
# While a turn runs a status line above the prompt ends "(12s • esc to interrupt)".
client_busy_pattern() { echo 'esc to interrupt'; }

client_keys_submit() { echo Enter; }
client_keys_cancel() { echo Escape; }
# When idle, one ctrl+c usually exits and prints "nori resume <id>"; at times it only shows
# "ctrl + c again to quit", and the kit then sends one more.
client_keys_quit() { echo C-c; }
client_quit_again_pattern() { echo 'ctrl \+ c again to quit'; }
client_keys_quit_again() { echo C-c; }
# The approval lists "1. Allow this change (y)" and "2. Skip this change (esc)".
client_keys_permit() { echo y; }
# "↑↓/j/k browse  / search  enter resume  esc start new".
client_keys_resume_picker() { echo Enter; }
