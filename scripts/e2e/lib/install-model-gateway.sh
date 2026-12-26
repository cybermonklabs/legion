#!/usr/bin/env bash
set -euo pipefail

me=install-model-gateway
model=anthropic/claude-opus-4-8
# shellcheck source=lib/omp-home.sh
. "$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")")"/omp-home.sh

refuse() {
  echo "$me: $*" >&2
  exit 2
}
fail() {
  echo "$me: $*" >&2
  exit 1
}

profile=
home=
dest=
cache_dir=
have_profile=
have_home=
have_dest=
have_cache_dir=
while [ $# -gt 0 ]; do
  case "$1" in
  --profile)
    [ $# -ge 2 ] || refuse "--profile needs a value: the OMP profile to route"
    profile=$2 have_profile=1
    shift 2
    ;;
  --home)
    [ $# -ge 2 ] || refuse "--home needs a value: the HOME Oh My Pi runs under for the profile"
    home=$2 have_home=1
    shift 2
    ;;
  --dest)
    [ $# -ge 2 ] || refuse "--dest needs a value: the directory the key command is written to"
    dest=$2 have_dest=1
    shift 2
    ;;
  --cache-dir)
    [ $# -ge 2 ] || refuse "--cache-dir needs a value: the private directory the minted key is kept in"
    cache_dir=$2 have_cache_dir=1
    shift 2
    ;;
  *) refuse "unknown argument: $1 (usage: $0 --profile <name> --home <dir> --dest <dir> --cache-dir <dir>)" ;;
  esac
done
[ -n "$have_profile" ] || refuse "--profile is required: the OMP profile to route"
[ -n "$have_home" ] || refuse "--home is required: the HOME Oh My Pi runs under for the profile"
[ -n "$have_dest" ] || refuse "--dest is required: the directory the key command is written to"
[ -n "$have_cache_dir" ] || refuse "--cache-dir is required: the private directory the minted key is kept in"

trimmed=${profile#"${profile%%[![:space:]]*}"}
trimmed=${trimmed%"${trimmed##*[![:space:]]}"}
if [ -z "$trimmed" ] || [ "$trimmed" = default ]; then
  refuse "--profile '$profile' is OMP's default profile, the one plain \`omp\` uses; name a dedicated profile"
fi
[ -n "${HOME:-}" ] || refuse "HOME is unset or empty, so --home cannot be checked against it"
home=$(realpath -m -- "$home")
[ "$home" != "$(realpath -m -- "$HOME")" ] || refuse "--home $home is your own HOME; give the profile a home of its own (make_omp_home, lib/omp-home.sh)"
[ -d "$home/.omp" ] || refuse "--home $home has no .omp directory; make it with make_omp_home (lib/omp-home.sh)"
agent=$home/.omp/profiles/$profile/agent
for file in models.yml config.yml; do
  [ ! -e "$agent/$file" ] || refuse "$agent/$file exists; this installs a fresh profile's model route only"
done

hawk_token=$(command -v hawk-token) ||
  fail "hawk-token is not on PATH: it mints the gateway key from the operator's hawk login"
hawk_token=$(realpath -- "$hawk_token")
flock=$(command -v flock) || fail "flock is not on PATH: the key command holds a lock while it mints"
timeout=$(command -v timeout) || fail "timeout is not on PATH: the key command bounds its mint by it"
[ -n "${DBUS_SESSION_BUS_ADDRESS:-}" ] ||
  fail "DBUS_SESSION_BUS_ADDRESS is unset: hawk-token reads the hawk login from the keyring over the session bus"
gateway=$(bash "$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")")"/model-gateway-url.sh) || exit 1

dest=$(realpath -m -- "$dest")
case "$dest" in *[!A-Za-z0-9/._-]*) refuse "--dest $dest holds a character a plain \`!command\` word cannot" ;; esac
if [ -e "$dest" ] && { [ ! -d "$dest" ] || [ -n "$(ls -A -- "$dest")" ]; }; then
  refuse "--dest $dest exists and is not an empty directory"
fi
mkdir -p "$dest"
chmod 0700 "$dest"
key_command=$dest/hawk-token
log=$dest/hawk-token.log
[ -n "$cache_dir" ] || refuse "--cache-dir is empty"
cache_dir=$(realpath -m -- "$cache_dir")
if [ -e "$cache_dir" ] && { [ ! -d "$cache_dir" ] || [ -n "$(ls -A -- "$cache_dir")" ]; }; then
  refuse "--cache-dir $cache_dir exists and is not an empty directory"
fi
mkdir -p "$cache_dir"
chmod 0700 "$cache_dir"

unsets=()
sets=("HOME=$HOME" "DBUS_SESSION_BUS_ADDRESS=$DBUS_SESSION_BUS_ADDRESS")
for name in XDG_CONFIG_HOME XDG_CACHE_HOME XDG_DATA_HOME XDG_STATE_HOME XDG_RUNTIME_DIR; do
  if [ -n "${!name+set}" ]; then sets+=("$name=${!name}"); else unsets+=(-u "$name"); fi
