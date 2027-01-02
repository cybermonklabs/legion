#!/usr/bin/env bash



set -euo pipefail
unset NATS_NKEY_SEED NATS_NKEY_SEED_FILE

mapfile -t steps < <(sed -nE '/^begin first-read$/,$s/^[[:space:]]*begin //p' "${BASH_SOURCE[0]}")

usage() {
  cat <<EOF
Usage: e2e-merge-state.sh [--out <dir>] [--listener-bin <path>] [--dispatch-bin <path>]
                          [--until <step>]

Run the listener and envoy-dispatch with its merge-state reader against a NATS server, a database
and a GitHub stand-in of the run's own, and prove that a session subscribed to a pull request's
topics gets one conflict event per conflicting head, none for a mergeable head and none twice, and
that one query reads the pull requests of two repositories, that no two queries come together, and
that envoy-dispatch gives the reader's hold up when it stops.

  --out <dir>             evidence directory, which must not exist or must be empty
                          (default: a new directory under TMPDIR)
  --listener-bin <path>   run this listener instead of building ./cmd/listener
  --dispatch-bin <path>   run this envoy-dispatch instead of building ./cmd/dispatch
  --until <step>          end the run with success after this step, shutdown and query-pace. One of:
                          ${steps[*]}

Needs LEGION_TEST_PG_DSN (a loopback PostgreSQL with pgvector), go, bun, curl, jq, openssl, psql
and python3, and the checkout's Bun dependencies installed.
EOF
}

out_dir=""
listener_bin=""
dispatch_bin=""
last_step=${steps[-1]}
ran=()
while (($#)); do
  case "$1" in
    --help | -h)
      usage
      exit 0
      ;;
    --out | --listener-bin | --dispatch-bin | --until)
      if (($# < 2)); then
        printf 'ERR: %s needs a value\n' "$1" >&2
        usage >&2
        exit 2
      fi
      case "$1" in
        --out) out_dir=$2 ;;
        --listener-bin) listener_bin=$2 ;;
        --dispatch-bin) dispatch_bin=$2 ;;
        --until) last_step=$2 ;;
      esac
      shift 2
      ;;
    *)
      printf 'ERR: unknown option: %s\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

due=()
for step in "${steps[@]}"; do
  due+=("$step")
  [ "$step" != "$last_step" ] || break
done
if [ "${due[-1]}" != "$last_step" ]; then
  printf 'ERR: --until names no step: %s\n' "$last_step" >&2
  usage >&2
  exit 2
fi

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../../.." && pwd)
envoy_dir=$root/packages/envoy
helper=$script_dir/e2e-merge-state.ts
started=$SECONDS
check=setup

begin() {
  check=$1
  ran+=("$check")
  printf '== %s\n' "$check"
}
note() { printf '   %s\n' "$*"; }
pass() {
  printf 'ok %s\n' "$check"
  if [ "$check" = "$last_step" ]; then finish; fi
}
fail() {
  printf 'FAIL %s: %s\n' "$check" "$*" >&2
  exit 1
}

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

work=""
evidence=""
timeout_hook=""
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

readonly confirm_wait=60 scan_interval=30 pass_interval=5 publish_interval=5
readonly new_reader_wait=10 least_query_gap_ms=3000 shutdown_bound=10
readonly first_read_bound=$((scan_interval + 2 * pass_interval + 50 + new_reader_wait))
readonly read_bound=$((2 * pass_interval + 20))
readonly quiet_window=$((confirm_wait + pass_interval + publish_interval + 20))
readonly event_bound=$((confirm_wait + 3 * pass_interval + publish_interval + 30))

readonly owner=example-org repo=example-repo number=42 base_branch=main
readonly second_repo=second-repo second_number=7
readonly head_one=4a1f0c7e9b2d4f6a8c0e1b3d5f7a9c2e4b6d8f01
readonly head_two=7c3e5a9b1d2f4c6e8a0b2d4f6a8c0e1b3d5f7a92
readonly topic="notifications.github.$owner.$repo.pr.$number.>"
readonly second_topic="notifications.github.$owner.$second_repo.pr.$second_number.>"
readonly session_id=ses_e2e_merge_state
readonly client_id=Iv1.e2emergestate

