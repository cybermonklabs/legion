#!/usr/bin/env bash
# The live proof that each depends_on edge of the architecture notes reaches Dispatch's readers
# with its kind, build or runtime: the notes' parser (notes.Parse,
# packages/envoy/internal/dispatch/architecture/notes/parse.go) takes the kind each note's front
# matter writes, the importer stores it, and the architecture tree and both references reads answer
# it (packages/envoy/internal/dispatch/api/architecture_tree.go and references.go). It runs the real
# envoy-dispatch binary against a PostgreSQL the caller names, a NATS server of the run's own
# (internal/testnats/cmd/natsd), the e2e harness's fake Envoy listener
# (packages/dispatch/e2e/fake-envoy.ts) and its fake GitHub (packages/dispatch/e2e/fake-github.ts,
# which the server reads as DISPATCH_GITHUB_API_BASE), and drives it over HTTP as one person seeded
# through dev sign-in (architecture-kinds.ts beside this script).
#
# The driver seeds the fake GitHub with every .dispatch/architecture/*.md of this checkout as one
# repository, makes a project, adds that repository as the project's architecture source and syncs
# it. Its cases: the sync, after which the source holds no last_error, its commit is the fake's and
# the tree's components are the notes' ids exactly; the tree's `dependencies`, and the edges of
# GET /api/v1/references and GET /api/v2/references from each note's node with kind=depends_on,
# each the edges the note's front matter writes with the kind it writes for each, compared as whole
# sets per note, the front matter decoded by the driver with Bun's YAML parser, not the server's;
# and what a client of main reads, the tree's `depends_on` as each component's target ids, sorted,
# and each graph edge's kind, direction and other end's node.id, with dependency_kind beside them.
# Each case prints `== <case>`, what it read, and `ok <case>` or `FAIL <case>: <why>`; a failed sync
# stops the run, since every later case reads what it imported, and any FAIL exits 1. The last line
# names the source's commit, its last_error and the edges by kind, as the tree answered them and as
# the checkout's notes write them.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [DISPATCH_BIN=<envoy-dispatch>] [ARCHITECTURE_KINDS_E2E_NOTES=<directory>] \
#     bash scripts/e2e/architecture-kinds.sh
#
# DATABASE_URL is required, and the run refuses to start without it: it names a loopback PostgreSQL
# (127.0.0.1, localhost or ::1, as scripts/e2e/lib/loopback-dsn.py reads the DSN with libpq's own
# parser) whose `public` schema this run empties before the server migrates it, keeping the
# extensions that schema holds, and it leaves what the run wrote there for inspection. DISPATCH_BIN
# is optional and names a prebuilt envoy-dispatch; unset, the script builds ./cmd/dispatch with -tags testhooks from this
# checkout. ARCHITECTURE_KINDS_E2E_NOTES is optional and names a directory whose *.md files the fake
# GitHub serves in place of the checkout's notes: it must hold the checkout's file names, each note
# with the checkout's depends_on targets, and the driver still holds every edge to the kind the
# checkout's own notes write. Together the two are this change's negative control: a DISPATCH_BIN
# built from the base commit, which reads no kind, given the checkout's notes rewritten in the list
# form that commit's parser reads, takes them at the sync and fails at the edge comparison, since
# it answers no kind (scripts/e2e/docs/architecture-kinds.md, "Negative control", says how to
# make both).
#
# The ports are ARCHITECTURE_KINDS_E2E_DISPATCH_PORT (19091), ARCHITECTURE_KINDS_E2E_ENVOY_PORT
# (19093) and ARCHITECTURE_KINDS_E2E_GITHUB_PORT (19095), each refused when something already
# answers on it; NATS listens on a port the kernel picks. The work directory, under TMPDIR, holds
# the binaries and every process's log: removed when the run passes, kept and printed when it
# fails.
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
# work directory's once the build makes it.
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

