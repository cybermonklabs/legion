#!/usr/bin/env bash
# The live proof of the check states settler (packages/envoy/internal/dispatch/api/check_states.go)
# and of a `test` handoff (api/handoffs.go): Dispatch appends one check.state_changed event for each
# change of the state of a `before_merge` check of an issue at each open head of its pull requests
# and at each head an open pull request left, in the transaction that stores the state in
# check_states naming that event's seq (event_seq), and none for a write that changes no state; it
# publishes, with no mark, each row of check_states or check_state_sets that names no event
# (event_seq 0), as a release that withholds the event stores it; and a `test` handoff waits for no
# check state, is recorded while a state it follows cannot settle, and stores no
# check_states_serial. It runs the real envoy-dispatch binary against a PostgreSQL the caller
# names, a NATS server of the run's own (internal/testnats/cmd/natsd), the e2e harness's fake
# Envoy listener (packages/dispatch/e2e/fake-envoy.ts) and its fake GitHub
# (packages/dispatch/e2e/fake-github.ts, which the server reads as DISPATCH_GITHUB_API_BASE),
# records each result and writes each
# handoff with the real `dispatch` command, publishes each pull-request event as the normalized
# `pull_request` envelope on `notifications.github.acme.app.pr.70`, the one path Dispatch's
# delivery intake reads, reads what the server's outbox publishes on
# `notifications.dispatch.issue.ACME-1.>`, which holds the subject the Legion daemon's durable
# consumes, and reads what the settler stored on the run's database (check-states-publish.ts
# beside this script).
#
# Its cases, on the issue ACME-1 with the `before_merge` checks k1 and k2 and its pull request #70
# at H1 and then at H2, chosen with CHECK_STATES_PUBLISH_E2E_CASES (a comma- or space-separated
# list; every case when it is unset or empty), in this order: open-head, the `opened` envelope at
# H1 and a fail of k1 there, k1 at H1 stored no for fail, then the fail retracted and k1 at H1
# stored no for no_result; former-head, the `synchronize` envelope from H1 to H2 and a pass of k1
# at H1, stored yes; no-change, a pass of k2 at H2 stored yes, the same pass again stored as it
# was once its mark is settled, with no envelope, then the two passes retracted; test-handoff, a
# fail of k2 at H2 and at once `dispatch handoff-write --phase test`, which exits 0 within 20 s
# recording one test handoff with its check_states_serial unset (the stored column null, and the
# API's read of the handoff without the member), then k2 stored no for fail;
# test-handoff-unsettled, with the settler's lease of ACME-1 held on a connection of the driver's
# own, a pass of k1 at H2 and `dispatch handoff-write --phase test`, which exits 0 within 20 s
# recording one test handoff with its serial unset while k1 at H2 stays stored as it was and
# ACME-1 still owes the pass's mark, then with the lease let go k1 stored yes; and withheld-row,
# with the lease held, one transaction on its connection that writes what a settle that withholds
# the event writes (ACME-1 marked owed, event_seq 0 on the rows of k1, k2 and the set at H2, and
# ACME-1's due marks deleted), no envelope while the lease is held, then with the lease let go
# exactly two envelopes, k1 and k2 at H2, carrying the states stored before, each row naming its
# event, and their serials the two after the issue's; and withheld-set, the same with event_seq 0
# on the set at H1 alone, the head #70 left, no envelope while the lease is held, then exactly one
# envelope, the set form at H1, whose seq the set's row names. Every state is read once ACME-1 owes no
# mark, and each change of one comes with exactly one check.state_changed envelope before the
# envelope of a later event of ACME-1, a comment the driver posts once it has read the state
# stored: its payload carries the state stored, and its event's seq is the row's event_seq. The
# event commits with the state, below that later event, and the outbox sends an issue's events in
# id order, so its envelope comes first (the driver's header says where). The setup's heads come
# with one envelope of each of k1 and k2 too, and the serials of the run's state envelopes, in the
# order of their event ids, run 1, 2, 3 and on with no gap. An envelope, event_seq or serial
# assertion that fails does not stop its case, which goes on through the retractions the next
# case needs. Each case
# brings the pull request to the head it needs itself, so each runs alone. Each case prints
# `== <case>`, what it read, and `ok <case>` or `FAIL <case>: <why>`; every chosen case runs, and
# any FAIL, of a case or of the run's check of its state envelopes, exits 1.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [DISPATCH_BIN=<envoy-dispatch>] [CHECK_STATES_PUBLISH_E2E_CASES=<case>[,<case>...]] \
#     bash scripts/e2e/check-states-publish.sh
#
# DATABASE_URL is required, and the run refuses to start without it: it names a loopback PostgreSQL
# (127.0.0.1, localhost or ::1, as scripts/e2e/lib/loopback-dsn.py reads the DSN with libpq's own
# parser) whose `public` schema this run empties before the server migrates it, keeping the
# extensions that schema holds, and it leaves what the run wrote there for inspection. The driver
# reads it too: the states the settler stored and the seqs of the events that carried them, the
# marks it owes, each handoff's stored serial, ACME-1's check states serial, and, in
# test-handoff-unsettled, withheld-row and withheld-set, a connection of its own that holds the
# settler's lease, on which withheld-row and withheld-set write what a settle that withholds the
# event writes.
# DISPATCH_BIN is optional and names a prebuilt envoy-dispatch: built from main at c508a7cd4444f,
# whose server withholds check.state_changed, it is this proof's negative control, and every case
# fails on its first envelope wait (no state envelope comes before the later event's), withheld-row
# and withheld-set after the others on rows that never name an event; unset, the script builds
# ./cmd/dispatch from this checkout.
#
# Every process serves on a port the kernel picks. NATS (`-p -1`), on a loopback address natsd
# claims for itself (never 127.0.0.1 on Linux), logs the address and port it listens on, which the
# script reads back and dials (lib/rig.sh's report_address). The two fakes, whose port variables
# (FAKE_ENVOY_PORT, FAKE_GITHUB_PORT) the sweep below drops, bind port 0 on 127.0.0.1 themselves and
# log the port they got, which the script reads back (lib/rig.sh's report_port). envoy-dispatch serves
# on a socket the script holds from the kernel's pick until the server serves on it, handed over as
# DISPATCH_LISTEN_FD (lib/rig.sh's start_held). The work directory, under TMPDIR, holds the
# binaries, the server's port file and every process's log: removed when the run passes, kept and
# printed when it fails.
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