database=""
database_created=""
nats_pid=""
listener_pid=""
github_pid=""
dispatch_pid=""
session_pid=""

cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  stop_pid "$session_pid"
  stop_pid "$dispatch_pid"
  stop_pid "$github_pid"
  stop_pid "$listener_pid"
  stop_pid "$nats_pid"
  if [ -n "$database_created" ]; then
    psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\" with (force)" >/dev/null ||
      printf 'could not drop database %s; drop it by hand\n' "$database" >&2
  fi
  [ -z "$work" ] || rm -rf -- "$work"
  run_verdict "$rc" \
    "envoy merge-state e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "envoy merge-state e2e: FAIL at $check after $((SECONDS - started))s (evidence: ${evidence:-none})"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

now_ms() {
  local now=${EPOCHREALTIME/[.,]/}
  printf '%s\n' "$((now / 1000))"
}

begin prerequisites
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  fail "LEGION_TEST_PG_DSN is required: a loopback PostgreSQL with pgvector (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable) the run creates its own database in"
for tool in go bun curl jq openssl psql python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
read_exec_env
(exec_with_env PATH="$PATH" HOME=/nonexistent TMPDIR="${TMPDIR:-/tmp}" \
  NATS_FROM="$root/scripts/package.json" -- bun --no-install -e \
  'const load = require("node:module").createRequire(process.env.NATS_FROM); load("@nats-io/transport-node"); load("@nats-io/jetstream")') ||
  fail "the merge-state helper cannot load @nats-io/transport-node and @nats-io/jetstream from $root/scripts/package.json: run bun install --frozen-lockfile --ignore-scripts at $root"
for binary in "$listener_bin" "$dispatch_bin"; do
  [ -z "$binary" ] || [ -x "$binary" ] || fail "$binary is not an executable file"
done
database=envoy_e2e_merge_state_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
database_url=""
run_database_url_env database_url LEGION_TEST_PG_DSN "$database" "this run creates and drops a database there" ||
  fail "$database_url"
if [ -n "$out_dir" ]; then
  [ ! -e "$out_dir" ] || [ -z "$(ls -A "$out_dir")" ] || fail "--out $out_dir is not empty"
  mkdir -p "$out_dir"
  evidence=$(cd "$out_dir" && pwd)
else
  evidence=$(mktemp -d "${TMPDIR:-/tmp}/envoy-e2e-merge-state.XXXXXXXX")
fi
work=$(mktemp -d "${TMPDIR:-/tmp}/envoy-e2e-merge-state-work.XXXXXXXX")
mkdir -p "$evidence/logs" "$evidence/webhooks" "$work/bin" "$work/tmp" "$work/home" "$work/web-dist"
readonly github_requests=$evidence/github-requests.jsonl
readonly frames_file=$evidence/session-frames.jsonl
readonly offers_file=$evidence/session-offers.jsonl
readonly phases_file=$evidence/phases.jsonl
: >"$github_requests"
: >"$frames_file"
: >"$offers_file"
: >"$phases_file"
note "evidence $evidence; database $database (LEGION_TEST_PG_DSN not printed)"
pass

begin build
{
  [ -n "$listener_bin" ] || go -C "$envoy_dir" build -o "$work/bin/listener" ./cmd/listener
  [ -n "$dispatch_bin" ] || go -C "$envoy_dir" build -tags testhooks -o "$work/bin/envoy-dispatch" ./cmd/dispatch
  go -C "$envoy_dir" build $("$envoy_dir/scripts/nats-server-stamp.sh") -o "$work/bin/natsd" ./internal/testnats/cmd/natsd
  go -C "$envoy_dir" build $("$envoy_dir/scripts/nats-server-stamp.sh") -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
} >"$evidence/logs/build.log" 2>&1 || fail "a build failed; see $evidence/logs/build.log"
listener_bin=${listener_bin:-$work/bin/listener}
dispatch_bin=${dispatch_bin:-$work/bin/envoy-dispatch}
note "listener $listener_bin; envoy-dispatch $dispatch_bin"
pass

