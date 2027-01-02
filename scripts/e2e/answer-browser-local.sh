#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
note() { printf '%s\n' "$1" >&2; }
fail() { printf 'Stopped answer browser fixture: %s\n' "$1" >&2; exit 1; }
[ "$#" = 5 ] || fail 'usage: bash scripts/e2e/answer-browser-local.sh ABS_BIN_DIR ABS_POSTGRES_BIN_DIR ABS_OMP_BIN ABS_WEB_DIST ABS_NEW_EVIDENCE_DIR'
bin=$1 pg=$2 omp=$3 web=$4 evidence=$5
architect_store=${ANSWER_ARCHITECT_STORE:-}
case "$architect_store" in ""|files|postgres) ;; *) fail 'ANSWER_ARCHITECT_STORE must be files or postgres' ;; esac
architect_answers=${ANSWER_ARCHITECT_ANSWERS:-on}
case "$architect_answers" in
  on) answering=true ;;
  off)
    [[ -n $architect_store ]] || fail 'the answers-off control needs an architect store'
    answering=false
    ;;
  *) fail 'ANSWER_ARCHITECT_ANSWERS must be on or off' ;;
esac
architect_control=${ANSWER_ARCHITECT_CONTROL:-}
case "$architect_control:$architect_store:$architect_answers" in
  :*|missing-store:postgres:on|stopped-daemon:files:off) ;;
  *) fail 'invalid architect control, conversation store or answers mode' ;;