done
{
  cat <<'EOF'
#!/bin/bash
# Written by scripts/e2e/lib/install-model-gateway.sh: hawk-token under the operator's HOME, session
# bus and XDG base directories, for this one command. Stdout is the gateway key.
#
# Each hawk-token run reads the hawk login from the keyring over the session bus, and the devbox's
# keyring daemon has died serving such a read, relocking the keyring until the operator unlocks it.
# So the key is minted once and kept, 0600, until 300 seconds before its JWT exp (for 300 seconds
# when it has none), and every call in that window gets it. A key the gateway refuses early is not
# re-minted: the proof's model turns fail, loudly.
#
# One call mints at a time: a wave of agents that starts as the kept key expires calls at once, and
# concurrent mints on a loaded box run past hawk-token's budget. A call that finds no kept key takes
# the lock beside the cache and looks again, minting only when the key is still missing; the rest
# wait on the lock and serve the key it kept.
#
# Oh My Pi kills a `!command` 10 s after starting it, so a call gives up at deadline_ms, waiting or
# minting, and logs why rather than dying mid-write. The installer's own call (--preflight) is in no
# agent's ten seconds, and is where hawk-token's first-run build (in the foreground, about a minute)
# happens on a fresh machine, so that one call has no deadline.
#
# Every agent's call appends its outcome to the record, one tab-separated line: time, caller pid,
# caller working directory, agent, outcome and detail. What each field holds, and the values agent
# and outcome take, is stated once, in lib/model-gateway-unserved.sh's header.
# The installer's preflight is no agent, so it is not recorded; a call that gets no key also says
# why on stderr, which is where the installer reads it. A caller whose environment names
# MODEL_GATEWAY_CALLS_FILE gets its line there too: that is for a harness that runs one agent per
# run and names a file of that run's own, which does not exist before the run
# (lib/model-gateway-unserved.sh --record).
EOF
  printf 'log=%q\n' "$log"
  printf 'cache=%q\n' "$cache_dir/hawk-token.key"
  printf 'record=%q\n' "$dest/hawk-token.calls"
  printf 'flock=%q\n' "$flock"
  printf 'timeout=%q\n' "$timeout"
  words=$(printf '%q ' "${unsets[@]}" "${sets[@]}" "$hawk_token")
  printf 'command=(%s)\n' "${words% }"
  cat "$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")")"/hawk-token.sh
} >"$key_command"
chmod 0700 "$key_command"

status=0
key=$(log="$log" cache="$cache_dir/hawk-token.key" record="$dest/hawk-token.calls" flock="$flock" timeout="$timeout" \
  /bin/bash "$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")")"/hawk-token.sh --preflight \
  "${unsets[@]}" "${sets[@]}" "$hawk_token" 2>"$cache_dir/hawk-token.preflight") || status=$?
reason=$(<"$cache_dir/hawk-token.preflight")
rm -f "$cache_dir/hawk-token.preflight"
if [ "$status" != 0 ]; then
  unset key
  if grep -qi keyring "$log"; then
    fail "the operator's keyring is locked, so hawk-token cannot read the hawk login: unlock it (the unlock-keyring skill) and rerun ($reason; log: $log)"
  fi
  fail "the preflight got no gateway key: ${reason:-$key_command exited $status and said nothing} (log: $log)"
fi
if ! [[ "$key" =~ ^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$ ]]; then
  unset key
  fail "$key_command printed something other than one JWT (log: $log)"
fi
unset key

mkdir -p "$agent"
cat >"$agent/models.yml" <<EOF
# Written by scripts/e2e/lib/install-model-gateway.sh: anthropic through the Hawk model gateway,
# keyed by the operator's hawk login. The gateway reads the key from x-api-key; OMP caches the
# command's value for the process and runs it again on a 401. OMP runs a !command through
# /bin/sh -c, so exec makes the key command the process OMP started.
providers:
  anthropic:
    baseUrl: $gateway
    apiKey: "!exec $key_command"
    headers:
      X-Api-Key: "!exec $key_command"
EOF
cat >"$agent/config.yml" <<EOF
# Written by scripts/e2e/lib/install-model-gateway.sh. The gateway is the one model route, and Oh
# My Pi falls back from a failing provider without a word: with the key command failing, a pane
# answered from amazon-bedrock/us.anthropic.claude-opus-4-8 on the devbox's instance role, and a
# Stage 3 retro's scout subagent ran on Bedrock's openai.gpt-oss-120b. enabledModels holds every
# session's own model to anthropic, so a pane without the key refuses to start. Subagents and
# retries choose from every enabled provider instead, so each one a pane can use without the
# gateway is disabled: Bedrock twice (the instance role is its key), Google (Stage 2's provider-key
# path hands panes GEMINI_API_KEY), and the local servers OMP uses with no key. Every role is the
# one model: the gateway answers claude-haiku-4-5, which OMP gave that scout next, with 404. The
# daemon's boot gate refuses to start without the roles Legion's task agents name.
enabledModels:
  - anthropic/*
disabledProviders:
  - amazon-bedrock
  - bedrock-mantle
  - google
  - ollama
  - llama.cpp
  - lm-studio
modelRoles:
  default: $model
  smol: $model
  slow: $model
  vision: $model
  plan: $model
  commit: $model
  tiny: $model
  task: $model
  advisor: $model
  review: $model
  oracle: $model
  deep: $model
EOF
omp_setup_wizard_off "$agent/config.yml"
echo "$me: OMP profile $profile routes $model through LEGION_E2E_MODEL_GATEWAY_URL, keyed by $key_command" >&2
printf '%s\n' "$key_command"
