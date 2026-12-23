#!/usr/bin/env bash
# The live proof of the answers read by cursor (packages/envoy/internal/dispatch/api/session_answers.go
# and sessionanswers/changes.go): a read of a session's answers that names no max_chars carries a
# cursor, and GET /api/v1/agents/{session_id}/answers?after=<cursor> answers exactly what changed
# since the read that returned it, each changed item as the full read renders it and each item the
# session reached that the full read no longer renders named removed, at less database time than
# the full read. It runs the real envoy-dispatch binary against a PostgreSQL the caller names, a
# NATS server of the run's own (internal/testnats/cmd/natsd), on which the server's outbox
# publishes, and the e2e harness's fake Envoy listener (packages/dispatch/e2e/fake-envoy.ts), and
# drives it over HTTP as one session and one person (answers-cursor.ts beside this script).
#
# The driver, in this order: sets up the project ANS and its issue ANS-1 routed to the session
# (`session:answers-cursor-e2e`), on which the session opens two asks and the person answers the
# second, writes an older comment and seeds 400 comments of their own; full-read, once the outbox
# has published every person's event, reads the session's answers with no max_chars and takes its
# cursor; answer, the person answers the first ask, and the read after the cursor names that answer
# alone, changed, as the full read renders it, and nothing removed; edit, the person edits the older
# comment, and the read after the answer's cursor names that comment alone, at its new words;
# retraction, one transaction on the run's database writes the retraction of the second ask's
# answer (below), and the read after the edit's cursor names that answer removed and nothing
# changed; nothing-new, a read after the retraction's cursor names nothing; stale-cursor, a cursor
# with the right event id and another time answers 409 ANSWERS_CURSOR_STALE; after-with-max-chars,
# after beside max_chars answers 400 INVALID_QUERY; and db-ms, for each step's after reads that
# answered 200 and named its change, the least db_ms of the server's access-log lines is under the
# least of the full-read step's, every line printed. The full read and each step's after read are
# made three times in a row, each naming the same items or the same change: a connection's first
# run of a statement it has not run before plans it, and Dispatch runs each read many times on each
# pooled connection. The outbox publishes asynchronously, so before each read after a write the
# driver waits until the outbox has published every person's event, then reads with the same
# cursor until the change shows, for 30 s at most, and then requires the answer to be exactly that
# change. Each step prints `== <step>`, what it read, and `ok <step>` or `FAIL <step>: <why>`; the
# first FAIL ends the run, exit 1.
#
# The retraction is the one write that goes through no route. No route of this build takes an
# answer back: a resolve, retraction or decline of an answered ask answers 409 ASK_ANSWERED, and a
# document's settlement retracts only an open ask, while the asks table holds a row answered
# exactly when it carries an answer (asks_answer_state_check). A retracted answer exists only as
# the rows a release before those rules left, which the driver writes as such a settlement wrote
# them, in one transaction under the issue's owner lock: the ask's row resolved with no answer and
# the resolution `retracted` in the name of the system actor document-settlement, its graph node
# cleared so the row is read as such a row is (asks.NodeAnswerJSONOf), and that resolution's
# ask.resolved event appended on ANS-1 at the issue's next seq.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [DISPATCH_BIN=<envoy-dispatch>] bash scripts/e2e/answers-cursor.sh
#
# DATABASE_URL is required, and the run refuses to start without it: it names a loopback PostgreSQL
# (127.0.0.1, localhost or ::1, as scripts/e2e/lib/loopback-dsn.py reads the DSN with libpq's own
# parser) whose `public` schema this run empties before the server migrates it, keeping the
# extensions that schema holds, and it leaves what the run wrote there for inspection. The driver
# reads it too, for the outbox's progress, and writes the retraction there.
# DISPATCH_BIN is optional and names a prebuilt envoy-dispatch: built from a main without the
# cursor, it is this proof's negative control, and the run fails at full-read, whose answer carries
# no cursor; unset, the script builds ./cmd/dispatch with -tags testhooks from this checkout.
#
# Every process serves on a port the kernel picks. NATS (`-p -1`), on a loopback address natsd
# claims for itself (never 127.0.0.1 on Linux), logs the address and port it listens on, which the
# script reads back and dials (lib/rig.sh's report_address). The fake listener, whose
# FAKE_ENVOY_PORT the sweep below drops, binds port 0 on 127.0.0.1 itself and logs the port it got,
# which the script reads back (lib/rig.sh's report_port). envoy-dispatch serves on a socket the
# script holds from the kernel's pick until the server serves on it, handed over as
# DISPATCH_LISTEN_FD (lib/rig.sh's start_held). The work directory, under TMPDIR, holds the
# binaries, the server's port file and every process's log, the server's access log among them:
# removed when the run passes, kept and printed when it fails.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
# What lib/rig.sh reads of its caller: start_process and await_start log under $evidence/logs, the
# work directory's once the build makes it, and start_held keeps the server's port file in $work.
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

