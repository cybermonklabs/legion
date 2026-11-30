#!/usr/bin/env bash
# A stage driver's own home for Oh My Pi. Sourced, never run.
#
# omp_natives_dir prints the operator's native module cache (125 MiB per Oh My Pi version at the
# pin, the one variant the CPU selects): $XDG_CACHE_HOME/omp/natives when XDG_CACHE_HOME is set and
# $XDG_CACHE_HOME/omp exists, and $HOME/.omp/natives otherwise. Those are the two places getNativesDir
# in @oh-my-pi/pi-natives' native/natives-dir.js reads when none of PI_NATIVES_DIR,
# OMP_DOWNLOAD_ROOT and OMP_CONFIG_ROOT is set, as no Legion process sets them, and PI_CONFIG_DIR is
# unset or `.omp`. Every script that links a home's .omp/natives to that cache calls it, so a home
# Oh My Pi starts in reads the same natives the operator's own Oh My Pi wrote.
omp_natives_dir() {
  if [ -n "${XDG_CACHE_HOME:-}" ] && [ -e "$XDG_CACHE_HOME/omp" ]; then
    printf '%s\n' "$XDG_CACHE_HOME/omp/natives"
  else
    printf '%s\n' "$HOME/.omp/natives"
  fi
}

# make_omp_home DIR — DIR becomes the HOME every Oh My Pi process of the run runs under (the daemon,
# so every pane, the controller, and each `omp` a lib runs), so the run's profile root is
# DIR/.omp/profiles/<name>, inside its work directory, and the operator's own ~/.omp/profiles is
# never written or deleted. Oh My Pi places a profile under its config root:
# os.homedir()/.omp/profiles/<name> (getProfileConfigRoot, @oh-my-pi/pi-utils dirs.ts), or
# profiles/<name> under the directory OMP_CONFIG_ROOT names, which the pinned build reads and which
# the driver's own shell is taken not to set.
# XDG_DATA_HOME moves only a named profile's data, and only once $XDG_DATA_HOME/omp/profiles/<name>
# exists, and neither PI_CONFIG_DIR nor OMP_CONFIG_ROOT reaches a pane: each places where Oh My Pi
# keeps the session a resume reads, which the runtime places itself, so a pane inherits neither and
# an operator may set neither (runtime.SessionPlacingNames,
# packages/daemon/internal/runtime/paneenv.go).
#
# DIR/.omp/natives links to the operator's native module cache, the directory omp_natives_dir
# prints. A fresh home would download that module again; removing DIR removes the link, never the
# cache. MISE_DATA_DIR and
# XDG_CONFIG_HOME are exported first as the operator's own, where each already resolves, so what the
# daemon itself runs under DIR finds what it did under the operator's HOME: `mise` the same pinned
# Oh My Pi, `secrets` its secretsd config (the daemon resolves provider_keys with it), and gh and jj
# their config. A pane inherits both, with the rest of the daemon's own environment less the names
# Legion owns (PaneEnvironment, packages/daemon/internal/runtime/tmux/environment.go): the runtime
# moves no XDG base directory, so a pane reads the directories the daemon reads, under the HOME
# this makes.
#
# jj reads a leading ~/ in a config value against HOME, which is DIR once the daemon runs, so an
# operator's `signing.key = "~/.ssh/<key>.pub"` would name a key inside DIR, where there is none.
# With `signing.behavior = "own"`, the first commit of every workspace clone the daemon makes (its
# author is the operator) then fails to sign, and no pane ever starts. So every ~/ value of the
# operator's jj config is pinned, in DIR/.jjconfig-operator-paths.toml, to the path it names under
# the operator's HOME, and JJ_CONFIG is exported as the operator's own config files (`jj config
# path --user`, which names jj's default files when JJ_CONFIG is unset) with that overlay last. A
# ~/ value this cannot pin (inside an array or table, or under a quoted key) fails the call,
# naming it. Panes commit as their App's identity (JJ_USER and JJ_EMAIL), which "own" never signs.
make_omp_home() {
  local natives overlay=$1/.jjconfig-operator-paths.toml listing files line
  local pinned='^([A-Za-z0-9_.-]+) = "~/([^"\\]*)"$'
  # Read before HOME moves, and without this run's own overlay (a second call on the same DIR sees
  # JJ_CONFIG naming it), so each value reads as the operator's jj reads it.
  files=$(jj config path --user | awk -v overlay="$overlay" '$0 != overlay' | paste -sd: -) ||
    { echo "make_omp_home: jj config path --user failed, so the operator's jj config cannot be named" >&2; return 1; }
  listing=$(JJ_CONFIG=$files jj config list --user) ||
    { echo "make_omp_home: jj config list --user failed, so the operator's ~/ jj paths cannot be pinned" >&2; return 1; }
  natives=$(omp_natives_dir)
  export MISE_DATA_DIR="${MISE_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/mise}"
  export XDG_CONFIG_HOME="${XDG_CONFIG_HOME:-$HOME/.config}"
  mkdir -p "$natives" "$1/.omp"
  : >"$overlay"
  while IFS= read -r line; do
    [[ $line == *'~/'* ]] || continue
    if [[ ! $line =~ $pinned ]]; then
      echo "make_omp_home: the operator's jj config value ${line%% = *} names a ~/ path this cannot pin to $HOME: $line" >&2
      return 1
    fi
    printf '%s = "%s/%s"\n' "${BASH_REMATCH[1]}" "$HOME" "${BASH_REMATCH[2]}" >>"$overlay"
  done <<<"$listing"
  # The overlay is last in JJ_CONFIG, so this wins over whatever fsmonitor backend the operator's
  # own config names (watchman, on a devbox that runs it): every jj the run's Oh My Pi processes
  # and this script's own workspace_jj calls run with no watchman, so a run never leaves the
  # operator's long-running watchman watching a workspace or clone this stage tore down. Signing
  # and identity are untouched: nothing above pins fsmonitor.*, so this is a pure addition.
  printf 'fsmonitor.backend = "none"\n' >>"$overlay"
  export JJ_CONFIG="$files:$overlay"
  # -T reads DIR/.omp/natives as the link's own name, never as a directory to put the link in: a
  # second call replaces the link (plain -s would write natives/natives into the operator's cache,
  # through the first link), and a real directory there fails the call instead of taking a link.
  ln -sfT "$natives" "$1/.omp/natives"
}

