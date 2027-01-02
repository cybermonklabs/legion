#!/usr/bin/env bash
set -euo pipefail

me=install-key-file-model-route
model=anthropic/claude-opus-4-8
case ${BASH_SOURCE[0]} in */*) installer_dir=${BASH_SOURCE[0]%/*} ;; *) installer_dir=. ;; esac
# shellcheck source=lib/model-endpoint.sh
. "$installer_dir/model-endpoint.sh"
# shellcheck source=lib/omp-home.sh
. "$installer_dir/omp-home.sh"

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
base_url=$anthropic_base_url
loopback_proxy=
have_profile=
have_home=
have_dest=
have_key_dir=
have_key_file=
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
  --base-url)
    [ $# -ge 2 ] || refuse "--base-url needs a value: the model endpoint's base URL"
    base_url=$2
    shift 2
    ;;
  --loopback-proxy)
    [ $# -ge 2 ] || refuse "--loopback-proxy needs a loopback HTTP URL"
    loopback_proxy=$2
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
[ -n "$have_key_file" ] || refuse "--key-file is required: the file holding the plaintext Anthropic key"
why=$(model_base_url_refusal "$base_url")
[ -z "$why" ] || refuse "--base-url $why"
if [ -n "$loopback_proxy" ]; then
  [[ $base_url = https://model-gateway.internal.theorem.dev && $loopback_proxy =~ ^http://127\.0\.0\.1:[1-9][0-9]{0,4}$ ]] ||
    refuse "--loopback-proxy needs an HTTP URL on 127.0.0.1 and the managed gateway as --base-url"
fi
provider_url=${loopback_proxy:-$base_url}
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

resolved_key_file=$(realpath -e -- "$key_file" 2>/dev/null) || refuse "--key-file $key_file does not exist"
key_file=$resolved_key_file
[ -f "$key_file" ] && [ -r "$key_file" ] || refuse "--key-file $key_file is not a readable regular file"
perms=$(stat -c '%a:%u' -- "$key_file") || refuse "--key-file $key_file: stat failed"
case "$perms" in
  [0-7]00:*) ;;
  640:0)
    [ "$resolved_key_file" = "$(realpath -e -- /var/run/model-gateway-key/key 2>/dev/null)" ] ||
      refuse "--key-file has group access and is not the managed gateway mount"
    ;;
  *) refuse "--key-file has unsafe permissions; use mode 600 or the managed gateway mount" ;;
esac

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
"$dest/") refuse "--key-dir $key_dir is --dest: the key command's own script, which bakes in --key-file's path, must not sit where the call record is kept" ;;
"$dest/"*) refuse "--key-dir $key_dir is inside --dest $dest: the key command's own script must not sit where the call record is kept" ;;
esac
case "$dest/" in
"$key_dir/"*) refuse "--dest $dest is inside --key-dir $key_dir: the call record must not sit where the key command's own script, which bakes in --key-file's path, is kept" ;;
esac
if [ -e "$key_dir" ] && { [ ! -d "$key_dir" ] || [ -n "$(ls -A -- "$key_dir")" ]; }; then
  refuse "--key-dir $key_dir exists and is not an empty directory"
fi
mkdir -p "$key_dir"
chmod 0700 "$key_dir"
key_command=$key_dir/anthropic-key

{
  cat <<'EOF'
#!/bin/bash
# Written by scripts/e2e/lib/install-key-file-model-route.sh: reads a plaintext Anthropic key from
# a fixed path, fresh, on every call. Stdout is the key.
#
# Every agent's call appends its outcome to the record, one tab-separated line: time, caller pid,
# caller working directory, agent, outcome and detail. What each field holds, and the values agent
# and outcome take, is stated once, in lib/model-gateway-unserved.sh's header; this route's own
# outcomes are only served and failed (a key file is never minted and never times out, so there is
# nothing for timeout or killed to mean here).
EOF
  printf 'log=%q\n' "$log"
  printf 'record=%q\n' "$dest/anthropic-key.calls"
  printf 'key_file=%q\n' "$key_file"
  cat "$installer_dir/anthropic-key.sh"
} >"$key_command"
chmod 0700 "$key_command"

status=0
key=$("$key_command" --preflight 2>"$key_dir/anthropic-key.preflight") || status=$?
reason=$(<"$key_dir/anthropic-key.preflight")
rm -f "$key_dir/anthropic-key.preflight"
if [ "$status" != 0 ]; then
  unset key
  fail "the preflight got no key from --key-file $key_file: ${reason:-$key_command exited $status and said nothing} (log: $log)"
fi
[ -n "$key" ] || fail "$key_file is empty (log: $log)"
unset key

mkdir -p "$agent"
cat >"$agent/models.yml" <<EOF
# Written by scripts/e2e/lib/install-key-file-model-route.sh: anthropic at --base-url's endpoint,
# keyed from --key-file. OMP caches the command's value for the process and runs it again on a 401,
# so a key the operator rotates mid-run is picked up on the very next 401, not instantly. OMP runs a
# !command through /bin/sh -c, so exec makes the key command the process OMP started.
providers:
  anthropic:
    baseUrl: $provider_url
    auth: apiKey
    api: anthropic-messages
    apiKey: "!exec $key_command"
    headers:
      X-Api-Key: "!exec $key_command"
EOF
openai_models=()
if [ "$base_url" = https://model-gateway.internal.theorem.dev ]; then
  openai_models=(gpt-6.2-sol-daybreak gpt-6.2-sol gpt-6.1-sol-flex)
  {
    cat <<EOF
  openai:
    baseUrl: $provider_url/v1
    auth: apiKey
    api: openai-responses
    apiKey: "!exec $key_command"
    models:
EOF
    for id in "${openai_models[@]}"; do
      printf '      - id: %s\n        name: %s\n        reasoning: true\n' "$id" "$id"
    done
  } >>"$agent/models.yml"
fi
cat >"$agent/config.yml" <<EOF
# These model families use the same configured gateway. Keep the other built-in
# providers out of this isolated profile so a missing gateway key cannot route
# the proof through another provider.
enabledModels:
  - $model
EOF
for id in "${openai_models[@]}"; do printf '  - openai/%s\n' "$id" >>"$agent/config.yml"; done
cat >>"$agent/config.yml" <<EOF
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
echo "$me: OMP profile $profile routes $model to $provider_url, keyed by $key_command from $key_file" >&2
printf '%s\n' "$key_command"