# DISPATCH_BIN, NATSD_BIN and FIXTUREBUCKETS_BIN are this script's inputs, read before the sweep
# below drops every DISPATCH_* variable: builds a caller hands the run (lib/rig.sh's rig_runfile).
# LEGION_TEST_PG_DSN, a Bazel target's postgres service, stands for DATABASE_URL.
dispatch_bin=$(rig_runfile "${DISPATCH_BIN:-}")
natsd_bin=$(rig_runfile "${NATSD_BIN:-}")
fixturebuckets_bin=$(rig_runfile "${FIXTUREBUCKETS_BIN:-}")
database_url=${DATABASE_URL:-${LEGION_TEST_PG_DSN:-}}

# A Legion pane exports the real listener (ENVOY_URL), the real Dispatch (DISPATCH_URL,
# DISPATCH_TOKEN_FILE) and an nkey for the real NATS; nothing this run starts inherits any of it.
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE go with them: require_loopback_dsn in
# scripts/e2e/lib/loopback-dsn.sh says why a caller of the loopback guard clears the three.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | FAKE_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

# The work directory is made once the prerequisites hold, so a refused run leaves nothing behind.
work=''
nats_pid=''
fake_envoy_pid=''
dispatch_pid=''
# require_loopback_dsn and start_held assign these by name.
db_host=''
dispatch_port=''

# cleanup stops what the run started and prints the run's last line through lib/run-verdict.sh,
# which exits with rc: the script's own status for EXIT, 128 plus the signal's number for INT and
# TERM. PASS needs rc 0 and run_end, the script's last statement, so a run that a HUP ended, whose
# EXIT trap reads 0, reads FAIL as an interrupted run does. The work directory goes with a pass.
cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  stop_pid "$dispatch_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
  if [ -n "$work" ]; then
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin" "${work:?}/nats-store"
    fi
  fi
  run_verdict "$rc" \
    "answers cursor e2e: PASS in $((SECONDS - started))s" \
    "answers cursor e2e: FAIL at $check after $((SECONDS - started))s${work:+ (logs: $work)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "$database_url" ] ||
  fail "DATABASE_URL is required: it names a loopback PostgreSQL database this run resets (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
for tool in bun curl psql openssl python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
case "$database_url" in
  postgres://* | postgresql://*) ;;
  *) fail "DATABASE_URL must be a postgres:// or postgresql:// URL" ;;
esac
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" || fail "$db_host"
if [ -n "$dispatch_bin" ]; then
  [ -x "$dispatch_bin" ] || fail "DISPATCH_BIN=$dispatch_bin is not an executable file"
fi
note "database host $db_host (URL not printed)"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/answers-cursor.XXXXXXXX")
evidence=$work
note "work directory $work"
mkdir -p "$work/bin" "$work/web-dist" "$work/logs"
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/envoy-dispatch
  rig_envoy_bin '' "$dispatch_bin" ./cmd/dispatch testhooks
else
  note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
fi
rig_envoy_bin "$natsd_bin" "$work/bin/natsd" ./internal/testnats/cmd/natsd
rig_envoy_bin "$fixturebuckets_bin" "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
pass

begin reset-database
# Empty, migrations included: the server migrates the new schema at boot, so a binary of main and
# this checkout's each start from a database of their own migrations. empty_public_schema
# (lib/loopback-dsn.sh) says what goes and why the schema's extensions stay.
empty_public_schema "$database_url" || fail "could not empty the database's public schema"
pass