begin database
psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null ||
  fail "could not create database $database in LEGION_TEST_PG_DSN"
database_created=1
pass

begin nats
start_process nats "$work/bin/natsd" -p -1 -store_dir "$work/nats-store"
await_start nats "$nats_pid" 60 "natsd to listen" \
  report_address "$evidence/logs/nats.log" 'Listening for client connections on '
nats_url=nats://$(report_address "$evidence/logs/nats.log" 'Listening for client connections on ')
provision_fixture_buckets "$work/bin/fixturebuckets" "$nats_url" "$evidence/logs/fixturebuckets.log" -ci-evidence
note "JetStream on $nats_url, with the operator-managed buckets and Dispatch's CI streams"
pass

begin listener
webhook_secret=$(openssl rand -hex 16)
envoy_token=$(openssl rand -hex 24)
(umask 077 && printf 'Authorization: Bearer %s\n' "$envoy_token" >"$work/envoy-auth-header")
listener_port=""
setting_flags PATH="$PATH" HOME=/nonexistent TMPDIR="$work/tmp" \
  ENVOY_MACHINE_ID="e2e-merge-state-$$" NATS_URLS="$nats_url" ENVOY_LISTEN_HOST=127.0.0.1 \
  ENVOY_API_TOKEN="$envoy_token" ENVOY_WEBHOOKS=github ENVOY_GITHUB_WEBHOOK_SECRET="$webhook_secret" \
  ENVOY_VERDICT_APP_ID=2
start_held listener listener_port ENVOY_LISTEN_FD "${setting_flags[@]}" --env 'PORT={port}' -- "$listener_bin"
listener_url=http://127.0.0.1:$listener_port
listener_healthy() {
  local body
  body=$(curl -fsS --max-time 2 "$listener_url/healthz") && [[ $body == *'"status":"healthy"'* ]]
}
await_start listener "$listener_pid" 60 "the listener to answer healthy" listener_healthy
await_start listener "$listener_pid" 90 "the listener's merge-state store to be ready" \
  grep -qF 'listener merge state ready' "$evidence/logs/listener.log"
note "listener on $listener_url, GitHub webhooks signed with the run's secret"
pass

begin github-stand-in
openssl genrsa -out "$work/app-key.pem" 2048 2>/dev/null || fail "openssl could not generate the App's key"
openssl rsa -in "$work/app-key.pem" -pubout -out "$work/app-key.pub.pem" 2>/dev/null ||
  fail "openssl could not write the App's public key"
start_with_settings github PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp" \
  E2E_GITHUB_OWNER="$owner" E2E_GITHUB_REPO="$repo" E2E_GITHUB_NUMBER="$number" \
  E2E_GITHUB_SECOND_REPO="$second_repo" E2E_GITHUB_SECOND_NUMBER="$second_number" \
  E2E_GITHUB_CLIENT_ID="$client_id" E2E_GITHUB_PUBLIC_KEY_FILE="$work/app-key.pub.pem" \
  E2E_GITHUB_REQUESTS_FILE="$github_requests" E2E_GITHUB_HEAD="$head_one" \
  E2E_GITHUB_BASE="$base_branch" E2E_GITHUB_MERGEABLE=MERGEABLE \
  -- bun "$helper" github
await_start github "$github_pid" 30 "the GitHub stand-in to listen" \
  report_address "$evidence/logs/github.log" 'github stand-in listening on '
github_url=http://$(report_address "$evidence/logs/github.log" 'github stand-in listening on ')
note "GitHub stand-in on $github_url answers $owner/$repo#$number head ${head_one:0:7} on $base_branch: MERGEABLE"
pass

