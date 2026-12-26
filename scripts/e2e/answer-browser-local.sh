#!/usr/bin/env bash
# A3 on the real local services. Run inside a non-root Linux network namespace with only loopback
# up. The caller supplies already built pinned binaries, web dist, and Chromium; this script does
# not install/download anything, run a Legion worker, or need GitHub credentials.
# Build answer-kind.test with the e2e tag and the broker overlay from lib/answer-loop-broker.sh.
set -Eeuo pipefail
umask 077

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
note() { printf '%s\n' "$1" >&2; }
fail() { printf 'A3 fixture: %s\n' "$1" >&2; exit 1; }
[ "$#" = 5 ] || fail 'usage: bash scripts/e2e/answer-browser-local.sh ABS_BIN_DIR ABS_POSTGRES_ROOT ABS_OMP_BIN ABS_DISPATCH_WEB_DIST ABS_NEW_EVIDENCE_DIR'
bin=$1 pg=$2 omp=$3 web=$4 evidence=$5
for path in "$@"; do [[ $path == /* ]] || fail "not an absolute path: $path"; done
[[ $(id -u) != 0 ]] || fail 'Postgres needs a non-root uid in the isolated network namespace'
ip -j link show | jq -e '
  [.[] | select(.flags | index("UP")) | .ifname] == ["lo"]
' >/dev/null || fail 'prepare a private network namespace with only lo up before starting any services'
for name in answer-kind.test legion listener dispatch cipherd dev-oidc-issuer fixturebuckets nats-server gh tmux jj; do
  [ -x "$bin/$name" ] || fail "missing prebuilt $bin/$name"
done
for name in initdb pg_ctl psql; do [ -x "$pg/bin/$name" ] || fail "missing $pg/bin/$name"; done
for file in lib/vector.so lib/pg_textsearch.so share/extension/vector.control share/extension/pg_textsearch.control; do
  [ -r "$pg/$file" ] || fail "the pinned Postgres tree is missing $pg/$file"
done
[ -x "$omp" ] && [ -r "$web/index.html" ] || fail 'the pinned Oh My Pi and Dispatch web build are required'
[[ ${PLAYWRIGHT_BROWSERS_PATH:-} == /* && -d $PLAYWRIGHT_BROWSERS_PATH ]] || fail 'set PLAYWRIGHT_BROWSERS_PATH to the existing absolute pinned Chromium directory'
bun_bin=$(command -v bun)
[[ $bun_bin == /* && -x $bun_bin ]] || fail 'bun must resolve to an absolute executable'
mkdir -m 0700 -- "$evidence" || fail 'use a fresh evidence directory'
work=$(mktemp -d /tmp/answer-a3.XXXXXXXX)
mkdir -p "$evidence/logs" "$work/bin" "$work/branch" "$work/home" "$work/daemon-home" "$work/state" "$work/state/bin" "$work/pg-sock" "$work/nats" "$work/tmp"
export LEGION_E2E_RUN=$work
export HOME="$work/home" XDG_CONFIG_HOME="$work/home/.config" XDG_CACHE_HOME="$work/home/.cache" XDG_DATA_HOME="$work/home/.local/share"
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1,localhost no_proxy=127.0.0.1,localhost
export PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1
export LD_LIBRARY_PATH="$pg/lib"
timeout_hook=
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR source=lib/answer-loop-broker.sh
. "$root/scripts/e2e/lib/answer-loop-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/answer-daemon-start.sh
. "$root/scripts/e2e/lib/answer-daemon-start.sh"

cleanup_a3() {
  local result=$?
  trap - EXIT
  stop_pid "${daemon_pid:-}"
  stop_pid "${dispatch_pid:-}"
  stop_pid "${listener_pid:-}"
  stop_pid "${model_pid:-}"
  stop_pid "${answer_broker_pid:-}"
  stop_pid "${answer_broker_issuer_pid:-}"
  stop_pid "${dispatch_identity_issuer_pid:-}"
  stop_pid "${nats_pid:-}"
  stop_pid "${daemon_keeper_pid:-}"
  stop_pid "${dispatch_keeper_pid:-}"
  stop_pid "${listener_keeper_pid:-}"
  if [ -n "${pg_pid:-}" ] && [ "$(proc_start "$pg_pid")" = "${started_at[$pg_pid]:-}" ]; then
    "$pg/bin/pg_ctl" -D "$work/pg-data" -m fast -w stop >>"$evidence/logs/postgres.log" 2>&1 || result=1
  fi
  note "A3 evidence: $evidence; private scratch: $work"
  exit "$result"
}
trap cleanup_a3 EXIT
trap 'exit 130' INT TERM

# The broker helper supplies the same real issuer, pod-session registration and delegation
# used by the hosted proof. Nothing here widens the broker configuration or the daemon overlay.
stores=files
store=files
mode=workflow
run_tag=$(( $$ % 1000000 ))
project=ALF$run_tag
login=smoke

# The daemon checks the installed plugin's API contract at boot. Use the same
# checkout's real release packs, not a fixture manifest or a relaxed boot gate.
for plugin in pi-envoy pi-legion; do
  plugin_dir=$work/plugins/$plugin
  archive=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" "$plugin" "$plugin_dir-pack") ||
    fail "could not pack the checkout's $plugin"
  mkdir -p "$plugin_dir"
  tar -xzf "$archive" -C "$plugin_dir" --strip-components=1
  env -i "PATH=$PATH" "HOME=$work/daemon-home" OMP_PROFILE=browser "$omp" plugin install "$plugin_dir" \
    >>"$evidence/logs/plugins.log" 2>&1 || fail "could not install $plugin in the offline browser profile; see logs/plugins.log"
done
ln -s "$bin/dev-oidc-issuer" "$work/bin/dev-oidc-issuer"
ln -s "$bin/cipherd" "$work/branch/envoy-broker"
for name in gh tmux jj; do ln -s "$bin/$name" "$work/bin/$name"; done
for token in envoy dispatch operator model; do
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/$token-token"
done
printf 'Authorization: Bearer %s\n' "$(<"$work/envoy-token")" >"$work/envoy-header"
printf 'Authorization: Bearer %s\n' "$(<"$work/dispatch-token")" >"$work/dispatch-header"

"$pg/bin/initdb" -D "$work/pg-data" -U postgres --auth=trust -E UTF8 --locale=C >"$evidence/logs/postgres.log" 2>&1
for _ in 1 2 3 4 5; do
  port_pg=$((10000 + RANDOM % 1000))
  if "$pg/bin/pg_ctl" -D "$work/pg-data" -l "$evidence/logs/postgres.log" -w -t 60 \
    -o "-p $port_pg -h 127.0.0.1 -k $work/pg-sock -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off" start >/dev/null; then
    read -r pg_pid <"$work/pg-data/postmaster.pid"
    record_start "$pg_pid" || fail 'private Postgres did not stay running'
    break
  fi
done
[ -n "${pg_pid:-}" ] || fail 'private Postgres did not start'
pg_base="postgres://postgres@127.0.0.1:$port_pg"
for db in dispatch legion answer_broker; do "$pg/bin/psql" -X -v ON_ERROR_STOP=1 "$pg_base/postgres" -c "CREATE DATABASE $db"; done
"$pg/bin/psql" -X -v ON_ERROR_STOP=1 "$pg_base/dispatch" -c 'CREATE EXTENSION IF NOT EXISTS vector'

start_process nats "$bin/nats-server" -js -a 127.0.0.1 -p -1 -sd "$work/nats"
await_start nats "$nats_pid" 60 'private NATS' grep -q 'Server is ready' "$evidence/logs/nats.log"
port_nats=$(report_port "$evidence/logs/nats.log" 'Listening for client connections on [^ ]*:') || fail 'NATS reported no port'
nats_url=nats://127.0.0.1:$port_nats
provision_fixture_buckets "$bin/fixturebuckets" "$nats_url" "$evidence/logs/buckets.log"
dispatch_identity_start "$bin/dev-oidc-issuer"
answer_broker_start

keep_port listener_keeper port_listener
setting_flags "HOME=$HOME" "NATS_URLS=$nats_url" ENVOY_LISTEN_HOST=127.0.0.1 \
  ENVOY_MACHINE_ID=answer-browser-fixture "ENVOY_API_TOKEN=$(<"$work/envoy-token")" "${dispatch_identity_listener_env[@]}"
start_kept listener listener_keeper ENVOY_LISTEN_FD "${setting_flags[@]}" --env 'PORT={port}' -- "$bin/listener"
listener_base=http://127.0.0.1:$port_listener
await_start listener "$listener_pid" 60 'real Envoy listener' curl -fsS --max-time 5 -H "@$work/envoy-header" "$listener_base/v1/sessions"

keep_port dispatch_keeper port_dispatch
dispatch_base=http://127.0.0.1:$port_dispatch
setting_flags "HOME=$HOME" "DATABASE_URL=$pg_base/dispatch?sslmode=disable" "NATS_URLS=$nats_url" \
  "ENVOY_URL=$listener_base" "ENVOY_TOKEN=$(<"$work/envoy-token")" "DISPATCH_AGENT_TOKEN=$(<"$work/dispatch-token")" \
  "DISPATCH_SERVER_URL=$dispatch_base" DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_IDENTITY=header:X-Dispatch-User \
  DISPATCH_IDENTITY_HEADER_TRUSTED=1 "DISPATCH_WEB_DIST=$web" DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_EMBEDDER_OFF=1 \
  "${dispatch_identity_dispatch_env[@]}" "${answer_broker_dispatch_env[@]}"
start_kept dispatch dispatch_keeper DISPATCH_LISTEN_FD "${setting_flags[@]}" --env 'DISPATCH_PORT={port}' -- "$bin/dispatch"
await_start dispatch "$dispatch_pid" 120 'real Dispatch and its web application' curl -fsS --max-time 5 "$dispatch_base/api/v1"

dispatch_write() {
  curl -fsS --max-time 15 -X "$1" -H "X-Dispatch-User: $login" -H 'Content-Type: application/json' \
    --data-binary "$3" "$dispatch_base/api/v1/$2"
}
dispatch_write POST projects "$(jq -cn --arg key "$project" '{key:$key,name:"A3 browser fixture"}')" >/dev/null
dispatch_write PUT "projects/$project/default-repository" '{"repo":"acme/widgets"}' >/dev/null
issue=$(dispatch_write POST issues "$(jq -cn --arg project "$project" '{project:$project,title:"Stopped tester and reviewer",force:true}')" | jq -er .key)
dispatch_write PATCH "issues/$issue" '{"status":"done"}' >/dev/null

# These are genuine files-store records that the real answer process resumes. No Legion worker,
# pane, claim registration or process is created. Backfill discovers both by saved title and role.
profile_home=$work/daemon-home/.omp/profiles/browser/agent
session_dir=$profile_home/sessions/--a3-fixture--
mkdir -p "$session_dir" "$work/transcript-cwd"
seed_stopped() {
  local role=$1 fact=$2 session token stamp path
  read -r session </proc/sys/kernel/random/uuid
  token=legion-${project,,}-${issue,,}-$role
  stamp=$(date -u +%Y-%m-%dT%H-%M-%S-%3NZ)
  path=$session_dir/${stamp}_${session}.jsonl
  jq -cn --arg session "$session" --arg at "$(date -u +%FT%T.%3NZ)" \
    --arg cwd "$work/transcript-cwd" --arg title "Legion $role · $issue" --arg token "$token" --arg fact "$fact" '
    {type:"session",version:3,id:$session,timestamp:$at,cwd:$cwd,title:$title,titleSource:"auto"},
    {type:"model_change",id:"a3000001",parentId:null,timestamp:$at,model:"anthropic/claude-sonnet-5-5"},
    {type:"message",id:"a3000002",parentId:"a3000001",timestamp:$at,message:{role:"user",
       content:[{type:"text",text:"Remember the marker from your last finding."}],timestamp:1}},
    {type:"message",id:"a3000003",parentId:"a3000002",timestamp:$at,message:{role:"assistant",
       content:[{type:"text",text:("I recorded marker " + $fact + ".")}],api:"anthropic-messages",provider:"anthropic",
       model:"claude-sonnet-5-5",usage:{input:1,output:1,cacheRead:0,cacheWrite:0,totalTokens:2,cost:{input:0,output:0,cacheRead:0,cacheWrite:0,total:0}},stopReason:"stop",timestamp:2}},
    {type:"custom",customType:"envoy-role-claim",id:"a3000004",parentId:"a3000003",timestamp:$at,data:{role:$token}}
  ' >"$path"
  jq -cn --arg issue "$issue" --arg session "$session" --arg role "$role" --arg token "$token" --arg fact "$fact" \
    '{issue:$issue,session:$session,role:$role,token:$token,fact:$fact}'
}
tester=$(seed_stopped tester A3-VIOLET-FINCH-17)
alternate=$(seed_stopped reviewer A3-AMBER-KITE-42)
jq -cn --arg base "$dispatch_base" --arg login "$login" --argjson tester "$tester" --argjson alternate "$alternate" \
  '{base:$base,login:$login,tester:$tester,alternate:$alternate}' >"$evidence/fixture.json"
for agent in "$tester" "$alternate"; do answer_broker_register "$(jq -er .session <<<"$agent")"; done

# Backfill advertises the saved sessions to Envoy, but Collaborators reads Dispatch's own history.
# Publish the fixture's past holders and then clear the set: neither role is currently held.
publish_holders() {
  jq -cn --arg actor "legion-daemon:$project" --argjson holders "$1" \
    '{actor:{kind:"session",id:$actor},holders:$holders}' |
    curl -fsS --max-time 15 -X PUT -H "@$work/dispatch-header" -H 'Content-Type: application/json' \
      --data-binary @- "$dispatch_base/api/v1/issues/$issue/role-holders"
}
holders=$(jq -cn --argjson tester "$tester" --argjson alternate "$alternate" \
  '[$tester, $alternate] | map({role,session})')
publish_holders "$holders" >/dev/null
publish_holders '[]' >/dev/null

start_process model "$bin/answer-kind.test" proof-browser-model
await_start model "$model_pid" 30 'the offline Anthropic stand-in' grep -q 'browser model listening url=' "$evidence/logs/model.log"
model_base=$(sed -n 's/^browser model listening url=//p' "$evidence/logs/model.log")
[[ $model_base =~ ^http://127\.0\.0\.1:[1-9][0-9]*$ ]] || fail 'the fixture model did not report a loopback endpoint'
cat >"$profile_home/models.yml" <<EOF
providers:
  anthropic:
    baseUrl: $model_base
    api: anthropic-messages
    apiKey: '!cat $work/model-token'
    models:
      - {id: claude-sonnet-5-5, name: Fixture, reasoning: false, input: [text], contextWindow: 200000, maxTokens: 8192}
EOF
cat >"$profile_home/config.yml" <<'EOF'
startup:
  setupWizard: false
defaultThinkingLevel: off
enabledModels: [anthropic/claude-sonnet-5-5]
modelRoles:
  default: anthropic/claude-sonnet-5-5
  deep: anthropic/claude-sonnet-5-5
  oracle: anthropic/claude-sonnet-5-5
  review: anthropic/claude-sonnet-5-5
EOF

keep_port daemon_keeper port_daemon
config=$work/legion.yaml
cat >"$config" <<EOF
project: $project
bind: 127.0.0.1
port: $port_daemon
state_dir: $work/state
operator_token_file: $work/operator-token
postgres_dsn: $pg_base/legion?sslmode=disable
envoy_url: $listener_base
envoy_token_file: $work/envoy-token
nats_urls: [$nats_url]
dispatch_url: $dispatch_base
dispatch_token_broker: true
dispatch_token_file: $work/dispatch-token
projects: {$project: {}}
gates: {design: off}
github_apps:
  implement: {app_id: "1", private_key: unused-fixture-key}
  review: {app_id: "2", private_key: unused-fixture-key}
worker_wakes_per_minute: 0
answers:
  routes_file: $profile_home/models.yml
  providers:
    anthropic: {base_url: "$model_base", api_key_file: $work/model-token}
  prices:
    anthropic/claude-sonnet-5-5: {input: 1, output: 1, cache_write: 1, cache_read: 1}
  bounds: {concurrent: 1, answer_seconds: 180}
EOF
daemon_env=("HOME=$work/daemon-home" "PATH=$(legion_path "$work/state" "$work/bin:/usr/local/bin:/usr/bin:/bin")"
  "USER=$(id -un)" "LOGNAME=$(id -un)" SHELL=/bin/bash LANG=C.UTF-8 TZ=UTC "TMPDIR=$work/tmp" "LEGION_BUN_PATH=$bun_bin"
  "LEGION_E2E_RUN=$work" "TMUX_TMPDIR=$work" TERM=xterm-256color OMP_PROFILE=browser "LEGION_OMP_PATH=$omp"
  "LEGION_GH_PATH=$bin/gh" PUBLIC_LEAK_CHECK=/bin/false "ANSWER_BROWSER_LEGION_BIN=$bin/legion"
  "ANSWER_KIND_CONFIG=$config" "AGENT_SECRETS_URL=$answer_broker_url" AGENT_SECRETS_MACHINE_IDENTITY=kubernetes
  "AGENT_SECRETS_MACHINE_TOKEN_FILE=$work/broker-daemon-$project")
answer_daemon_start "$evidence/logs/daemon.log" "http://127.0.0.1:$port_daemon/healthz" \
  answer_daemon_exec_kept "$bin/answer-kind.test" proof-browser-daemon

stopped_in_registry() {
  local session=$1
  curl -fsS --max-time 5 -H "@$work/envoy-header" "$listener_base/v1/legion/agents/sessions/$session" |
    jq -e --arg session "$session" --arg issue "$issue" '
      (.agent // .) | .session_id == $session and .issue == $issue and .harness == "omp" and .live == false and .answering == true' >/dev/null
}
for agent in "$tester" "$alternate"; do
  await_start daemon "$daemon_pid" 60 'real backfill to advertise its stopped session' stopped_in_registry "$(jq -er .session <<<"$agent")"
done
"$bun_bin" "$root/scripts/e2e/lib/answer-browser-proof.ts" "$evidence/fixture.json" "$evidence/browser"
jq -Rse 'split("\n") | map(fromjson?) |
  ([.[] | select(.msg == "answers: RPC child exited" and .child_kind == "omp") | .question] | unique | length) == 4
  and all(.[]; .msg != "supervise: launched")' "$evidence/logs/daemon.log" >/dev/null ||
  fail 'expected real Oh My Pi answers and no launched Legion worker'
note "A3 offline fixture passed both Chromium routes and both wrong-recipient controls"