begin nats
# The port is the kernel's pick (`-p -1`) on the loopback address natsd claims, read back from the
# line the server logs once it listens. Dispatch makes no stream and no listener makes a bucket it
# copies, so the run's own server is provisioned as a deployment's is: natsd makes
# ENVOY_NOTIFICATIONS (`-envoy-stream`), which holds the session's topic the outbox publishes to,
# and fixturebuckets the buckets a listener copies.
start_process nats "$work/bin/natsd" -envoy-stream -p -1 -store_dir "$work/nats-store"
await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
  grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$work/logs/nats.log"
nats_address=$(report_address "$work/logs/nats.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address; see $work/logs/nats.log"
nats_url=nats://$nats_address
provision_fixture_buckets "$work/bin/fixturebuckets" "$nats_url" "$work/logs/fixturebuckets.log"
note "JetStream on $nats_url"
pass

begin fake-envoy
# FAKE_ENVOY_PORT is unset, so the fake binds port 0 (packages/dispatch/e2e/harness-ports.ts) and
# logs `fake envoy listener on 127.0.0.1:<port>` once it listens.
start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to report its port" \
  report_port "$work/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:'
envoy_port=$(report_port "$work/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:') ||
  fail "the fake Envoy listener logged no port; see $work/logs/fake_envoy.log"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$envoy_port/healthz"
note "fake Envoy listener on http://127.0.0.1:$envoy_port"
pass

begin dispatch
# The server gets these settings and nothing else (start_held's --setting): they reach it through
# its environment, so the database URL and the agent token are in no process's arguments, which
# every user of the machine reads while it runs. Identity is the production cookie, minted at the
# dev sign-in route (DISPATCH_DEV_SIGNIN=1) with a signing key the process generates for itself;
# HOME and the XDG directories name nothing, so no envoy.json, data directory or AWS profile of the
# caller's is read. The outbox runs as a deployment's runs, publishing to the run's NATS. The
# server writes one access-log line for each request to its log, $work/logs/dispatch.log, which the
# driver reads for each answers read's db_ms. It serves on a socket held from the kernel's pick of
# its port until it serves on it (lib/rig.sh's start_held), handed over as descriptor 3, which
# start_held names in DISPATCH_LISTEN_FD itself. held-port.py puts the port in for {port} in its two
# --env values, DISPATCH_PORT and DISPATCH_SERVER_URL, which name no secret, since an --env is on
# held-port.py's command line; start_held sets dispatch_port once the socket is held.
agent_token=$(openssl rand -hex 24)
start_held dispatch dispatch_port DISPATCH_LISTEN_FD \
  --setting PATH="$PATH" \
  --setting TMPDIR="$work" \
  --setting HOME=/nonexistent \
  --setting XDG_CACHE_HOME=/nonexistent \
  --setting XDG_CONFIG_HOME=/nonexistent \
  --setting XDG_DATA_HOME=/nonexistent \
  --setting DATABASE_URL="$database_url" \
  --setting DISPATCH_AGENT_TOKEN="$agent_token" \
  --setting DISPATCH_DEV_SIGNIN=1 \
  --setting DISPATCH_IDENTITY=cookie \
  --setting DISPATCH_INSECURE_COOKIE=1 \
  --setting DISPATCH_LISTEN_HOST=127.0.0.1 \
  --setting DISPATCH_WEB_DIST="$work/web-dist" \
  --setting ENVOY_URL="http://127.0.0.1:$envoy_port" \
  --setting NATS_URLS="$nats_url" \
  --env 'DISPATCH_PORT={port}' \
  --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
  -- "$dispatch_bin"
dispatch_url=http://127.0.0.1:$dispatch_port
await_start dispatch "$dispatch_pid" 60 "envoy-dispatch to answer /healthz" \
  curl -fsS --max-time 2 "$dispatch_url/healthz"
note "envoy-dispatch on $dispatch_url, outbox publishing to $nats_url"
pass

check=steps
status=0
ANSWERS_CURSOR_E2E_AGENT_TOKEN=$agent_token \
  ANSWERS_CURSOR_E2E_DATABASE_URL=$database_url \
  bun "$root/scripts/e2e/answers-cursor.ts" "$dispatch_url" "$work/logs/dispatch.log" ||
  status=$?
kill -0 "$dispatch_pid" 2>/dev/null || fail "envoy-dispatch exited during the run; see $work/logs/dispatch.log"
case "$status" in
  0) ;;
  1) fail "a step failed (above)" ;;
  *) fail "the driver stopped before its steps (status $status)" ;;
esac
run_end
