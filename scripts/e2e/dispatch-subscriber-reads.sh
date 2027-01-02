#!/usr/bin/env bash
set -euo pipefail

listener_bin=${LISTENER_BIN:-}
dispatch_bin=${DISPATCH_BIN:-}
evidence=${DISPATCH_SUBSCRIBER_READS_EVIDENCE_DIR:-}
for variable in $(compgen -e); do
  case $variable in
    DISPATCH_* | ENVOY_* | NATS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$variable" ;;
  esac
done

nats_version=v2.15.4

root=$(cd "$(dirname "$0")/../.." && pwd)
nats_envoy=$root/packages/envoy
started=$SECONDS
evidence=${evidence:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-subscriber-reads-evidence.XXXXXXXX")}
mkdir -p "$evidence/logs"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"

work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-subscriber-reads.$$.XXXXXXXX")
export LEGION_E2E_RUN=$work
recorded=$evidence/recorded-requests.jsonl
check=setup
timeout_hook=
nats_pid=
listener_pid=
recorder_pid=
dispatch_pid=
database=
database_created=

note() { echo "   $*"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=../../packages/envoy/scripts/lib/nats-host.sh
. "$root/packages/envoy/scripts/lib/nats-host.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

cleanup() {
  local status=$?
  trap '' HUP
  set +e
  stop_pid "$dispatch_pid"
  stop_pid "$recorder_pid"
  stop_pid "$listener_pid"
  stop_pid "$nats_pid"
  release_nats_host
  if [ -n "$database_created" ]; then
    psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\" with (force)" >/dev/null || {
      echo "could not drop database $database; drop it by hand" >&2
      [ "$status" -ne 0 ] || { status=1 check=cleanup; }
    }
  fi
  rm -rf "$work"
  run_verdict "$status" \
    "dispatch subscriber reads e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "dispatch subscriber reads e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo "== setup"
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  fail "LEGION_TEST_PG_DSN is required: a loopback PostgreSQL with pgvector (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable) the run creates its own database in"
for tool in go bun jq curl psql python3; do
  command -v "$tool" >/dev/null || fail "$tool is required and is not on PATH"
done
for input in LISTENER_BIN:"$listener_bin" DISPATCH_BIN:"$dispatch_bin"; do
  [ -z "${input#*:}" ] || [ -x "${input#*:}" ] || fail "${input%%:*} names ${input#*:}, which is not an executable file"
done
database=legion_e2e_subscriber_reads_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
database_url=''
require_loopback_env db_host LEGION_TEST_PG_DSN "the run creates and drops a database there" --reject-sslpassword || fail "$db_host"
run_database_url_env database_url LEGION_TEST_PG_DSN "$database" "the run creates and drops a database there" || fail "$database_url"
require_nats_server
note "LEGION_TEST_PG_DSN set (not printed)"

check=builds
echo "== $check"
if [ -z "$listener_bin" ]; then
  listener_bin=$work/envoy-listener
  go -C "$root/packages/envoy" build -o "$listener_bin" ./cmd/listener >>"$evidence/logs/build-go.log" 2>&1 ||
    fail "./cmd/listener did not build; see $evidence/logs/build-go.log"
  note "built the listener from $root/packages/envoy"
else
  note "the listener is LISTENER_BIN=$listener_bin"
fi
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/envoy-dispatch
  go -C "$root/packages/envoy" build -o "$dispatch_bin" ./cmd/dispatch >>"$evidence/logs/build-go.log" 2>&1 ||
    fail "./cmd/dispatch did not build; see $evidence/logs/build-go.log"
  note "built envoy-dispatch from $root/packages/envoy"
else
  note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
fi
go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$work/fixturebuckets" ./internal/testnats/cmd/fixturebuckets >>"$evidence/logs/build-go.log" 2>&1 ||
  fail "./internal/testnats/cmd/fixturebuckets did not build; see $evidence/logs/build-go.log"

check=services
echo "== $check"
mkdir -p "$work/nats-store" "$work/web-dist"
claim_nats_host "$work/bin" || fail "no loopback address could be claimed for NATS (above)"
: >"$evidence/logs/nats.log"
start_process nats "$nats_bin" -js -a "$nats_host" -p -1 -sd "$work/nats-store"
until_true 60 "the nats-server to be ready" grep -q 'Server is ready' "$evidence/logs/nats.log"
nats_url="nats://$nats_host:$(report_port "$evidence/logs/nats.log" 'Listening for client connections on [^ ]*:')"
provision_fixture_buckets "$work/fixturebuckets" "$nats_url" "$evidence/logs/fixturebuckets.log" -dispatch-endpoints

psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null || fail "could not create database $database in LEGION_TEST_PG_DSN"
database_created=1

case $- in *x*) traced=1 ;; *) traced=0 ;; esac
set +x
(umask 077 &&
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token" &&
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/dispatch-token" &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header")
listener() { curl -fsS --max-time 10 -H "@$work/envoy-auth-header" "$@"; }
envoy_port="" dispatch_port=""
machine_id=legion-e2e-subscriber-reads-$$
listener_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
  ENVOY_API_TOKEN="$(cat "$work/envoy-token")" ENVOY_LISTEN_HOST=127.0.0.1
  ENVOY_MACHINE_ID="$machine_id" ENVOY_DISPATCH_ENDPOINTS=on NATS_URLS="$nats_url")