# DISPATCH_BIN is this script's input, read before the sweep below drops every DISPATCH_* variable.
dispatch_bin=${DISPATCH_BIN:-}
database_url=${DATABASE_URL:-}
cases=${CHECK_STATES_PUBLISH_E2E_CASES:-}

# A Legion pane exports the real listener (ENVOY_URL), the real Dispatch (DISPATCH_URL,
# DISPATCH_TOKEN_FILE) and an nkey for the real NATS; nothing this run starts inherits any of it.
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE go with them: require_loopback_dsn in
# scripts/e2e/lib/loopback-dsn.sh says why a caller of the loopback guard clears the three.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | FAKE_* | AGENT_SECRETS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-broker.sh
. "$root/scripts/e2e/lib/dispatch-broker.sh"

# The work directory is made once the prerequisites hold, so a refused run leaves nothing behind.
work=''
nats_pid=''
fake_envoy_pid=''
fake_github_pid=''
dispatch_pid=''

# cleanup stops what the run started and prints the run's last line through lib/run-verdict.sh,
# which exits with rc: the script's own status for EXIT, 128 plus the signal's number for INT and
# TERM. PASS needs rc 0 and run_end, the script's last statement, so a run that a HUP ended, whose
# EXIT trap reads 0, reads FAIL as an interrupted run does. The work directory goes with a pass.
cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  stop_pid "$dispatch_pid"
  stop_pid "$fake_github_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
  stop_pid "$dispatch_broker_pid"
  if [ -n "$work" ]; then
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin" "${work:?}/nats-store"
    fi
  fi
  run_verdict "$rc" \
    "check states publish e2e: PASS in $((SECONDS - started))s" \
    "check states publish e2e: FAIL at $check after $((SECONDS - started))s${work:+ (logs: $work)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "$database_url" ] ||
  fail "DATABASE_URL is required: it names a loopback PostgreSQL database this run resets (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
for tool in go bun curl psql openssl python3; do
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
note "database host $db_host (URL not printed); cases ${cases:-all}"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/check-states-publish.XXXXXXXX")
evidence=$work
note "work directory $work"
mkdir -p "$work/bin" "$work/web-dist" "$work/logs"
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/envoy-dispatch
  go -C "$root/packages/envoy" build -tags testhooks -o "$dispatch_bin" ./cmd/dispatch || fail "./cmd/dispatch did not build"
  note "built envoy-dispatch from $root/packages/envoy"
else
  note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
fi
go -C "$root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
  fail "./internal/testnats/cmd/natsd did not build"
go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "./internal/testnats/cmd/fixturebuckets did not build"
pass