# DISPATCH_BIN is this script's input, read before the sweep below drops every DISPATCH_* variable.
# ARCHITECTURE_KINDS_E2E_NOTES, its other input, is read beside it; the sweep leaves it.
dispatch_bin=${DISPATCH_BIN:-}
notes_dir=${ARCHITECTURE_KINDS_E2E_NOTES:-}
database_url=${DATABASE_URL:-}
dispatch_port=${ARCHITECTURE_KINDS_E2E_DISPATCH_PORT:-19091}
envoy_port=${ARCHITECTURE_KINDS_E2E_ENVOY_PORT:-19093}
github_port=${ARCHITECTURE_KINDS_E2E_GITHUB_PORT:-19095}

# A Legion pane exports the real listener (ENVOY_URL), the real Dispatch (DISPATCH_URL,
# DISPATCH_TOKEN_FILE) and an nkey for the real NATS; nothing this run starts inherits any of it.
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE go with them: scripts/e2e/docs/lib/loopback-dsn.md
# says why a caller of the loopback guard clears the three.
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
fake_github_pid=''
dispatch_pid=''

# cleanup stops what the run started and prints the run's last line through lib/run-verdict.sh,
# which exits with rc: the script's own status for EXIT, 128 plus the signal's number for INT and
# TERM. PASS needs rc 0 and run_end, the script's last statement, so a run that a HUP ended, whose
# EXIT trap reads 0, reads FAIL as an interrupted run does. The last line carries the facts the
# driver kept in the work directory, read before a pass removes it.
cleanup() {
  local rc=$1 facts=''
  trap - EXIT INT TERM
  set +e
  stop_pid "$dispatch_pid"
  stop_pid "$fake_github_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
  if [ -n "$work" ]; then
    [ ! -s "$work/facts" ] || facts=" ($(<"$work/facts"))"
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin" "${work:?}/nats-store"
    fi
  fi
  run_verdict "$rc" \
    "architecture kinds e2e: PASS in $((SECONDS - started))s$facts" \
    "architecture kinds e2e: FAIL at $check after $((SECONDS - started))s$facts${work:+ (logs: $work)}"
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
# require_loopback_dsn assigns db_host the host libpq reads, or its refusal line.
db_host=''
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" || fail "$db_host"
if [ -n "$dispatch_bin" ]; then
  [ -x "$dispatch_bin" ] || fail "DISPATCH_BIN=$dispatch_bin is not an executable file"
fi
if [ -n "$notes_dir" ]; then
  [ -d "$notes_dir" ] || fail "ARCHITECTURE_KINDS_E2E_NOTES=$notes_dir is not a directory"
  notes_dir=$(cd "$notes_dir" && pwd)
fi
for port in "$dispatch_port" "$envoy_port" "$github_port"; do
  if ! [[ "$port" =~ ^[1-9][0-9]{0,4}$ ]] || [ "$port" -gt 65535 ]; then
    fail "'$port' is not a port"
  fi
  port_answers "$port" && fail "something already answers on 127.0.0.1:$port"
done
[ "$(printf '%s\n' "$dispatch_port" "$envoy_port" "$github_port" | sort -u | wc -l)" -eq 3 ] ||
  fail "the Dispatch, fake Envoy and fake GitHub ports are not three different ports"
note "database host $db_host (URL not printed)"
note "notes served: ${notes_dir:-$root/.dispatch/architecture}"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/architecture-kinds.XXXXXXXX")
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
pass

begin reset-database
# Empty, migrations included: the server migrates the new schema at boot, so a base binary and this
# checkout's each start from a database of their own migrations. empty_public_schema's document
# (scripts/e2e/docs/lib/loopback-dsn.md) says what goes and why the schema's extensions stay.
empty_public_schema "$database_url" || fail "could not empty the database's public schema"
pass

begin nats
# Dispatch creates no notification stream. Wait for natsd to provision it before Dispatch starts,
# then read natsd's claimed loopback address and kernel-selected port from its listening line.
start_process nats "$work/bin/natsd" -envoy-stream -p -1 -store_dir "$work/nats-store"
await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
  grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$work/logs/nats.log"
nats_address=$(report_address "$work/logs/nats.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address; see $work/logs/nats.log"
nats_url=nats://$nats_address
note "JetStream on $nats_url"
pass

begin fake-envoy
# The server delivers mentions and reads live sessions through the listener ENVOY_URL names, and
# with it unset it calls the default address on this machine (127.0.0.1:9020), where a real
# listener may answer; this one answers in its place, as it does for verification-results.sh.
FAKE_ENVOY_PORT=$envoy_port start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$envoy_port/healthz"
note "fake Envoy listener on http://127.0.0.1:$envoy_port"
pass

begin fake-github
FAKE_GITHUB_PORT=$github_port start_process fake_github bun "$root/packages/dispatch/e2e/fake-github.ts"
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$github_port/healthz"
github_url=http://127.0.0.1:$github_port
note "fake GitHub on $github_url"
pass

begin dispatch
# The server gets this environment and nothing else. Identity is the production cookie, minted at
# the dev sign-in route (DISPATCH_DEV_SIGNIN=1) with a signing key the process generates for itself;
# HOME and the XDG directories name nothing, so no envoy.json, data directory or AWS profile of the
# caller's is read. The GitHub App is a throwaway RSA key beside a fake client id, as the browser
# harness's own server runs with (packages/dispatch/e2e/run-server.sh): the architecture import
# runs only with an App, and every call it makes goes to the fake GitHub above. The agent token is
# minted for the run because the server refuses to start without one; the driver writes as the
# person alone.
agent_token=$(openssl rand -hex 24)
app_pem=$(openssl genrsa 2048 2>/dev/null) || fail "could not generate the throwaway App key"
dispatch_url=http://127.0.0.1:$dispatch_port
# Keep setting values out of the world-readable arguments of an external env process.
start_with_settings dispatch \
  PATH="$PATH" \
  TMPDIR="$work" \
  HOME=/nonexistent \
  XDG_CACHE_HOME=/nonexistent \
  XDG_CONFIG_HOME=/nonexistent \
  XDG_DATA_HOME=/nonexistent \
  DATABASE_URL="$database_url" \
  DISPATCH_AGENT_TOKEN="$agent_token" \
  DISPATCH_APP_CLIENT_ID=Iv1.e2efake \
  DISPATCH_APP_PEM_B64="$app_pem" \
  DISPATCH_DEV_SIGNIN=1 \
  DISPATCH_GITHUB_API_BASE="$github_url" \
  DISPATCH_IDENTITY=cookie \
  DISPATCH_INSECURE_COOKIE=1 \
  DISPATCH_LISTEN_HOST=127.0.0.1 \
  DISPATCH_PORT="$dispatch_port" \
  DISPATCH_SERVER_URL="$dispatch_url" \
  DISPATCH_WEB_DIST="$work/web-dist" \
  ENVOY_URL="http://127.0.0.1:$envoy_port" \
  NATS_URLS="$nats_url" \
  -- "$dispatch_bin"
await_start dispatch "$dispatch_pid" 60 "envoy-dispatch to answer /healthz" \
  curl -fsS --max-time 2 "$dispatch_url/healthz"
# HTTP readiness alone permits a disconnected bus. Require this publisher's actual connection.
await_start dispatch "$dispatch_pid" 60 "envoy-dispatch to connect to its NATS server" \
  bun -e '
    const [url, evidence] = process.argv.slice(-2);
    const response = await fetch(url, { signal: AbortSignal.timeout(2000) });
    const health = await response.json();
    await Bun.write(evidence, JSON.stringify({ status: response.status, ok: health.ok, nats: health.nats }) + "\n");
    if (!response.ok || health.nats !== true) process.exit(1);
  ' "$dispatch_url/healthz" "$work/nats-health.json"
note "publisher health $(<"$work/nats-health.json")"
note "envoy-dispatch on $dispatch_url, publisher connected to NATS on $nats_url"
pass

check=cases
status=0
ARCHITECTURE_KINDS_E2E_FACTS=$work/facts \
  ARCHITECTURE_KINDS_E2E_NOTES=$notes_dir \
  bun "$root/scripts/e2e/architecture-kinds.ts" "$dispatch_url" "$github_url" ||
  status=$?
kill -0 "$dispatch_pid" 2>/dev/null || fail "envoy-dispatch exited during the run; see $work/logs/dispatch.log"
case "$status" in
  0) ;;
  1) fail "a case failed (above)" ;;
  *) fail "the driver stopped before its cases (status $status)" ;;
esac
run_end