setting_flags "${listener_settings[@]}"
start_held listener envoy_port ENVOY_LISTEN_FD "${setting_flags[@]}" \
  --env 'PORT={port}' -- "$listener_bin"
((traced == 0)) || set -x
until_true 60 "the Envoy listener" listener "http://127.0.0.1:$envoy_port/v1/sessions"

: >"$recorded"
start_process recorder bun "$root/scripts/e2e/lib/recording-nats.ts" "$nats_url" "$machine_id" "$recorded"
await_start recorder "$recorder_pid" 30 "the recorder to subscribe" \
  grep -q 'recording what Dispatch' "$evidence/logs/recorder.log"

set +x
dispatch_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
  XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent
  DATABASE_URL="$database_url" DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")"
  DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1
  DISPATCH_LISTEN_HOST=127.0.0.1
  DISPATCH_SIGNING_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"
  DISPATCH_WEB_DIST="$work/web-dist" NATS_URLS="$nats_url" ENVOY_MACHINE_ID="$machine_id")
setting_flags "${dispatch_settings[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" \
  --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- \
  "$dispatch_bin"
((traced == 0)) || set -x
dispatch_url=http://127.0.0.1:$dispatch_port
dispatch_serves() { curl -fsS --max-time 5 "$dispatch_url/healthz" | jq -e '.ok and .nats'; }
until_true 120 "Dispatch to serve, with NATS" dispatch_serves
note "NATS $nats_url, listener port $envoy_port, Dispatch $dispatch_url, database $database"

dispatch() {
  local -a args=(-sS --max-time 30 -o "$work/answer.json" -w '%{http_code}' -X "$1" -H 'X-Dispatch-User: alice')
  [ -z "${3:-}" ] || args+=(-H 'Content-Type: application/json' --data "$3")
  status=$(curl "${args[@]}" "$dispatch_url$2" 2>>"$evidence/logs/curl.log") || status=000
}

check=records
echo "== $check"
dispatch POST /api/v2/projects '{"key":"SUBS","name":"Subscriber reads"}'
[ "$status" = 201 ] || fail "creating project SUBS answered $status: $(head -c 300 "$work/answer.json")"
dispatch POST /api/v2/issues '{"project":"SUBS","title":"An issue a session follows"}'
[ "$status" = 201 ] || fail "creating an issue answered $status: $(head -c 300 "$work/answer.json")"
issue=$(jq -r .key "$work/answer.json")
dispatch POST /api/v1/projects/SUBS/artifacts '{"name":"notes.md","content":"# Notes a session follows\n"}'
[ "$status" = 201 ] || fail "creating a project document answered $status: $(head -c 300 "$work/answer.json")"
document=$(jq -r .artifact.id "$work/answer.json")
document_topic="notifications.dispatch.document.$(jq -r '.artifact.project + "." + .artifact.slug' "$work/answer.json").>"
issue_topic="notifications.dispatch.issue.$issue.>"
follower=ses-e2e-subscriber-reads-follower
registration=$(jq -cn --arg s "$follower" --arg d "$work" --arg issue "$issue_topic" --arg document "$document_topic" \
  '{session_id:$s,dir:$d,title:"subscriber reads follower",self_subscribed:true,driving:true,
    topics:[$issue,$document],delivery:{consumer:true}}')
