#!/usr/bin/env bash
# The live proof that Dispatch's subscriber routes ask the Envoy listener for one topic's interests
# and the sessions those name, never for either whole list. It runs the real Envoy listener and the
# real envoy-dispatch, built from this checkout, on a nats-server of the run's own and a database of
# its own, with a recording proxy (lib/recording-proxy.ts) as Dispatch's ENVOY_URL. It makes an
# issue and a project document, and registers a session with the listener that follows both. Then,
# with no request through the proxy in flight, it turns the proxy's recording on, reads the four
# subscriber lists (GET /api/v1 and /api/v2, /issues/{key}/subscribers and
# /artifacts/{id}/subscribers), removes the session from the issue with the /api/v1 DELETE, and
# turns the recording off. The run fails, naming the line, on any recorded GET /v1/sessions without
# ids=, any recorded GET /v1/interests/ (the list or one session's) without subject=, and a
# recording that holds no GET /v1/sessions?ids= at all. The recording is scoped to those reads
# because Dispatch's issue reads fetch the route roster with a whole GET /v1/sessions by design,
# which is no subscriber read. scripts/e2e/docs/dispatch-subscriber-reads.md documents it.
#
# Run it from a checkout on a Linux host with go, bun (and this repository's bun install), jq,
# curl, psql and python3, no docker or root needed, as
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/dispatch-subscriber-reads.sh
#
# Inputs:
#   LEGION_TEST_PG_DSN    required: a loopback PostgreSQL with pgvector and pg_textsearch
#                         preloaded, as Dispatch's migrations need; the run creates a database of
#                         its own in it and drops it on any exit
#   LISTENER_BIN          a prebuilt Envoy listener; unset, the run builds ./cmd/listener
#   DISPATCH_BIN          a prebuilt envoy-dispatch; unset, the run builds ./cmd/dispatch. The
#                         negative control names one built at the pull request's base, whose
#                         subscriber routes read the whole session list, and the run fails naming
#                         that read
#   LEGION_E2E_NATS_BIN   a nats-server; unset, the run fetches the release the nats-server row of
#                         .github/ci-tools.yaml pins (v2.15.4, the version packages/envoy pins)
#   DISPATCH_SUBSCRIBER_READS_EVIDENCE_DIR   default a fresh directory under TMPDIR; kept and
#                         printed: the transcript, every service's log and the recorded requests
#
# Everything the run starts is its own and goes on any exit, by the exact pid it was started as:
# the nats-server, the listener, the proxy and Dispatch. Its database is dropped and its work
# directory, under TMPDIR, removed. No DISPATCH_*, ENVOY_*, NATS_*, PGHOSTADDR, PGSERVICE or
# PGSERVICEFILE variable of the caller's shell reaches any process of the run. Its nats-server
# listens on a loopback address of the run's own, which packages/envoy/scripts/lib/nats-host.sh
# claims (127.0.0.1 off Linux).
set -euo pipefail

# This script's inputs are read before the sweep below drops every DISPATCH_* variable.
listener_bin=${LISTENER_BIN:-}
dispatch_bin=${DISPATCH_BIN:-}
evidence=${DISPATCH_SUBSCRIBER_READS_EVIDENCE_DIR:-}
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE go with the rest: require_loopback_dsn in
# scripts/e2e/lib/loopback-dsn.sh says why a caller of the loopback guard clears the three.
for variable in $(compgen -e); do
  case $variable in
    DISPATCH_* | ENVOY_* | NATS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$variable" ;;
  esac
done