begin dispatch
dispatch_port=""
case $- in *x*) traced=1 ;; *) traced=0 ;; esac
set +x
setting_flags PATH="$PATH" HOME=/nonexistent TMPDIR="$work/tmp" \
  XDG_CACHE_HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent \
  DATABASE_URL="$database_url" DISPATCH_AGENT_TOKEN="$(openssl rand -hex 24)" \
  DISPATCH_DEV_SIGNIN=1 DISPATCH_IDENTITY=cookie DISPATCH_INSECURE_COOKIE=1 \
  DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_WEB_DIST="$work/web-dist" \
  DISPATCH_APP_CLIENT_ID="$client_id" DISPATCH_APP_PEM_B64="$(cat "$work/app-key.pem")" \
  DISPATCH_GITHUB_API_BASE="$github_url" \
  ENVOY_URL="$listener_url" ENVOY_TOKEN="$envoy_token" NATS_URLS="$nats_url" ENVOY_MACHINE_ID=dispatch-local
start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" \
  --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- "$dispatch_bin"
setting_flags
((traced == 0)) || set -x
dispatch_url=http://127.0.0.1:$dispatch_port
dispatch_healthy() {
  local body
  body=$(curl -fsS --max-time 2 "$dispatch_url/healthz") && jq -e '.ok and .nats' <<<"$body" >/dev/null
}
await_start dispatch "$dispatch_pid" 180 "envoy-dispatch to serve, with NATS" dispatch_healthy
! grep -F 'merge-state reads off' "$evidence/logs/dispatch.log" ||
  fail "envoy-dispatch started without its merge-state reader (above)"
await_start dispatch "$dispatch_pid" 30 "envoy-dispatch to start its merge-state reader" \
  grep -qF 'reading the merge state of pull requests with a subscribed session' "$evidence/logs/dispatch.log"
note "envoy-dispatch on $dispatch_url reads merge states through $github_url as App $client_id"
pass

begin session
start_with_settings session PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp" \
  E2E_NATS_URL="$nats_url" E2E_SESSION_ID="$session_id" \
  E2E_SESSION_FRAMES_FILE="$frames_file" E2E_SESSION_OFFERS_FILE="$offers_file" \
  -- bun "$helper" session
await_start session "$session_pid" 30 "the session to hold its delivery subject" \
  grep -qx ready "$evidence/logs/session.log"
subscribe_body=$(jq -nc --arg session_id "$session_id" --arg dir "$work/session" --arg topic "$topic" \
  --arg second_topic "$second_topic" --arg epoch "e2e-merge-state-$$" \
  '{session_id:$session_id,dir:$dir,title:"Envoy merge-state proof",topics:[$topic,$second_topic],driving:true,self_subscribed:true,delivery:{consumer:true,epoch:$epoch}}')
register_session() {
  curl -fsS --max-time 10 -X POST -H 'Content-Type: application/json' -H "@$work/envoy-auth-header" \
    "$listener_url/v1/interests/subscribe" -d "$subscribe_body" >"$evidence/subscribe-$1.json" ||
    fail "the listener refused the registration of $session_id ($1)"
  jq -e --arg session "$session_id" \
    '.delivery.mode == "consumer" and .delivery.subject == ("notifications.envoy.deliver." + $session)' \
    "$evidence/subscribe-$1.json" >/dev/null ||
    fail "the registration ($1) was not answered the session's own consumer: $(cat "$evidence/subscribe-$1.json")"
}
pass

last_request() { jq -s 'map(.seq) | max // 0' "$github_requests"; }

reads_after() {
  jq -c --argjson after "$1" --arg n "$number" \
    'select(.seq > $after and .status == 200 and ((.graphql.answers // {}) | has($n))) | {seq, at_ms} + .graphql.answers[$n]' \
    "$github_requests"
}

queries_after() {
  jq -c --argjson after "$1" \
    'select(.seq > $after and .status == 200 and .graphql != null) | {seq, at_ms, repositories: .graphql.repositories}' \
    "$github_requests"
}

queried_after() {
  local mark=$1
  shift
  queries_after "$mark" | jq -se --args 'any(.[]; $ARGS.positional - .repositories == [])' "$@" >/dev/null
}