listener -X POST -H 'Content-Type: application/json' --data "$registration" \
  "http://127.0.0.1:$envoy_port/v1/interests/subscribe" >"$evidence/logs/registration.json" ||
  fail "registering $follower with the listener failed; see $evidence/logs/registration.json"
note "issue $issue, document $document; $follower follows $issue_topic and $document_topic"
lists_follower() {
  dispatch GET "/api/v1/issues/$issue/subscribers"
  [ "$status" = 200 ] && jq -e --arg s "$follower" 'any(.[]; .session_id == $s)' "$work/answer.json" >/dev/null
}
until_true 60 "Dispatch to list $follower as the issue's subscriber" lists_follower

check='recorded-reads'
echo "== $check"
asked_since() { tail -n +"$(($1 + 1))" "$recorded"; }
asked_on() { asked_since "$1" | jq -se --arg subject "$2" 'any(.[]; .subject == $subject)'; }
# shellcheck disable=SC2016 # a stream's subject begins with $
whole_presence='select(.subject == "$JS.API.STREAM.INFO.KV_envoy_presence" and (.request.subjects_filter // "$KV.envoy_presence.*.*") == "$KV.envoy_presence.*.*")'
before=$(wc -l <"$recorded")
for target in "/api/v1/issues/$issue/subscribers" "/api/v2/issues/$issue/subscribers" \
  "/api/v1/artifacts/$document/subscribers" "/api/v2/artifacts/$document/subscribers"; do
  dispatch GET "$target"
  [ "$status" = 200 ] || fail "GET $target answered $status: $(head -c 300 "$work/answer.json")"
  jq -e --arg s "$follower" '(if type == "array" then . else .items end) | any(.[]; .session_id == $s)' \
    "$work/answer.json" >/dev/null || fail "GET $target does not list $follower: $(head -c 300 "$work/answer.json")"
  note "GET $target lists $follower"
done
dispatch DELETE "/api/v2/issues/$issue/subscribers/$follower"
removal=$status
note "DELETE /api/v2/issues/$issue/subscribers/$follower answered $removal"
until_true 30 "the recorder to hold the removal" asked_on "$before" "envoy.interests.v1.unfollow.dispatch.$machine_id"
asked=$evidence/subscriber-requests.jsonl
asked_since "$before" >"$asked"
while IFS= read -r line; do note "recorded $line"; done < <(jq -r '"\(.subject) \(.request | tojson)"' "$asked")
refused=$(jq -r "$whole_presence | .subject + \" names no session, a read of every session's presence\"" "$asked"
  jq -r --arg machine "$machine_id" '
    if .subject == "envoy.sessions.v1.roles.dispatch." + $machine then .subject + " asks for every session"
    elif .subject == "envoy.interests.v1.list.dispatch." + $machine and (.request.subject // "") == "" then .subject + " names no subject, a read of every follow"
    else empty end' "$asked")
[ -z "$refused" ] || fail "Dispatch asked for a whole list: ${refused//$'\n'/; }"
named=$(jq -s --arg filter "\$KV.envoy_presence.$follower.*" 'map(select(.request.subjects_filter? == $filter)) | length' "$asked")
[ "$named" -gt 0 ] || fail "the recording holds no read of $follower's presence (see $asked)"
[ "$removal" = 202 ] || fail "DELETE /api/v2/issues/$issue/subscribers/$follower answered $removal: $(head -c 300 "$work/answer.json")"
note "each recorded question about follows names a subject, and each presence read a session ($named of $follower)"
echo "ok $check"

check='recorder-sees-a-whole-read'
echo "== $check"
before=$(wc -l <"$recorded")
dispatch GET /api/v1/agents
[ "$status" = 200 ] || fail "GET /api/v1/agents answered $status: $(head -c 300 "$work/answer.json")"
saw_whole_read() { [ -n "$(asked_since "$before" | jq -c "$whole_presence")" ]; }
until_true 30 "the recorder to hold the Agents list's read of every session" saw_whole_read
note "the Agents list reads every session, and the recorder holds that read"
echo "ok $check"
run_end
