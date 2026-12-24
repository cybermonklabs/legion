#!/usr/bin/env bash
set -euo pipefail

me=install-key-file-model-route
model=anthropic/claude-opus-4-8
# shellcheck source=lib/model-endpoint.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/model-endpoint.sh"
# shellcheck source=lib/omp-home.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/omp-home.sh"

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
key_dir=
key_file=
audience=
base_url=$anthropic_base_url
have_profile=
have_home=
have_dest=
have_key_dir=
have_key_file=
have_audience=
have_base_url=
while [ $# -gt 0 ]; do
  case $1 in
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
    [ $# -ge 2 ] || refuse "--dest needs a value: the directory the key command's call record is written to"
    dest=$2 have_dest=1
    shift 2
    ;;
  --key-dir)
    [ $# -ge 2 ] || refuse "--key-dir needs a value: the directory the key command's own script is written to"
    key_dir=$2 have_key_dir=1
    shift 2
    ;;
  --key-file)
    [ $# -ge 2 ] || refuse "--key-file needs a value: the file holding the plaintext Anthropic key"
    key_file=$2 have_key_file=1
    shift 2
    ;;
  --id-token-audience)
    [ $# -ge 2 ] || refuse "--id-token-audience needs a value: the audience of the metadata server's identity token"
    audience=$2 have_audience=1
    shift 2
    ;;
  --base-url)
    [ $# -ge 2 ] || refuse "--base-url needs a value: the model endpoint's base URL"
    base_url=$2 have_base_url=1
    shift 2
    ;;
  --model)
    [ $# -ge 2 ] || refuse "--model needs a value: the anthropic model every role runs, as anthropic/<id>"
    model=$2
    shift 2
    ;;
  *) refuse "unknown argument $1" ;;
  esac
done
[ -n "$have_profile" ] || refuse "--profile is required: the OMP profile to route"
[ -n "$have_home" ] || refuse "--home is required: the HOME Oh My Pi runs under for the profile"
[ -n "$have_dest" ] || refuse "--dest is required: the directory the key command's call record is written to"
[ -n "$have_key_dir" ] || refuse "--key-dir is required: the directory the key command's own script is written to"
[ -z "$have_key_file" ] || [ -z "$have_audience" ] ||
  refuse "--key-file and --id-token-audience each name the key's source: give one"
[ -n "$have_key_file$have_audience" ] ||
  refuse "--key-file or --id-token-audience is required: the file holding the plaintext Anthropic key, or the audience of the metadata server's identity token"
[ -z "$have_audience" ] || [ -n "$have_base_url" ] ||
  refuse "--id-token-audience needs --base-url: the identity token goes to the endpoint named for it, never to Anthropic's own"
why=$(model_base_url_refusal "$base_url")
[ -z "$why" ] || refuse "--base-url $why"
[[ $model =~ ^anthropic/[A-Za-z0-9][A-Za-z0-9._-]*$ ]] ||
  refuse "--model $model is no model of the anthropic provider: name one as anthropic/<id>, an id --base-url's endpoint serves"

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

if [ -n "$have_key_file" ]; then
  resolved_key_file=$(realpath -e -- "$key_file" 2>/dev/null) || refuse "--key-file $key_file does not exist"
  key_file=$resolved_key_file
  [ -f "$key_file" ] || refuse "--key-file $key_file is not a regular file"
  perms=$(stat -c %a -- "$key_file") || refuse "--key-file $key_file: stat failed"
  case $perms in
  [0-7]00) ;;
  *) refuse "--key-file $key_file is mode $perms: group or other can read it; chmod 600 it (it holds a plaintext Anthropic key)" ;;
  esac
  key_source="--key-file $key_file"
else
  key_source="the metadata server's identity token for --id-token-audience $audience"
fi

dest=$(realpath -m -- "$dest")
case "$dest" in *[!A-Za-z0-9/._-]*) refuse "--dest $dest holds a character a plain \`!command\` word cannot" ;; esac
if [ -e "$dest" ] && { [ ! -d "$dest" ] || [ -n "$(ls -A -- "$dest")" ]; }; then
  refuse "--dest $dest exists and is not an empty directory"