# omp_setup_wizard_off FILE: appends to FILE, the agent/config.yml of a profile the run writes under
# its own home, the setting that keeps Oh My Pi's first-run setup wizard shut. An interactive Oh My
# Pi in a terminal (`legion controller start` in a tmux pane, a person's session) opens the wizard
# ("Setup step 1 of 5", "Sign in to your providers") while the profile's setupVersion is below the
# build's CURRENT_SETUP_VERSION, so on a fresh profile the wizard blocks the session's first
# command and normal editor interaction (runInteractiveMode in packages/coding-agent/src/main.ts
# and selectSetupScenes in packages/tui/src/setup/wizard.ts, at the pin). `startup.setupWizard:
# false` shuts it whatever setup version the build counts to; `--mode rpc` never opens it. A named
# profile's own settings file is its agent/config.yml, and it inherits no other config.yml of the
# home (getProfileConfigRoot in @oh-my-pi/pi-utils dirs.ts). Only the working directory's project
# settings and PI_CONFIG_FILES overlays merge over it, so each profile the run writes carries the
# line.
omp_setup_wizard_off() {
  printf 'startup:\n  setupWizard: false\n' >>"$1"
}

# omp_session_unsets is env's -u options for the variables of the operator's own Oh My Pi session
# that no Oh My Pi a rig starts from that session may inherit: OMP_SESSION_ID, that session's id;
# OMPCODE, the mark Oh My Pi puts on the shells its bash tool spawns (buildSpawnEnv in
# @oh-my-pi/pi-utils procmgr.ts); PI_CONFIG_FILES, that session's settings overlays, which Oh My Pi
# lays over the profile it opens; ENVOY_NATS_URL, the NATS that session's Envoy plugin dials;
# LEGION_OMP_PATH, the Oh My Pi binary that `legion controller start` and the daemon run in place
# of omp_invocation (ResolveInvocation, packages/daemon/internal/omplaunch); and
# OMP_SESSION_EXCLUSIVE, the variable the runtime sets to 1 in a pane or pod that resumes a
# recorded Oh My Pi session, under which an Oh My Pi a rig resumes (--continue) exits rather than
# moving where another live process holds the session, and which `legion controller start` also
# drops from what it inherits (packages/daemon/cmd/legion/controller.go). `legion controller
# start` hands Oh My Pi its caller's environment, so every rig that runs it, or an interactive omp,
# from the operator's shell drops these first: `env "${omp_session_unsets[@]}" …` in an argv, and
# `env ${omp_session_unsets[*]} …` in a pane's shell command, which no name here needs quoted in.
# shellcheck disable=SC2034 # the scripts that source this file read it
omp_session_unsets=(-u OMP_SESSION_ID -u OMPCODE -u PI_CONFIG_FILES -u ENVOY_NATS_URL -u LEGION_OMP_PATH -u OMP_SESSION_EXCLUSIVE)