read_after() {
  [ "$(reads_after "$1" | jq -s --arg m "$2" --arg h "$3" '[.[] | select(.mergeable == $m and .head == $h)] | length')" -gt 0 ]
}

events() {
  jq -c 'objects | (.envelope.payload | if type == "string" then ((fromjson? | objects) // {}) else ((. | objects) // {}) end) as $p
    | select($p.kind == "merge_state")
    | {seq, at_ms, subject, topic: .envelope.topic, event_id: .envelope.event_id,
       dedupe_key: .envelope.dedupe_key, repo: $p.repo, number: $p.number, head: $p.head_sha,
       base: $p.base_ref, mergeable: $p.mergeable, confirmed_at: $p.confirmed_at}' "$frames_file"
}

event_count() { events | jq -s --arg h "${1:-}" '[.[] | select($h == "" or .head == $h)] | length'; }

has_event() { [ "$(event_count "$1")" -ge 1 ]; }

check_event() {
  events | jq -se --arg h "$1" --arg s "$session_id" --arg r "$owner/$repo" --arg n "$number" --arg b "$base_branch" \
    '[.[] | select(.head == $h)] | length == 1 and (.[0] | .subject == ("notifications.agent." + $s)
      and .topic == ("notifications.agent._." + $s) and .repo == $r and .number == $n and .base == $b and .mergeable == "CONFLICTING")' \
    >/dev/null || fail "the event of head ${1:0:7} is not the one event the listener owes: $(events | jq -sc --arg h "$1" '[.[] | select(.head == $h)]')"
}

confirmed_after() {
  local at pair first last
  at=$(events | jq -rs --arg h "$2" 'map(select(.head == $h))[0].at_ms')
  pair=$(reads_after "$1" | jq -rs --arg h "$2" --argjson until "$at" \
    '[.[] | select(.mergeable == "CONFLICTING" and .head == $h and .at_ms <= $until)] | if length == 0 then "" else "\(.[0].at_ms) \(.[-1].at_ms)" end')
  [ -n "$pair" ] || fail "no CONFLICTING read of head ${2:0:7} came before its event"
  read -r first last <<<"$pair"
  ((last - first >= confirm_wait * 1000)) ||
    fail "the event of head ${2:0:7} followed CONFLICTING reads $((last - first)) ms apart, less than the $confirm_wait s confirmation"
  printf '%s %s %s\n' "$first" "$last" "$at"
}

set_pull() {
  local state
  state=$(jq -nc --arg head "$1" --arg base "$base_branch" --arg mergeable "$2" \
    '{head:$head,base:$base,mergeable:$mergeable,state:"OPEN"}')
  curl -fsS --max-time 5 -X PUT -H 'Content-Type: application/json' "$github_url/__e2e/pull" -d "$state" >/dev/null ||
    fail "the GitHub stand-in did not take the pull request's state $state"
  note "the stand-in now answers head ${1:0:7} on $base_branch: $2"
}

send_webhook() {
  local name=$1 event=$2 body=$3 signature status
  signature="sha256=$(openssl dgst -sha256 -hmac "$webhook_secret" <"$body" | cut -d ' ' -f 2)"
  status=$(curl -sS --max-time 10 -o "$evidence/webhooks/$name.response" -w '%{http_code}' \
    -X POST "$listener_url/webhook/github" -H 'Content-Type: application/json' \
    -H "X-GitHub-Event: $event" -H "X-GitHub-Delivery: e2e-merge-state-$name-$$" \
    -H "X-Hub-Signature-256: $signature" --data-binary "@$body") ||
    fail "the signed $event delivery $name did not reach the listener"
  [ "$status" = 200 ] ||
    fail "the listener answered the signed $event delivery $name HTTP $status: $(cat "$evidence/webhooks/$name.response")"
  note "signed $event delivery $name: HTTP $status"
}