fi
mkdir -p "$dest"
chmod 0700 "$dest"
log=$dest/anthropic-key.log

key_dir=$(realpath -m -- "$key_dir")
case "$key_dir" in *[!A-Za-z0-9/._-]*) refuse "--key-dir $key_dir holds a character a plain \`!command\` word cannot" ;; esac
case "$key_dir/" in
"$dest/") refuse "--key-dir $key_dir is --dest: the key command's own script, which bakes in the key's source, must not sit where the call record is kept" ;;
"$dest/"*) refuse "--key-dir $key_dir is inside --dest $dest: the key command's own script must not sit where the call record is kept" ;;
esac
case "$dest/" in
"$key_dir/"*) refuse "--dest $dest is inside --key-dir $key_dir: the call record must not sit where the key command's own script, which bakes in the key's source, is kept" ;;
esac
if [ -e "$key_dir" ] && { [ ! -d "$key_dir" ] || [ -n "$(ls -A -- "$key_dir")" ]; }; then
  refuse "--key-dir $key_dir exists and is not an empty directory"
fi
mkdir -p "$key_dir"
chmod 0700 "$key_dir"
key_command=$key_dir/anthropic-key

{
  echo '#!/bin/bash'
  if [ -n "$have_key_file" ]; then
    cat <<'EOF'
# Written by scripts/e2e/lib/install-key-file-model-route.sh: reads a plaintext Anthropic key from
# a fixed path, fresh, on every call. Stdout is the key.
EOF
  else
    cat <<'EOF'
# Written by scripts/e2e/lib/install-key-file-model-route.sh: takes the Google identity token for a
# fixed audience from the metadata server, fresh, on every call. Stdout is the token.
EOF
  fi
  cat <<'EOF'
#
# Every agent's call appends its outcome to the record, one tab-separated line: time, caller pid,
# caller working directory, agent, outcome and detail. What each field holds, and the values agent
# and outcome take, is stated once, in lib/model-gateway-unserved.sh's header. This route's own
# outcomes are only served and failed:
EOF
  if [ -n "$have_key_file" ]; then
    cat <<'EOF'
# a key file is never minted and never times out, so there is nothing for timeout or killed to mean
# here.
EOF
  else
    cat <<'EOF'
# curl's --max-time 8, under the 10 s Oh My Pi gives a key command, ends a stalled metadata call as
# failed.
EOF
  fi
  printf 'log=%q\n' "$log"
  printf 'record=%q\n' "$dest/anthropic-key.calls"
  if [ -n "$have_key_file" ]; then
    printf 'key_file=%q\n' "$key_file"
  else
    printf 'audience=%q\n' "$audience"
  fi
  cat <<'EOF'
set -o pipefail
umask 077
case "${1-}" in
"") preflight= ;;
--preflight) preflight=1 ;;
*)
  echo "anthropic-key key command: unknown argument $1 (Oh My Pi passes none; the installer passes --preflight)" >&2
  exit 2
  ;;
