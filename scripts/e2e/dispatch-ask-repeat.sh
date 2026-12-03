#!/usr/bin/env bash
# The live proof that Dispatch refuses an agent session's ask whose question likely repeats an
# answered ask or a recorded decision (409 POSSIBLE_REPEAT, askRepeatError in
# packages/envoy/internal/dispatch/api/ask_repeats.go), and that `dispatch ask --force` creates it
# and records the matches it went past. It runs the real envoy-dispatch binary against a PostgreSQL
# the caller names, with no NATS (DISPATCH_NATS_DISABLED=1) and the e2e harness's fake Envoy
# listener (packages/dispatch/e2e/fake-envoy.ts) as its ENVOY_URL, and drives it as one person
# seeded through dev sign-in, who answers every fixture ask, and one agent session, which writes
# every new ask through this checkout's `dispatch` command run as a process
# (dispatch-ask-repeat.ts beside this script).
#
# Its cases: `repeat-same-issue`, the answered question asked again on its issue, where the
# refusal's code, its candidates and its error text alone each name the first ask with its
# dispatch:// link, its answer's first line and when it was answered, the error text names
# `dispatch ask --force`, the command exits 1 printing the same, and the issue's ask and ask.opened
# counts are unchanged; `repeat-child`, the same on a child of that issue; `repeat-project-document`,
# the same through `dispatch ask --project <KEY> --artifact <project document>`; `repeat-decision`,
# a `##` section of a decisions.md on another issue of the project, whose question is refused
# naming that section's heading; `two-matches-best-first`, a second answered ask of the same
# question, after which the refusal names both, in the order of the scores the near-copy record of
# that refusal holds; `force-records`, the refused call sent again with --force, which exits 0 and
# creates the ask, whose read (GET /api/v1/asks/{id}) and ask.opened event record the matches as
# `forced.past`; and the negative controls `fresh-question` (a question nothing matches),
# `open-ask-not-a-match` (the question of an open, unanswered ask) and `person-asks-again` (the
# person asks the repeated question on the same route), each created at once.
# Each case prints `== <case>`, what it read, and `ok <case>` or `FAIL <case>`, and any FAIL
# exits 1.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [DISPATCH_BIN=<envoy-dispatch>] \
#     [DISPATCH_ASK_REPEAT_E2E_DISPATCH_CLI=<bin/dispatch.ts>] \
#     bash scripts/e2e/dispatch-ask-repeat.sh
#
# DATABASE_URL is required, and the run refuses to start without it: it names a loopback PostgreSQL
# (127.0.0.1, localhost or ::1, as scripts/e2e/lib/loopback-dsn.py reads the DSN with libpq's own
# parser) whose `public` schema this run empties before the server migrates it, keeping the
# extensions that schema holds, and it leaves what the run wrote there for inspection.
# DISPATCH_BIN is optional and names a prebuilt envoy-dispatch: built from a commit before this
# change it is the negative control, whose first case fails with the repeat created (201); unset,
# the script builds ./cmd/dispatch from this checkout.
# DISPATCH_ASK_REPEAT_E2E_DISPATCH_CLI is optional and names the bin/dispatch.ts the driver runs in
# place of this checkout's packages/envoy-client/bin/dispatch.ts; the run refuses a value that is
# not a readable file and makes it absolute.
#
# The ports are DISPATCH_ASK_REPEAT_E2E_DISPATCH_PORT (19071) and
# DISPATCH_ASK_REPEAT_E2E_ENVOY_PORT (19073), each refused when something already answers on it.
# The work directory, under TMPDIR, holds the binary and every process's log: removed when the run
# passes, kept and printed when it fails.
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

# DISPATCH_BIN is this script's input, read before the sweep below drops every DISPATCH_* variable;
# the sweep would drop DISPATCH_ASK_REPEAT_E2E_DISPATCH_CLI and the ports too, so they are read here.
dispatch_bin=${DISPATCH_BIN:-}
dispatch_cli=${DISPATCH_ASK_REPEAT_E2E_DISPATCH_CLI:-}
database_url=${DATABASE_URL:-}
dispatch_port=${DISPATCH_ASK_REPEAT_E2E_DISPATCH_PORT:-19071}
envoy_port=${DISPATCH_ASK_REPEAT_E2E_ENVOY_PORT:-19073}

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
fake_envoy_pid=''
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
  stop_pid "$fake_envoy_pid"
  if [ -n "$work" ]; then
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin"
    fi
  fi
  run_verdict "$rc" \
    "dispatch ask repeat e2e: PASS in $((SECONDS - started))s" \
    "dispatch ask repeat e2e: FAIL at $check after $((SECONDS - started))s${work:+ (logs: $work)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "$database_url" ] ||
  fail "DATABASE_URL is required: it names a loopback PostgreSQL database this run resets (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