push_base() {
  jq -n --arg owner "$owner" --arg repo "${4:-$repo}" --arg ref "refs/heads/$base_branch" --arg before "$2" --arg after "$3" \
    '{ref:$ref,before:$before,after:$after,commits:[{id:$after,added:[],removed:[],modified:["README.md"]}],
      head_commit:{id:$after,message:"Move the base"},pusher:{name:"octocat"},sender:{login:"octocat",type:"User"},
      repository:{name:$repo,full_name:($owner + "/" + $repo),owner:{login:$owner},default_branch:"main"}}' \
    >"$evidence/webhooks/$1.json"
  send_webhook "$1" push "$evidence/webhooks/$1.json"
}

synchronize_head() {
  jq -n --arg owner "$owner" --arg repo "$repo" --argjson number "$number" --arg base "$base_branch" \
    --arg before "$2" --arg after "$3" \
    '{action:"synchronize",before:$before,after:$after,number:$number,
      pull_request:{number:$number,title:"A head the base conflicts with",state:"open",merged:false,
        html_url:("https://example.invalid/" + $owner + "/" + $repo + "/pull/" + ($number | tostring)),
        user:{login:"octocat"},head:{sha:$after,ref:"conflicting-head",repo:{full_name:($owner + "/" + $repo)}},
        base:{ref:$base}},
      sender:{login:"octocat",type:"User"},repository:{name:$repo,full_name:($owner + "/" + $repo),owner:{login:$owner}}}' \
    >"$evidence/webhooks/$1.json"
  send_webhook "$1" pull_request "$evidence/webhooks/$1.json"
}

phase_started=$SECONDS
phase() {
  local name=$1 entry pair
  shift
  entry=$(jq -nc --arg phase "$name" --argjson seconds "$((SECONDS - phase_started))" '{phase:$phase,seconds:$seconds}')
  for pair in "$@"; do
    entry=$(jq -c --arg key "${pair%%=*}" --argjson value "${pair#*=}" '. + {($key): $value}' <<<"$entry")
  done
  printf '%s\n' "$entry" >>"$phases_file"
  phase_started=$SECONDS
}

dispatch_gone() { ! kill -0 "$dispatch_pid" 2>/dev/null; }