esac
# The call's clock starts with its own process: the profile names it `!exec <path>`, so the /bin/sh
# Oh My Pi starts execs this file, and its process start is that of Oh My Pi's call. Its PPID, the
# pid the log names, is the Oh My Pi process that ran the call (install-model-gateway.sh's own key
# command measured this the same way on 18.2.9: a child of the agent's own omp, not the agent's
# pid).
TZ=UTC printf '%(%FT%TZ)T invoked by pid %s\n' -1 "$PPID" >>"$log"
# PWD names the directory Oh My Pi ran the call in, physically.
cd -P . || exit
# The caller as the record's agent field names it (lib/model-gateway-unserved.sh's header).
agent=${LEGION_ROLE:-}${LEGION_ROLE:+${LEGION_GENERATION:+/$LEGION_GENERATION}}
agent=${agent:--}
# record OUTCOME DETAIL appends an agent's call to the record, and to the caller's
# MODEL_GATEWAY_CALLS_FILE when its environment names one. No field is empty: read splits on runs
# of tabs. The installer's preflight is no agent, so it is not recorded, the same rule
# install-model-gateway.sh's hawk-token key command follows.
record() {
  [ -z "$preflight" ] || return 0
  local at line detail=${2//[$'\t\n']/ }
  TZ=UTC printf -v at '%(%FT%TZ)T' -1
  printf -v line '%s\t%s\t%s\t%s\t%s\t%s' "$at" "$PPID" "${PWD//[$'\t\n']/ }" "${agent//[$'\t\n']/ }" "$1" "${detail:--}"
  printf '%s\n' "$line" >>"$record"
  [ -z "${MODEL_GATEWAY_CALLS_FILE:-}" ] || printf '%s\n' "$line" >>"$MODEL_GATEWAY_CALLS_FILE"
}
EOF
  if [ -n "$have_key_file" ]; then
    cat <<'EOF'
if key=$(<"$key_file"); then
  detail="empty"
else
  detail="could not read"
fi
if [ -z "${key:-}" ]; then
  record failed "$detail $key_file"
  TZ=UTC printf '%(%FT%TZ)T no key for pid %s: %s %s\n' -1 "$PPID" "$detail" "$key_file" >>"$log"
  echo "anthropic-key key command: no key (failed): $detail $key_file" >&2
  exit 1
fi
record served "read from $key_file"
printf '%s\n' "$key"
EOF
  else
    cat <<'EOF'
detail=
token=$(curl -fsS --max-time 8 -H 'Metadata-Flavor: Google' \
  "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=$audience&format=full") ||
  detail="curl exited $?"
[ -n "$detail" ] || [ -n "$token" ] || detail=empty
if [ -n "$detail" ]; then
  record failed "$detail for audience $audience"
  TZ=UTC printf '%(%FT%TZ)T no token for pid %s: %s for audience %s\n' -1 "$PPID" "$detail" "$audience" >>"$log"
  echo "anthropic-key key command: no token (failed): $detail for audience $audience" >&2
  exit 1
fi
record served "identity token for audience $audience"
printf '%s\n' "$token"
EOF
  fi
} >"$key_command"
chmod 0700 "$key_command"

status=0
key=$("$key_command" --preflight 2>"$key_dir/anthropic-key.preflight") || status=$?
reason=$(<"$key_dir/anthropic-key.preflight")
rm -f "$key_dir/anthropic-key.preflight"
if [ "$status" != 0 ]; then
  unset key
  fail "the preflight got no key from $key_source: ${reason:-$key_command exited $status and said nothing} (log: $log)"
fi
[ -n "$key" ] || fail "$key_source is empty (log: $log)"
unset key

mkdir -p "$agent"
cat >"$agent/models.yml" <<EOF
# Written by scripts/e2e/lib/install-key-file-model-route.sh: anthropic at --base-url's endpoint,
# keyed by the key command it wrote. OMP caches the command's value for the process and runs it
# again on a 401, so a key that changes mid-run (a key file the operator rotates, an identity token
# that expires) is picked up on the very next 401, not instantly. OMP runs a !command through
# /bin/sh -c, so exec makes the key command the process OMP started.
providers:
  anthropic:
    baseUrl: $base_url
    auth: apiKey
    api: anthropic-messages
    apiKey: "!exec $key_command"
    headers:
      X-Api-Key: "!exec $key_command"
EOF
cat >"$agent/config.yml" <<EOF
# Written by scripts/e2e/lib/install-key-file-model-route.sh. The --base-url endpoint is the one
# model route, and Oh My Pi falls back from a failing provider without a word: with the key command
# failing, install-model-gateway.sh measured a pane answering from
# amazon-bedrock/us.anthropic.claude-opus-4-8 on the devbox's instance role, and a Stage 3 retro's
# scout subagent on Bedrock's openai.gpt-oss-120b. enabledModels holds every session's own model to
# anthropic, so a pane without the key refuses to start. Subagents and retries choose from every
# enabled provider instead, so each one a pane can use without the key is disabled: Bedrock
# twice (the instance role is its key), Google (Stage 2's provider-key path hands panes
# GEMINI_API_KEY), and the local servers OMP uses with no key. Every role is the one model. The
# daemon's boot gate refuses to start without the roles Legion's task agents name.
enabledModels:
  - $model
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
echo "$me: OMP profile $profile routes $model straight to $base_url, keyed by $key_command from $key_source" >&2
printf '%s\n' "$key_command"