# The nats-server the run fetches when the caller names none: the version packages/envoy/go.mod
# pins. The Envoy listener refuses a nats-server below v2.11.12, v2.12.4 or v2.14.0
# (packages/envoy/natsversion).
nats_version=v2.15.4

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
evidence=${evidence:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-subscriber-reads-evidence.XXXXXXXX")}
mkdir -p "$evidence/logs"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"

work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-subscriber-reads.$$.XXXXXXXX")
export LEGION_E2E_RUN=$work
recorded=$evidence/recorded-requests.txt
check=setup
timeout_hook=
nats_pid=
listener_pid=
proxy_pid=
dispatch_pid=
# The run has its database's name from `setup`, before it creates it, so the drop below reads
# database_created, which the `create database` sets, and never names a database that is not there.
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

# cleanup stops what the run started, drops its database, and prints its last line through
# lib/run-verdict.sh: PASS only for a run that reached run_end, the script's last statement.
# Each service leads a process group of its own (start_process, lib/rig.sh), so stop_pid's
# SIGSTOP reaches nothing of the caller's. The cleanup ignores SIGHUP first, so a second signal, a
# hangup, does not cut it short.
cleanup() {
  local status=$?
  trap '' HUP
  set +e
  stop_pid "$dispatch_pid"
  stop_pid "$proxy_pid"
  stop_pid "$listener_pid"
  stop_pid "$nats_pid"
  release_nats_host
  if [ -n "$database_created" ]; then
    psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\" with (force)" >/dev/null ||
      echo "could not drop database $database; drop it by hand" >&2
  fi
  rm -rf "$work"
  run_verdict "$status" \
    "dispatch subscriber reads e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "dispatch subscriber reads e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# ---- inputs ------------------------------------------------------------------------------------------
echo "== setup"
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  fail "LEGION_TEST_PG_DSN is required: a loopback PostgreSQL with pgvector (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable) the run creates its own database in"
for tool in go bun jq curl psql python3; do
  command -v "$tool" >/dev/null || fail "$tool is required and is not on PATH"
done
for input in LISTENER_BIN:"$listener_bin" DISPATCH_BIN:"$dispatch_bin"; do
  [ -z "${input#*:}" ] || [ -x "${input#*:}" ] || fail "${input%%:*} names ${input#*:}, which is not an executable file"
done
# The database's name is only this shell's pid and random bytes, so the run has it here, and the
# one read of the DSN runs in this step, before the builds and the `create database`: the rewrite
# refuses every DSN the loopback guard refuses, and its refusal is the line this script fails with.
database=legion_e2e_subscriber_reads_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
database_url=''
run_database_url_env database_url LEGION_TEST_PG_DSN "$database" "the run creates and drops a database there" || fail "$database_url"
nats_bin=${LEGION_E2E_NATS_BIN:-}
if [ -z "$nats_bin" ]; then
  nats_bin=$work/bin/nats-server
  mkdir -p "$work/bin"
  note "LEGION_E2E_NATS_BIN names none; fetching nats-server $nats_version into $work/bin"
  fetch_nats_release "$nats_version" "$nats_bin" ||
    fail "could not fetch nats-server $nats_version; name a binary in LEGION_E2E_NATS_BIN instead"
fi
[ -x "$nats_bin" ] || fail "LEGION_E2E_NATS_BIN names $nats_bin, which is not an executable file"
note "nats-server $("$nats_bin" --version); LEGION_TEST_PG_DSN set (not printed)"

# ---- builds ------------------------------------------------------------------------------------------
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
go -C "$root/packages/envoy" build -o "$work/fixturebuckets" ./internal/testnats/cmd/fixturebuckets >>"$evidence/logs/build-go.log" 2>&1 ||
  fail "./internal/testnats/cmd/fixturebuckets did not build; see $evidence/logs/build-go.log"

# ---- services ----------------------------------------------------------------------------------------
check=services
echo "== $check"
# start_process (lib/rig.sh) appends to the service's log, so the nats-server's is emptied first: an
# evidence directory an earlier run used would show that run's ready line and port.
mkdir -p "$work/nats-store" "$work/web-dist"
claim_nats_host "$work/bin" || fail "no loopback address could be claimed for NATS (above)"
: >"$evidence/logs/nats.log"
start_process nats "$nats_bin" -js -a "$nats_host" -p -1 -sd "$work/nats-store"
until_true 60 "the nats-server to be ready" grep -q 'Server is ready' "$evidence/logs/nats.log"
nats_url="nats://$nats_host:$(report_port "$evidence/logs/nats.log" 'Listening for client connections on [^ ]*:')"
# No listener creates a bucket it copies: the run provisions its own server with them before the
# listener starts.
provision_fixture_buckets "$work/fixturebuckets" "$nats_url" "$evidence/logs/fixturebuckets.log"

psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null || fail "could not create database $database in LEGION_TEST_PG_DSN"
database_created=1

(umask 077 &&
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token" &&
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/dispatch-token" &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header")
listener() { curl -fsS --max-time 10 -H "@$work/envoy-auth-header" "$@"; }
# Neither service inherits this shell: a HOME or XDG directory holding legion/envoy.json would hand
# Dispatch a production configuration. Each serves on a port the kernel chose, held from that
# choice until it serves on it (lib/rig.sh's start_held). Each setting is a --setting, so it is the
# service's environment and nothing else's: its value is in no process's arguments, where every
# user of the machine would read it (the bearer tokens here, and Dispatch's database password and
# signing key below).
envoy_port="" dispatch_port=""
listener_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
  ENVOY_API_TOKEN="$(cat "$work/envoy-token")" ENVOY_LISTEN_HOST=127.0.0.1
  ENVOY_MACHINE_ID="legion-e2e-subscriber-reads-$$" NATS_URLS="$nats_url")
setting_flags "${listener_settings[@]}"
start_held listener envoy_port ENVOY_LISTEN_FD "${setting_flags[@]}" \
  --env 'PORT={port}' -- "$listener_bin"
until_true 60 "the Envoy listener" listener "http://127.0.0.1:$envoy_port/v1/sessions"

: >"$recorded"
: >"$evidence/logs/proxy.log"
start_process proxy bun "$root/scripts/e2e/lib/recording-proxy.ts" "http://127.0.0.1:$envoy_port" "$recorded"
await_start proxy "$proxy_pid" 30 "the recording proxy to report its port" \
  grep -q 'recording proxy on 127.0.0.1:' "$evidence/logs/proxy.log"
proxy_url="http://127.0.0.1:$(report_port "$evidence/logs/proxy.log" 'recording proxy on 127\.0\.0\.1:')"
recording() { curl -fsS --max-time 10 "$@"; }

# Its DATABASE_URL is the connection string run_database_url_env rebuilt, which carries the DSN's
# password, so xtrace is off while the start line is expanded and put back as it was after it: a
# run under `bash -x` traces no part of it.
case $- in *x*) dispatch_start_traced=1 ;; *) dispatch_start_traced=0 ;; esac
set +x
dispatch_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
  XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent
  DATABASE_URL="$database_url" DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")"
  DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1
  DISPATCH_LISTEN_HOST=127.0.0.1
  DISPATCH_SIGNING_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"
  DISPATCH_WEB_DIST="$work/web-dist" ENVOY_URL="$proxy_url"
  ENVOY_TOKEN="$(cat "$work/envoy-token")" NATS_URLS="$nats_url")