stop_dispatch() {
  begin shutdown
  local status=0 stopped=$SECONDS log=$evidence/logs/dispatch.log ended
  kill -TERM "$dispatch_pid" || fail "envoy-dispatch was gone before the end of the run; see $log"
  until_true "$shutdown_bound" "envoy-dispatch to exit after SIGTERM" dispatch_gone
  wait "$dispatch_pid" || status=$?
  dispatch_pid=""
  [ "$status" = 0 ] || fail "envoy-dispatch exited $status after SIGTERM; see $log"
  read_entry_fields
  ended=$(jq -Rr "$entry_fields"'. as $line | line_fields
    | select(.message == "merge state hold ended" and .reason == "shutdown") | $line' "$log") && [ -n "$ended" ] ||
    fail "envoy-dispatch exited and logged no end of the merge-state reader's hold for the shutdown; see $log"
  printf '%s\n' "$ended"
  ! grep -F 'merge state hold not released' "$log" || fail "the merge-state reader's hold was not released (above)"
  note "envoy-dispatch exited $((SECONDS - stopped))s after SIGTERM"
  pass
}

finish() {
  local step
  for step in "${due[@]}"; do
    [[ " ${ran[*]} " == *" $step "* ]] || fail "the step $step did not run"
  done
  stop_dispatch
  begin query-pace
  local count nearest
  count=$(queries_after 0 | jq -s length)
  if [ "$count" = 1 ] && [ "${due[*]}" = first-read ]; then
    note "1 merge-state query in a run that ends at first-read: there is no second one to hold apart"
  else
    nearest=$(queries_after 0 | jq -s 'map(.at_ms) | sort | [.[1:], .[:-1]] | transpose | map(.[0] - .[1]) | min')
    [ "$nearest" != null ] || fail "fewer than two merge-state queries reached the stand-in"
    ((nearest >= least_query_gap_ms)) ||
      fail "two merge-state queries arrived $nearest ms apart, less than $least_query_gap_ms"
    note "$count merge-state queries, the nearest two $nearest ms apart: no two came together"
  fi
  pass
  run_end
  exit 0
}

begin first-read
phase_started=$SECONDS
register_session subscribe
until_true "$first_read_bound" "the first merge-state read of $owner/$repo#$number after the subscription" \
  read_after 0 MERGEABLE "$head_one"
first=$(reads_after 0 | jq -sc '.[0]')
note "first read: $first"
until_true "$read_bound" "the first merge-state read of $owner/$second_repo#$second_number" \
  queried_after 0 "$owner/$second_repo"
phase first-read "read=$first"
pass

begin two-repositories
register_session two-repositories
together=""
for try in 1 2 3; do
  mark=$(last_request)
  before=$(printf '%039d%d' 0 "$try")
  after=$(printf '%039d%d' 1 "$try")
  push_base "base-push-first-repository-$try" "$before" "$after"
  push_base "base-push-second-repository-$try" "$before" "$after" "$second_repo"
  until_true "$read_bound" "a read of $owner/$repo after the pushes" queried_after "$mark" "$owner/$repo"
  until_true "$read_bound" "a read of $owner/$second_repo after the pushes" queried_after "$mark" "$owner/$second_repo"
  note "queries after the pushes: $(queries_after "$mark" | jq -sc 'map(.repositories)')"
  if queried_after "$mark" "$owner/$repo" "$owner/$second_repo"; then
    together=$try
    break
  fi
done
[ -n "$together" ] || fail "no query named both $owner/$repo and $owner/$second_repo after a push to each, in 3 tries"
phase two-repositories "tries=$together"
pass

begin mergeable-true
register_session mergeable-true
mark=$(last_request)
push_base base-push-mergeable 1111111111111111111111111111111111111111 2222222222222222222222222222222222222222
until_true "$read_bound" "a read after the base push" read_after "$mark" MERGEABLE "$head_one"
note "read after the push: $(reads_after "$mark" | jq -sc '.[0]'); holding ${quiet_window}s, a whole confirmation window"
sleep "$quiet_window"
count=$(event_count)
[ "$count" = 0 ] || fail "a pull request GitHub reads MERGEABLE got $count conflict event(s): $(events | jq -sc .)"
reads=$(reads_after "$mark" | jq -s --arg h "$head_one" '[.[] | select(.mergeable == "MERGEABLE" and .head == $h)] | length')
note "$reads read(s) after the push answered MERGEABLE; no conflict event in ${quiet_window}s"
phase mergeable-true "reads=$reads" "events=0"
pass

begin base-conflict
register_session base-conflict
set_pull "$head_one" CONFLICTING
mark=$(last_request)
pushed=$(now_ms)
push_base base-push-conflict 2222222222222222222222222222222222222222 3333333333333333333333333333333333333333
until_true "$event_bound" "the conflict event of head ${head_one:0:7} on the session's consumer" has_event "$head_one"
sleep $((publish_interval + 5))
check_event "$head_one"
total=$(event_count)
[ "$total" = 1 ] || fail "the session took $total merge-state events, want 1: $(events | jq -sc .)"
confirmation=$(confirmed_after "$mark" "$head_one")
read -r first last at <<<"$confirmation"
note "push $pushed; CONFLICTING reads at +$((first - pushed)) ms and +$((last - pushed)) ms ($((last - first)) ms apart); event at +$((at - pushed)) ms"
note "event: $(events | jq -sc '.[0]')"
phase base-conflict "pushed_ms=$pushed" "first_read_ms=$first" "confirming_read_ms=$last" "event_ms=$at" "events=1"
pass

begin same-head
register_session same-head
mark=$(last_request)
push_base base-push-again 3333333333333333333333333333333333333333 4444444444444444444444444444444444444444
until_true "$read_bound" "a read after the second base push" read_after "$mark" CONFLICTING "$head_one"
note "read after the push: $(reads_after "$mark" | jq -sc '.[0]'); holding ${quiet_window}s, a whole confirmation window"
sleep "$quiet_window"
count=$(event_count "$head_one")
total=$(event_count)
if [ "$count" != 1 ] || [ "$total" != 1 ]; then
  fail "a second base push with the same head left $count event(s) of it and $total in all, want 1 and 1: $(events | jq -sc .)"
fi
reads=$(reads_after "$mark" | jq -s --arg h "$head_one" '[.[] | select(.mergeable == "CONFLICTING" and .head == $h)] | length')
note "$reads read(s) after the push answered CONFLICTING for the same head; still one event"
phase same-head "reads=$reads" "events=1"
pass

begin new-head
register_session new-head
set_pull "$head_two" CONFLICTING
mark=$(last_request)
pushed=$(now_ms)
synchronize_head synchronize-new-head "$head_one" "$head_two"
until_true "$event_bound" "the conflict event of head ${head_two:0:7} on the session's consumer" has_event "$head_two"
sleep $((publish_interval + 5))
check_event "$head_two"
check_event "$head_one"
total=$(event_count)
[ "$total" = 2 ] || fail "the session took $total merge-state events, want 2: $(events | jq -sc .)"
[ "$(events | jq -rs 'map(.dedupe_key) | unique | length')" = 2 ] ||
  fail "the two heads' events share a dedupe key: $(events | jq -sc 'map(.dedupe_key)')"
confirmation=$(confirmed_after "$mark" "$head_two")
read -r first last at <<<"$confirmation"
note "push $pushed; CONFLICTING reads at +$((first - pushed)) ms and +$((last - pushed)) ms ($((last - first)) ms apart); event at +$((at - pushed)) ms"
note "event: $(events | jq -sc --arg h "$head_two" 'map(select(.head == $h))[0]')"
phase new-head "pushed_ms=$pushed" "first_read_ms=$first" "confirming_read_ms=$last" "event_ms=$at" "events=2"
pass

begin durable-consumer
seqs=$(events | jq -rs 'map(.seq) | join(",")')
highest=$(events | jq -s 'map(.seq) | max')
read_exec_env
stream_acked() {
  local answer
  answer=$( (exec_with_env PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp" \
    E2E_NATS_URL="$nats_url" E2E_SESSION_ID="$session_id" E2E_SEQS="$seqs" -- bun "$helper" stream) 2>>"$evidence/logs/stream.log") || return 1
  printf '%s\n' "$answer" >"$evidence/stream.json"
  jq -e --argjson highest "$highest" '.consumer.ack_floor >= $highest' "$evidence/stream.json" >/dev/null
}
until_true 30 "the session's consumer to ack both events" stream_acked
frame_ids=$(events | jq -sc 'map(.event_id)')
jq -e --arg s "$session_id" --argjson ids "$frame_ids" \
  '("notifications.github._._.merge_state." + $s + ".") as $form | .consumer.name == ("s-" + $s) and .consumer.durable_name == .consumer.name
    and (.messages | map(.envelope.event_id)) == $ids
    and all(.messages[]; .subject | startswith($form))' "$evidence/stream.json" >/dev/null ||
  fail "the stream does not hold both events on the session's durable consumer: $(cat "$evidence/stream.json")"
note "consumer $(jq -c .consumer "$evidence/stream.json")"
note "stored: $(jq -c '[.messages[] | {seq, subject, msg_id}]' "$evidence/stream.json")"
pass

begin stand-in-auth
refused=$(jq -s '[.[] | select((.auth // "") | startswith("refused"))] | length' "$github_requests")
[ "$refused" = 0 ] ||
  fail "the stand-in refused $refused request(s) of Dispatch's: $(jq -sc '[.[] | select((.auth // "") | startswith("refused"))]' "$github_requests")"
note "$(jq -s '[.[] | select(.auth == "app")] | length' "$github_requests") App JWT request(s) and $(jq -s '[.[] | select(.auth == "installation")] | length' "$github_requests") installation-token request(s) verified"
note "$(reads_after 0 | jq -s length) merge-state read(s) in all; paths the stand-in does not serve: $(jq -sc '[.[] | select(.unexpected) | .method + " " + .path] | unique' "$github_requests")"
pass