begin reset-database
# Empty, migrations included: the server migrates the new schema at boot, so a binary of main and
# this checkout's each start from a database of their own migrations. empty_public_schema
# (lib/loopback-dsn.sh) says what goes and why the schema's extensions stay.
empty_public_schema "$database_url" || fail "could not empty the database's public schema"
pass

begin broker
dispatch_broker_start
pass

begin nats
# The port is the kernel's pick (`-p -1`) on the loopback address natsd claims, read back from the
# line the server logs once it listens. Dispatch makes no stream and no listener makes a bucket it
# copies, so the run's own server is provisioned as a deployment's is: natsd makes
# ENVOY_NOTIFICATIONS (`-envoy-stream`), and fixturebuckets the buckets a listener copies, among
# them the CI record's bucket the check states settler reads.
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

begin fake-github
# FAKE_GITHUB_PORT is unset, so the fake binds port 0 as the fake Envoy does, and logs
# `fake github listener on 127.0.0.1:<port>` once it listens.
start_process fake_github bun "$root/packages/dispatch/e2e/fake-github.ts"
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to report its port" \
  report_port "$work/logs/fake_github.log" 'fake github listener on 127\.0\.0\.1:'
github_port=$(report_port "$work/logs/fake_github.log" 'fake github listener on 127\.0\.0\.1:') ||
  fail "the fake GitHub logged no port; see $work/logs/fake_github.log"
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$github_port/healthz"
github_url=http://127.0.0.1:$github_port
note "fake GitHub on $github_url"
pass

begin dispatch
# The server gets these settings and nothing else (start_held's --setting): they reach it through
# its environment, so the database URL, the agent token and the App key are in no process's
# arguments, which every user of the machine reads while it runs. Identity is the production
# cookie, minted at the dev sign-in route (DISPATCH_DEV_SIGNIN=1) with a signing key the process
# generates for itself; HOME and the XDG directories name nothing, so no envoy.json, data directory
# or AWS profile of the caller's is read. The GitHub App is a throwaway RSA key beside a fake client
# id, as the browser harness's own server runs with (packages/dispatch/e2e/run-server.sh): it is
# what makes the delivery intake run at all, and every call it makes goes to the fake GitHub above.
# No setting and no test hook touches the check states settler: it runs on the schedule a
# deployment runs, and a test handoff answers as a deployment's does, waiting for no state.
# It serves on a socket held from the kernel's pick of its port until it serves on it
# (lib/rig.sh's start_held), handed over as descriptor 3, which start_held names in
# DISPATCH_LISTEN_FD itself. held-port.py puts the port in for {port} in its two --env values,
# DISPATCH_PORT and DISPATCH_SERVER_URL, which name no secret, since an --env is on held-port.py's
# command line; start_held sets dispatch_port once the socket is held.
agent_token=$(openssl rand -hex 24)
app_pem=$(openssl genrsa 2048 2>/dev/null) || fail "could not generate the throwaway App key"
setting_flags "${dispatch_broker_dispatch_env[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD \
  "${setting_flags[@]}" \
  --setting PATH="$PATH" \
  --setting TMPDIR="$work" \
  --setting HOME=/nonexistent \
  --setting XDG_CACHE_HOME=/nonexistent \
  --setting XDG_CONFIG_HOME=/nonexistent \
  --setting XDG_DATA_HOME=/nonexistent \
  --setting DATABASE_URL="$database_url" \
  --setting DISPATCH_AGENT_TOKEN="$agent_token" \
  --setting DISPATCH_APP_CLIENT_ID=Iv1.e2efake \
  --setting DISPATCH_APP_PEM_B64="$app_pem" \
  --setting DISPATCH_DEV_SIGNIN=1 \
  --setting DISPATCH_GITHUB_API_BASE="$github_url" \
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
note "envoy-dispatch on $dispatch_url, NATS on, delivery intake reading $nats_url"
pass

check=cases
status=0
CHECK_STATES_PUBLISH_E2E_AGENT_TOKEN=$agent_token \
  CHECK_STATES_PUBLISH_E2E_DATABASE_URL=$database_url \
  CHECK_STATES_PUBLISH_E2E_CASES=$cases \
  env "${dispatch_broker_daemon_env[@]}" \
    bun "$root/scripts/e2e/check-states-publish.ts" "$dispatch_url" "$nats_url" "$github_url" ||
  status=$?
kill -0 "$dispatch_pid" 2>/dev/null || fail "envoy-dispatch exited during the run; see $work/logs/dispatch.log"
case "$status" in
  0) ;;
  1) fail "a case, or the check of the run's envelopes, failed (above)" ;;
  *) fail "the driver stopped before its cases (status $status)" ;;
esac
run_end