tools=(bun curl psql openssl python3)
[ -n "$dispatch_bin" ] || tools+=(go)
for tool in "${tools[@]}"; do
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
if [ -n "$dispatch_cli" ]; then
  if [ ! -f "$dispatch_cli" ] || [ ! -r "$dispatch_cli" ]; then
    fail "DISPATCH_ASK_REPEAT_E2E_DISPATCH_CLI=$dispatch_cli is not a readable file"
  fi
  dispatch_cli=$(cd "$(dirname "$dispatch_cli")" && pwd)/$(basename "$dispatch_cli")
fi
for port in "$dispatch_port" "$envoy_port"; do
  if ! [[ "$port" =~ ^[1-9][0-9]{0,4}$ ]] || [ "$port" -gt 65535 ]; then
    fail "'$port' is not a port"
  fi
  port_answers "$port" && fail "something already answers on 127.0.0.1:$port"
done
[ "$dispatch_port" != "$envoy_port" ] || fail "the Dispatch and fake Envoy ports are one port"
note "database host $db_host (URL not printed)"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-ask-repeat.XXXXXXXX")
evidence=$work
note "work directory $work"
mkdir -p "$work/bin" "$work/web-dist" "$work/logs"
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/envoy-dispatch
  go -C "$root/packages/envoy" build -o "$dispatch_bin" ./cmd/dispatch || fail "./cmd/dispatch did not build"
  note "built envoy-dispatch from $root/packages/envoy"
else
  note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
fi
pass

begin reset-database
# Empty, migrations included: the server migrates the new schema at boot, so a base binary and this
# checkout's each start from a database of their own migrations. empty_public_schema
# (lib/loopback-dsn.sh) says what goes and why the schema's extensions stay.
empty_public_schema "$database_url" || fail "could not empty the database's public schema"
pass

begin fake-envoy
FAKE_ENVOY_PORT=$envoy_port start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$envoy_port/healthz"
note "fake Envoy listener on http://127.0.0.1:$envoy_port"
pass

begin dispatch
# The server gets this environment and nothing else. Identity is the production cookie, minted at
# the dev sign-in route (DISPATCH_DEV_SIGNIN=1) with a signing key the process generates for itself;
# HOME and the XDG directories name nothing, so no envoy.json, data directory or AWS profile of the
# caller's is read. No case reads an event off the bus, so the server runs without NATS.
agent_token=$(openssl rand -hex 24)
dispatch_url=http://127.0.0.1:$dispatch_port
start_process dispatch env -i \
  PATH="$PATH" \
  TMPDIR="$work" \
  HOME=/nonexistent \
  XDG_CACHE_HOME=/nonexistent \
  XDG_CONFIG_HOME=/nonexistent \
  XDG_DATA_HOME=/nonexistent \
  DATABASE_URL="$database_url" \
  DISPATCH_AGENT_TOKEN="$agent_token" \
  DISPATCH_DEV_SIGNIN=1 \
  DISPATCH_IDENTITY=cookie \
  DISPATCH_INSECURE_COOKIE=1 \
  DISPATCH_LISTEN_HOST=127.0.0.1 \
  DISPATCH_NATS_DISABLED=1 \
  DISPATCH_PORT="$dispatch_port" \
  DISPATCH_SERVER_URL="$dispatch_url" \
  DISPATCH_WEB_DIST="$work/web-dist" \
  ENVOY_URL="http://127.0.0.1:$envoy_port" \
  "$dispatch_bin"
await_start dispatch "$dispatch_pid" 60 "envoy-dispatch to answer /healthz" \
  curl -fsS --max-time 2 "$dispatch_url/healthz"
note "envoy-dispatch on $dispatch_url, NATS off"
pass

check=cases
status=0
DISPATCH_ASK_REPEAT_E2E_AGENT_TOKEN=$agent_token \
  DISPATCH_ASK_REPEAT_E2E_DISPATCH_CLI=$dispatch_cli \
  bun "$root/scripts/e2e/dispatch-ask-repeat.ts" "$dispatch_url" ||
  status=$?
kill -0 "$dispatch_pid" 2>/dev/null || fail "envoy-dispatch exited during the run; see $work/logs/dispatch.log"
case "$status" in
  0) ;;
  1) fail "a case failed (above)" ;;
  *) fail "the driver stopped before its cases (status $status)" ;;
esac
run_end