setting_flags "${dispatch_settings[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" \
  --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- \
  "$dispatch_bin"
((dispatch_start_traced == 0)) || set -x
dispatch_url=http://127.0.0.1:$dispatch_port
dispatch_serves() { curl -fsS --max-time 5 "$dispatch_url/healthz" | jq -e '.ok and .nats'; }
until_true 120 "Dispatch to serve, with NATS" dispatch_serves
note "NATS $nats_url, listener port $envoy_port, proxy $proxy_url, Dispatch $dispatch_url, database $database"

# dispatch METHOD PATH [BODY] asks Dispatch as the person alice, through its trusted identity
# header, and leaves the answer's status in `status` and its body in $work/answer.json.
dispatch() {
  local -a args=(-sS --max-time 30 -o "$work/answer.json" -w '%{http_code}' -X "$1" -H 'X-Dispatch-User: alice')
  [ -z "${3:-}" ] || args+=(-H 'Content-Type: application/json' --data "$3")
  status=$(curl "${args[@]}" "$dispatch_url$2" 2>>"$evidence/logs/curl.log") || status=000
}

# ---- the records -------------------------------------------------------------------------------------
check=records
echo "== $check"
dispatch POST /api/v1/projects '{"key":"SUBS","name":"Subscriber reads"}'
[ "$status" = 201 ] || fail "creating project SUBS answered $status: $(head -c 300 "$work/answer.json")"
dispatch POST /api/v1/issues '{"project":"SUBS","title":"An issue a session follows"}'
[ "$status" = 201 ] || fail "creating an issue answered $status: $(head -c 300 "$work/answer.json")"
issue=$(jq -r .key "$work/answer.json")
dispatch POST /api/v1/projects/SUBS/artifacts '{"name":"notes.md","content":"# Notes a session follows\n"}'
[ "$status" = 201 ] || fail "creating a project document answered $status: $(head -c 300 "$work/answer.json")"
document=$(jq -r .artifact.id "$work/answer.json")
document_topic="notifications.dispatch.document.$(jq -r '.artifact.project + "." + .artifact.slug' "$work/answer.json").>"
issue_topic="notifications.dispatch.issue.$issue.>"
follower=ses-e2e-subscriber-reads-follower
# The registration a plugin's heartbeat makes, straight onto the listener: it asks for the session
# consumer, as every plugin's registration does, since a registration that names no plugin and asks
# for none is refused (scripts/e2e/envoy-session-states.sh's `registered` says why).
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