esac
for path in "$@"; do [[ $path == /* ]] || fail "not an absolute path: $path"; done
[[ $(id -u) != 0 ]] || fail 'Postgres requires a non-root uid inside the network namespace'
ip -j link show | jq -e '
  [.[] | select(.flags | index("UP")) | .ifname] == ["lo"]
' >/dev/null || fail 'run inside a private network namespace with only lo up'
if ip route get 192.0.2.1 >/dev/null 2>&1 || ip -6 route get 2001:db8::1 >/dev/null 2>&1; then
  fail 'the fixture namespace has a route to a non-loopback address'
fi
for name in answer-browser.test legion legiond listener dispatch cipherd dev-oidc-issuer fixturebuckets nats-server gh tmux jj; do
  [ -x "$bin/$name" ] || fail "missing prebuilt $bin/$name"
done
for name in initdb pg_ctl psql; do [ -x "$pg/$name" ] || fail "missing $pg/$name"; done
[ -x "$omp" ] && [ -r "$web/index.html" ] || fail 'the pinned Oh My Pi and Dispatch web build are required'
if [[ -z $architect_store ]]; then
  [[ ${PLAYWRIGHT_BROWSERS_PATH:-} == /* && -d $PLAYWRIGHT_BROWSERS_PATH ]] || fail 'set PLAYWRIGHT_BROWSERS_PATH to the checkout’s pinned Chromium'
fi
mkdir -m 0700 -- "$evidence" || fail 'use a fresh evidence directory'
work=$(mktemp -d "${TMPDIR:-/tmp}/answer-a3.XXXXXXXX")
mkdir -p "$evidence/logs" "$work/bin" "$work/home" "$work/daemon-home" "$work/state/bin" "$work/nats" "$work/tmp"
ip -j link show >"$evidence/network-links.json"
readlink /proc/self/ns/net >"$evidence/network-namespace.txt"
export HOME="$work/home" XDG_CONFIG_HOME="$work/home/.config" XDG_CACHE_HOME="$work/home/.cache" XDG_DATA_HOME="$work/home/.local/share"
export LEGION_E2E_RUN=$work TMPDIR="$work/tmp" PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1,localhost no_proxy=127.0.0.1,localhost
timeout_hook=
cd "$work"
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR source=lib/answer-browser-broker.sh
. "$root/scripts/e2e/lib/answer-browser-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/answer-architect-proof.sh
. "$root/scripts/e2e/lib/answer-architect-proof.sh"
bun_bin=$(pinned_bun 'runs the browser fixture')

cleanup_a3() {
  local result=$?
  trap - EXIT
  stop_pid "${daemon_pid:-}"
  stop_pid "${answer_runner_pid:-}"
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
    "$pg/pg_ctl" -D "$work/pg-data" -m fast -w stop >>"$evidence/logs/postgres.log" 2>&1 || result=1
  fi
  note "Browser fixture evidence: $evidence; private scratch: $work"
  exit "$result"
}
trap cleanup_a3 EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

project=ALF$(( $$ % 1000000 ))
login=smoke@example.test
omp_pin=$(<"$root/.omp-pin")
omp_build=${omp_pin##*@}
actual_omp=$(env -i "HOME=$work/daemon-home" "PATH=$PATH" "$omp" --version)
[[ ${actual_omp%%$'\n'*} == "omp/${omp_build%%-*}" ]] ||
  fail "Oh My Pi at $omp reports $actual_omp; the checkout pins $omp_pin"
printf '%s\n' "$actual_omp" >"$evidence/omp-version.txt"
sha256sum -- "$omp" >"$evidence/omp.sha256"
for plugin in pi-envoy pi-legion; do
  plugin_dir=$work/plugins/$plugin
  archive=${bin%/*}/plugins/$plugin.tgz
  if [[ ! -r $archive ]]; then
    archive=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" "$plugin" "$plugin_dir-pack") ||
      fail "could not pack the checkout's $plugin"
  fi
  mkdir -p "$plugin_dir"
  tar -xzf "$archive" -C "$plugin_dir" --strip-components=1
  env -i "PATH=$PATH" "HOME=$work/daemon-home" "TMPDIR=$work/tmp" OMP_PROFILE=browser "$omp" plugin install "$plugin_dir" \
    >>"$evidence/logs/plugins.log" 2>&1 || fail "could not install $plugin in the browser profile; see logs/plugins.log"
done
for name in gh tmux jj; do ln -s "$bin/$name" "$work/bin/$name"; done
for token in envoy dispatch operator model; do
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/$token-token"
done
printf 'Authorization: Bearer %s\n' "$(<"$work/envoy-token")" >"$work/envoy-header"
printf 'Authorization: Bearer %s\n' "$(<"$work/dispatch-token")" >"$work/dispatch-header"

"$pg/initdb" -D "$work/pg-data" -U postgres --auth=trust -E UTF8 --locale=C >"$evidence/logs/postgres.log" 2>&1
port_pg=$((10000 + RANDOM % 1000))
"$pg/pg_ctl" -D "$work/pg-data" -l "$evidence/logs/postgres.log" -w -t 60 \
  -o "-p $port_pg -h 127.0.0.1 -c unix_socket_directories= -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off" start >/dev/null
read -r pg_pid <"$work/pg-data/postmaster.pid"
record_start "$pg_pid" || fail 'private Postgres did not stay running'
pg_base="postgres://postgres@127.0.0.1:$port_pg"
for db in dispatch legion answer_broker; do "$pg/psql" -X -v ON_ERROR_STOP=1 "$pg_base/postgres" -c "CREATE DATABASE $db"; done
if [[ $architect_store == postgres ]]; then
  "$pg/psql" -X -v ON_ERROR_STOP=1 "$pg_base/postgres" -c 'CREATE DATABASE conversations'
  printf '%s\n' "$pg_base/conversations?sslmode=disable" >"$work/conversation-dsn"
fi
"$pg/psql" -X -v ON_ERROR_STOP=1 "$pg_base/dispatch" -c 'CREATE EXTENSION IF NOT EXISTS vector'

start_with_settings nats -- "$bin/nats-server" -js -a 127.0.0.1 -p -1 -sd "$work/nats"
await_start nats "$nats_pid" 60 'private NATS' grep -q 'Server is ready' "$evidence/logs/nats.log"
port_nats=$(report_port "$evidence/logs/nats.log" 'Listening for client connections on [^ ]*:') || fail 'NATS reported no port'
nats_url=nats://127.0.0.1:$port_nats
provision_fixture_buckets "$bin/fixturebuckets" "$nats_url" "$evidence/logs/buckets.log"
dispatch_identity_issuer_bin=$bin/dev-oidc-issuer
dispatch_identity_start
answer_browser_broker_start

keep_port listener_keeper port_listener
listener_base=http://127.0.0.1:$port_listener
setting_flags "HOME=$HOME" "NATS_URLS=$nats_url" ENVOY_LISTEN_HOST=127.0.0.1 \
  ENVOY_MACHINE_ID=answer-browser-fixture "ENVOY_API_TOKEN=$(<"$work/envoy-token")" "${dispatch_identity_listener_env[@]}" \
  "ENVOY_PUBLIC_URL=$listener_base" "ENVOY_AGENT_SECRETS_URL=$answer_broker_url" "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=$work/broker-listener"
start_kept listener listener_keeper ENVOY_LISTEN_FD "${setting_flags[@]}" --env 'PORT={port}' -- "$bin/listener"
await_start listener "$listener_pid" 60 'real Envoy listener' curl -fsS --max-time 5 -H "@$work/envoy-header" "$listener_base/v1/sessions"

keep_port dispatch_keeper port_dispatch
dispatch_base=http://127.0.0.1:$port_dispatch
setting_flags "HOME=$HOME" "DATABASE_URL=$pg_base/dispatch?sslmode=disable" "NATS_URLS=$nats_url" \
  "ENVOY_URL=$listener_base" "ENVOY_TOKEN=$(<"$work/envoy-token")" "DISPATCH_AGENT_TOKEN=$(<"$work/dispatch-token")" \
  "DISPATCH_SERVER_URL=$dispatch_base" DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_IDENTITY=header:X-Dispatch-User \
  DISPATCH_IDENTITY_HEADER_TRUSTED=1 "DISPATCH_WEB_DIST=$web" DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_EMBEDDER_OFF=1 DISPATCH_NATIVE_REMOVAL_STEP=off \
  "${dispatch_identity_dispatch_env[@]}" "DISPATCH_AGENT_SECRETS_URL=$answer_broker_url" \
  "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=$work/broker-dispatch"
start_kept dispatch dispatch_keeper DISPATCH_LISTEN_FD "${setting_flags[@]}" --env 'DISPATCH_PORT={port}' -- "$bin/dispatch"
await_start dispatch "$dispatch_pid" 120 'real Dispatch and its web application' curl -fsS --max-time 5 "$dispatch_base/api/v1"

dispatch_write() {
  curl -fsS --max-time 15 -X "$1" -H "X-Dispatch-User: $login" -H 'Content-Type: application/json' \
    --data-binary "$3" "$dispatch_base/api/v1/$2"
}
dispatch_write POST projects "$(jq -cn --arg key "$project" --arg person "$login" \
  '{key:$key,name:"Stopped answer fixture",default_assignee:$person}')" >/dev/null
dispatch_write PUT "projects/$project/default-repository" '{"repo":"acme/widgets"}' >/dev/null
issue=$(dispatch_write POST issues "$(jq -cn --arg project "$project" '{project:$project,title:"Stopped tester and reviewer",force:true}')" | jq -er .key)
dispatch_write PATCH "issues/$issue" '{"status":"done"}' >/dev/null
curl -fsS --max-time 15 -H "X-Dispatch-User: $login" "$dispatch_base/api/v1/issues/$issue" |
  jq -e --arg issue "$issue" '.key == $issue and .status == "done"' >"$evidence/closed-issue.json"

profile_home=$work/daemon-home/.omp/profiles/browser/agent
session_dir=$profile_home/sessions/--a3-fixture--
mkdir -p "$session_dir" "$work/transcript-cwd"
seed_stopped() {
  local role=$1 fact=$2 issue=${3:-$issue} session token stamp path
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
       model:"claude-sonnet-5-5",usage:{input:1,output:1,cacheRead:0,cacheWrite:0,totalTokens:2,cost:{input:0,output:0,cacheWrite:0,cacheRead:0,total:0}},stopReason:"stop",timestamp:2}},
    {type:"custom",customType:"envoy-role-claim",id:"a3000004",parentId:"a3000003",timestamp:$at,data:{role:$token}}
  ' >"$path"
  jq -cn --arg issue "$issue" --arg session "$session" --arg role "$role" --arg token "$token" --arg fact "$fact" --arg path "$path" \
    '{issue:$issue,session:$session,role:$role,token:$token,fact:$fact,path:$path}'
}
tester=$(seed_stopped tester A3-VIOLET-FINCH-17)
alternate=$(seed_stopped reviewer A3-AMBER-KITE-42)
jq -cn --arg base "$dispatch_base" --arg login "$login" --argjson tester "$tester" --argjson alternate "$alternate" \
  '{base:$base,login:$login,tester:$tester,alternate:$alternate}' >"$evidence/fixture.json"
for agent in "$tester" "$alternate"; do answer_browser_broker_register "$(jq -er .session <<<"$agent")"; done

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
architects='[]'
if [[ -n $architect_store ]]; then
  architect_issue=$(dispatch_write POST issues "$(jq -cn --arg project "$project" '{project:$project,title:"Parked architect",force:true}')" | jq -er .key)
  dispatch_write PATCH "issues/$architect_issue" '{"status":"backlog"}' >/dev/null
  wrong_actor=$(seed_stopped architect FACT-other-session "$architect_issue")
  architect=$(seed_stopped architect FACT-architect "$architect_issue")
  for agent in "$wrong_actor" "$architect"; do answer_browser_broker_register "$(jq -er .session <<<"$agent")"; done
  architect=$(answer_architect_ask "$architect")
  architects=$(jq -cn --argjson a "$architect" --argjson b "$wrong_actor" '[$a,$b]')
  printf '%s\n' "$architects" >"$evidence/architects.json"
fi

start_with_settings model -- "$bin/answer-browser.test" proof-browser-model
await_start model "$model_pid" 30 'loopback model stand-in' grep -q 'browser model listening url=' "$evidence/logs/model.log"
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
state_dir: "$work/state"
operator_token_file: "$work/operator-token"
postgres_dsn: $pg_base/legion?sslmode=disable
envoy_url: $listener_base
envoy_token_file: "$work/envoy-token"
nats_urls: [$nats_url]
dispatch_url: $dispatch_base
dispatch_token_file: "$work/dispatch-token"
dispatch_token_broker: true
projects: {$project: {}}
gates: {design: off}
github_apps:
  implement: {app_id: "1", token_command: /bin/false}
  review: {app_id: "2", token_command: /bin/false}
worker_wakes_per_minute: 0
EOF
if [[ $architect_answers == on ]]; then
  cat >>"$config" <<EOF
answers:
  routes_file: "$profile_home/models.yml"
  providers:
    anthropic: {base_url: "$model_base", api_key_file: "$work/model-token"}
  prices:
    anthropic/claude-sonnet-5-5: {input: 1, output: 1, cache_write: 1, cache_read: 1}
  bounds: {concurrent: 1, answer_seconds: 180}
EOF
  if [[ $architect_store == postgres && $architect_control != missing-store ]]; then
    mkdir "$work/runner"
    runner_socket=$work/runner/answer.sock
    printf '  runner_socket: "%s"\n' "$runner_socket" >>"$config"
    start_with_settings answer_runner -- "$bin/legion" answer-runner --socket "$runner_socket"
    await_start answer_runner "$answer_runner_pid" 30 'the PostgreSQL answer runner' test -S "$runner_socket"
  fi
fi
if [[ $architect_store == postgres && $architect_control != missing-store ]]; then
  printf 'runtime:\n  tmux:\n    session_store: postgres\n    session_dsn_file: "%s"\n' "$work/conversation-dsn" >>"$config"
fi
daemon_env=(
  "HOME=$work/daemon-home" "PATH=$(legion_path "$work/state" "$work/bin:/usr/local/bin:/usr/bin:/bin")"
  "USER=$(id -un)" "LOGNAME=$(id -un)" SHELL=/bin/bash LANG=C.UTF-8 TZ=UTC "TMPDIR=$work/tmp" "LEGION_BUN_PATH=$bun_bin"
  "TMUX_TMPDIR=$work" TERM=xterm-256color OMP_PROFILE=browser "LEGION_OMP_PATH=$omp"
  "LEGION_GH_PATH=$bin/gh" PUBLIC_LEAK_CHECK=/bin/false
)
fixture_answers_config=
if [[ $architect_answers == on ]]; then
  if [[ $architect_store == postgres && $architect_control != missing-store ]]; then
    timeout 30s env -i "${daemon_env[@]}" OMP_SESSION_STORAGE=sql \
      "OMP_SESSION_SQL_DSN_FILE=$work/conversation-dsn" OMP_SESSION_SQL_CREATE_TABLE=1 \
      "$omp" --mode rpc --no-tools --no-extensions --no-skills --no-rules --no-context-files --no-lsp \
      <<<'{"type":"get_state","id":"schema"}' >"$evidence/conversation-schema.jsonl" 2>"$evidence/logs/conversation-schema.log" ||
      fail 'the pinned Oh My Pi could not initialize the private PostgreSQL conversation store'
    jq -es 'any(.[]; .type == "response" and .id == "schema" and .success == true)' \
      "$evidence/conversation-schema.jsonl" >/dev/null ||
      fail 'the pinned Oh My Pi did not open the private PostgreSQL conversation store'
  fi
  env -i "${daemon_env[@]}" "$bin/legion" config check --config "$config" >"$evidence/stock-tmux-config.log" 2>&1 ||
    fail 'stock tmux config check failed'
  grep -Fq 'tmux sessions have no broker pod registration' "$evidence/stock-tmux-config.log" ||
    fail 'stock tmux config check did not report that answers are off'
  fixture_answers_config=$work/answer-settings.yaml
  sed '/^dispatch_token_broker: true$/d' "$config" >"$fixture_answers_config"
fi
setting_flags "${daemon_env[@]}" "ANSWER_BROWSER_CONFIG=$config" \
  "ANSWER_BROWSER_FIXTURE_ANSWERS=$fixture_answers_config" \
  "ANSWER_BROWSER_ARCHITECTS=$architects" "ANSWER_BROWSER_ANSWERS=$architect_answers" \
  "ANSWER_BROWSER_ARCHITECT_STORE=$architect_store" \
  "AGENT_SECRETS_URL=$answer_broker_url" AGENT_SECRETS_MACHINE_IDENTITY=kubernetes "AGENT_SECRETS_MACHINE_TOKEN_FILE=$work/broker-daemon"
start_kept daemon daemon_keeper LEGION_LISTEN_FD "${setting_flags[@]}" -- "$bin/answer-browser.test" proof-browser-daemon
await_start daemon "$daemon_pid" 120 'the real daemon' curl -fsS --max-time 5 "http://127.0.0.1:$port_daemon/healthz"

stopped_in_registry() {
  local session=$1 key=${2:-$issue}
  curl -fsS --max-time 5 -H "@$work/envoy-header" "$listener_base/v1/legion/agents/sessions/$session" |
    jq -e --arg session "$session" --arg issue "$key" --argjson answering "$answering" '
      (.agent // .) | select(.session_id == $session and .issue == $issue and .harness == "omp" and .live == false and .answering == $answering)' \
      >"$evidence/stopped-$session.json"
}
if [[ -n $architect_store ]]; then
  session=$(jq -er .session <<<"$architect")
  await_start daemon "$daemon_pid" 60 'the stopped architect in the registry' stopped_in_registry "$session" "$architect_issue"
  if [[ $architect_answers == on ]]; then
    await_start daemon "$daemon_pid" 60 'the other stopped session in the registry' \
      stopped_in_registry "$(jq -er .session <<<"$wrong_actor")" "$architect_issue"
  fi
  if [[ $architect_store == postgres ]]; then
    for agent in "$architect" "$wrong_actor"; do
      session_file=$(jq -er .path <<<"$agent")
      jq -es --arg fact "$(jq -er .fact <<<"$agent")" '
        [.[] | select(.type == "message" and .message.role == "assistant") | .message.content[].text]
        | length == 1 and (.[0] | contains("FACT-file-decoy") and (contains($fact) | not))
      ' "$session_file" >/dev/null || fail 'the file copy could supply the PostgreSQL fixture fact'
      conversation_receipt=$evidence/conversation-$(jq -er .session <<<"$agent").json
      "$pg/psql" -X -At -v ON_ERROR_STOP=1 "$pg_base/conversations" -v path="$session_file" <<'SQL' \
        >"$conversation_receipt"
select json_build_object('path', path, 'content', content) from omp_session_files where path = :'path';
SQL
      jq -e --arg path "$session_file" --arg fact "$(jq -er .fact <<<"$agent")" '
        .path == $path and (.content | contains($fact) and (contains("FACT-file-decoy") | not))
      ' "$conversation_receipt" >/dev/null || fail 'the saved fact is missing from the PostgreSQL conversation'
    done
  fi
  /bin/true begin-architect-delivery parked-architect
  if [[ $architect_answers == off ]]; then
    cp -- "$evidence/stopped-$session.json" "$evidence/stopped-before-delivery.json"
    answer_architect_check "$architect" a1-no-answer
    stopped_in_registry "$session" "$(jq -er .issue <<<"$architect")"
    stop_pid "$daemon_pid"
    wait "$daemon_pid" || fail 'the fixture daemon did not exit cleanly after the answers-off observation'
    daemon_pid=
    jq -Rse '
      split("\n") | map(fromjson?) | length > 0 and
        all(.msg != "supervise: launched" and .msg != "answer browser fixture: worker launch attempted" and
            .msg != "answers: RPC child exited")
    ' "$evidence/logs/daemon.log" >"$evidence/daemon-verdict.json"
    exit 0
  fi
  answer_architect_swap_fact "$architect" FACT-architect FACT-alternate
  answer_architect_check "$(jq -c '.fact = "FACT-alternate"' <<<"$architect")" a1-holds-fact
  answer_architect_swap_fact "$architect" FACT-alternate FACT-architect
  answer_architect_check "$architect" pass
  stop_pid "$daemon_pid"
  daemon_pid=
  jq -Rse --arg session "$session" --arg store "$architect_store" '
    split("\n") | map(fromjson?) as $log |
    ($log | all(.msg != "supervise: launched" and .msg != "answer browser fixture: worker launch attempted"))
    and ([$log[] | select(.msg == "answers: RPC child exited" and .child_kind == "omp" and .exit_status == 0)]
      | length == 2 and all(.[]; .session == $session)
      and all(.[]; (.runner_invocation != null) == ($store == "postgres")))
  ' "$evidence/logs/daemon.log" >"$evidence/daemon-verdict.json"
  jq -Rr 'fromjson? | select(.msg == "answers: RPC child exited" and .child_kind == "omp" and .exit_status == 0) | .pid' \
    "$evidence/logs/daemon.log" >"$evidence/architect-answer-pids.txt"
  while IFS= read -r answer_pid; do
    [[ $answer_pid =~ ^[1-9][0-9]*$ ]] || fail 'the answer child has no verified PID'
    /bin/true completed-architect-answer "$answer_pid"
  done <"$evidence/architect-answer-pids.txt"
  answer_architect_wrong_author "$architect" "$(jq -er .session <<<"$wrong_actor")"
  exit 0
fi
for agent in "$tester" "$alternate"; do
  await_start daemon "$daemon_pid" 60 'real backfill to advertise its stopped session' stopped_in_registry "$(jq -er .session <<<"$agent")"
done
env -i "PATH=$PATH" "HOME=$HOME" "TMPDIR=$TMPDIR" "PLAYWRIGHT_BROWSERS_PATH=$PLAYWRIGHT_BROWSERS_PATH" \
  "$bun_bin" --no-env-file "$root/scripts/e2e/lib/answer-browser-proof.ts" "$evidence/fixture.json" "$evidence/browser"
stop_pid "$daemon_pid"
daemon_pid=

no_worker='all(.[]; .msg != "supervise: launched" and .msg != "answer browser fixture: worker launch attempted")'
daemon_evidence() {
  jq -Rse --arg tester "$(jq -er .session <<<"$tester")" --arg alternate "$(jq -er .session <<<"$alternate")" '
    split("\n") | map(fromjson?) | '"$no_worker"' and (
      [.[] | select(.msg == "answers: RPC child exited" and .child_kind == "omp" and .exit_status == 0)]
      | length == 6 and ([.[].question] | unique | length) == 6
      and (map(select(.session == $tester)) | length) == 4
      and (map(select(.session == $alternate)) | length) == 2)
  '
}
if { cat "$evidence/logs/daemon.log" && printf '%s\n' '{"msg":"supervise: launched"}'; } | daemon_evidence >/dev/null; then
  fail 'the daemon evidence reader accepted a planted worker launch'
fi
daemon_evidence <"$evidence/logs/daemon.log" >"$evidence/daemon-verdict.json" ||
  fail 'expected six exited Oh My Pi answers and no attempted or actual Legion worker launch'
note 'Both stopped-tester browser routes and their destination and saved-conversation controls passed'