# ---- the recorded reads ------------------------------------------------------------------------------
check='recorded-reads'
echo "== $check"
proxy_idle() { curl -fsS --max-time 5 "$proxy_url/__record/in-flight" | jq -e '.in_flight == 0'; }
until_true 60 "no request through the proxy to be in flight" proxy_idle
recording -X POST "$proxy_url/__record/on" >/dev/null || fail "the proxy did not turn its recording on"
for target in "/api/v1/issues/$issue/subscribers" "/api/v2/issues/$issue/subscribers" \
  "/api/v1/artifacts/$document/subscribers" "/api/v2/artifacts/$document/subscribers"; do
  dispatch GET "$target"
  [ "$status" = 200 ] || fail "GET $target answered $status: $(head -c 300 "$work/answer.json")"
  jq -e --arg s "$follower" '(if type == "array" then . else .items end) | any(.[]; .session_id == $s)' \
    "$work/answer.json" >/dev/null || fail "GET $target does not list $follower: $(head -c 300 "$work/answer.json")"
  note "GET $target lists $follower"
done
dispatch DELETE "/api/v1/issues/$issue/subscribers/$follower"
[ "$status" = 204 ] || fail "DELETE /api/v1/issues/$issue/subscribers/$follower answered $status: $(head -c 300 "$work/answer.json")"
note "DELETE /api/v1/issues/$issue/subscribers/$follower answered 204"
recording -X POST "$proxy_url/__record/off" >/dev/null || fail "the proxy did not turn its recording off"

# has_parameter NAME QUERY succeeds when the query string QUERY carries the parameter NAME.
has_parameter() { [[ "&$2" == *"&$1="* ]]; }
refused=()
ids_reads=0
while IFS= read -r line; do
  note "recorded $line"
  read -r method target <<<"$line"
  path=${target%%\?*} query=
  [[ $target != *\?* ]] || query=${target#*\?}
  [ "$method" = GET ] || continue
  case $path in
    /v1/sessions)
      if has_parameter ids "$query"; then
        ids_reads=$((ids_reads + 1))
      else
        refused+=("$line, a read of the whole session list with no ids=")
      fi
      ;;
    /v1/interests/*)
      has_parameter subject "$query" || refused+=("$line, an interest read with no subject=")
      ;;
  esac
done <"$recorded"
for refusal in ${refused[@]+"${refused[@]}"}; do
  echo "   refused: $refusal" >&2
done
[ "${#refused[@]}" -eq 0 ] || fail "Dispatch sent the listener ${refused[0]}"
[ "$ids_reads" -gt 0 ] || fail "the recording holds no GET /v1/sessions?ids= read (see $recorded)"
note "every recorded GET /v1/sessions carries ids= ($ids_reads reads) and every recorded GET /v1/interests/ carries subject="
echo "ok $check"
run_end
