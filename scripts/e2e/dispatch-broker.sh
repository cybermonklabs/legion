#!/usr/bin/env bash
# legion: tool - the tables of every Dispatch client's writes with a token the secrets broker issued (K2, K4) or of a tool's reads through dispatch proxy (C2), and the daemon's publication of its project's controller with its broker token, against a real broker, a real Dispatch and the real clients: the reading a person takes before a deployment first sets dispatchTokenBroker
#
# The rig of dispatch://INFRA-4425's checks K2 and K4, of dispatch://INFRA-4799's C2 and of the
# controller check: every Dispatch client a Legion deployment runs, writing with a token the
# secrets broker issued, a tool's reads through `dispatch proxy`, and the daemon's publication of
# its project's controller, against a real broker, a real Dispatch and the real clients. No
# deployment sets dispatchTokenBroker yet; a person runs this before the first one does, and reads
# its tables. No CI job runs it. The driver
# (packages/daemon/internal/daemon/dispatch_broker_live_test.go, and
# dispatch_broker_controller_live_test.go beside it for the controller check, built with
# `-tags e2e`, each check a Go benchmark run once) starts the broker's own test rig on PostgreSQL,
# builds and starts the real Dispatch server from this checkout's packages/envoy on a database of
# its own behind a recording proxy, and drives the daemon's own Dispatch client, the real
# `dispatch` command (packages/envoy-client/bin/dispatch.ts under bun) and
# scripts/e2e/dispatch-broker-clients.ts, which holds the client the pi-envoy plugin builds:
#   - K2, BenchmarkTheDaemonWritesAsItselfOnlyInItsProject: under dispatch_token_broker the
#     daemon's client writes on an issue of its own project and on an issue of another, an issue
#     message on each and on the other a status and its step, rating, plan and role holder
#     records, each accepted under DPoP; one whose proof names an origin outside
#     DISPATCH_PROOF_ORIGINS is refused 401 BROKER_TOKEN_PROOF_INVALID; and `dispatch whoami` in a
#     role's environment acts for that role's person and names the project its token names.
#     Without the setting both messages carry Bearer and are accepted, and whoami runs under the
#     shared token.
#   - K4, BenchmarkARoleWritesEveryKindWithItsOwnToken: with a role's token of its project, every
#     write kind a role makes, through the dispatch command and through the plugin's client, three
#     writes of the command on another project's issue, and with the daemon's token every method
#     of the daemon's client, each answered 2xx; with a token of another project every write on
#     the first project's objects is accepted too, but the daemon script's step record, its rating
#     and its plan are refused 403 STEP_WRITER and its role holders 403 ROLE_HOLDER_FORBIDDEN,
#     since that token's session is no daemon's, and an upload into another session's
#     conversation 403 SESSION_SCOPE.
#   - the controller check, BenchmarkBrokerDaemonPublishesProjectController: under
#     dispatch_token_broker the daemon publishes its project's controller with its broker token,
#     through the real workflow boot, registration store and outbox: each mint, each registration
#     and each boot queues its publication, which the outbox sends, so a registration names the
#     controller's session, a replacement the new one and a new generation none; only the current
#     controller's role, proved with its broker token, sets P0, and a replaced or revoked one is
#     refused 403 OAUTH_SCOPE_REQUIRED; under dispatch_token_file the daemon publishes nothing.
#     With LEGION_E2E_CONTROLLER=1 it runs alone, in place of every other check, and that
#     setting wins over LEGION_E2E_PROXY=1.
#   - C2, BenchmarkTheProxyServesAToolRunWithOneTradeForEachRenewal, with LEGION_E2E_PROXY=1 and
#     alone, in place of the three above: `dispatch proxy` in a role's environment runs a Python
#     standard-library client over its unix socket for 480 s, longer than two renewal periods,
#     420 s, of a 420 s token. The client reads back a file's bytes, posts one comment twice under
#     one Idempotency-Key and makes at least 2,000 requests, each read answered 200; the role's
#     session presents exactly 3 distinct tokens, the second and the third each traded at the half
#     life of the one before, and the proxy trades at most 1 + T / (L - 300) times, the count its
#     exit line names; without DISPATCH_TOKEN_BROKER it exits 2 and runs nothing. It takes about
#     nine minutes past the rig's start.
# K2, K4 and C2 each write their tables to TMPDIR and log the file's path; the controller check
# writes none. go test's output reaches the terminal and a file under TMPDIR whose path the script
# prints first. go test -v -bench prints each check's own `--- PASS` or `--- FAIL` line
# (runRigCheck runs it as a test), and a benchmark's `--- FAIL` where its check failed or skipped,
# so a go test that fails ends the script with go test's status; one that exits 0 passes only when
# each check the mode selects printed its own `--- PASS` line, which lib/go-tests-passed.sh reads,
# since a -bench that matches no benchmark exits 0 too.
#
# Run it from a checkout on a Linux host with go, bun, psql and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/dispatch-broker.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL every database of the run is made on:
# the broker's schema (BROKER_TEST_DATABASE_URL, which this script sets to it) and Dispatch's
# database (its role must be allowed to create and drop databases, and the server must offer the
# pgvector extension, which Dispatch's migrations create). That server must be this machine's:
# lib/loopback-dsn.sh's require_loopback_dsn refuses a host that is not 127.0.0.1, localhost or
# ::1 with exit 2, before anything builds or starts. This script starts no database. It runs
# `bun install` at the checkout's root when node_modules is missing, and builds with GOCACHE when
# it is set, else a cache under TMPDIR. Nothing reaches a deployed broker, Dispatch or GitHub.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
check=prerequisites
refuse() { echo "FAIL $check: $*" >&2; exit 2; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the broker and Dispatch run on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
for tool in bun go psql python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
# lib/go-tests-passed.sh holds go_tests_passed, which reads each test's own `--- PASS` line out of
# go test's output. It needs nothing of this script's.
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# lib/loopback-dsn.sh's require_loopback_dsn says why its callers clear these three, and why the
# call comes after the tool check above.
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
# require_loopback_env assigns db_host the host libpq reads, or its own refusal line. It is given
# the variable's name alone (lib/loopback-dsn.sh's header), so a run under `bash -x` traces no DSN.
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" ||
  refuse "$db_host"
echo "PostgreSQL at $db_host (LEGION_TEST_PG_DSN, not printed); BROKER_TEST_DATABASE_URL is set to it"
if [ ! -d "$root/node_modules" ]; then
  echo "$root/node_modules is missing; running bun install at the checkout's root"
  (cd "$root" && bun install) || fail "bun install at $root failed"
fi

# The export runs with the shell's xtrace off for itself (`local -`), as lib/loopback-dsn.sh's
# readers do, so a run under `bash -x` traces no DSN here either.
export_broker_dsn() {
  local -
  set +x
  export BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
}
export_broker_dsn
# -run '^$' runs none of the package's tests, and -benchtime 1x runs each check's benchmark once:
# each run of its body is the whole check. checks names the check each benchmark runs, under the
# name runRigCheck gives it.
bench='^(BenchmarkTheDaemonWritesAsItselfOnlyInItsProject|BenchmarkARoleWritesEveryKindWithItsOwnToken|BenchmarkBrokerDaemonPublishesProjectController)$'
checks=(TheDaemonWritesAsItselfOnlyInItsProject ARoleWritesEveryKindWithItsOwnToken BrokerDaemonPublishesProjectController)
if [ "${LEGION_E2E_CONTROLLER:-}" = 1 ]; then
  bench='^BenchmarkBrokerDaemonPublishesProjectController$'
  checks=(BrokerDaemonPublishesProjectController)
elif [ "${LEGION_E2E_PROXY:-}" = 1 ]; then
  bench='^BenchmarkTheProxyServesAToolRunWithOneTradeForEachRenewal$'
  checks=(TheProxyServesAToolRunWithOneTradeForEachRenewal)
fi
log=$(mktemp "${TMPDIR:-/tmp}/dispatch-broker-go-test.XXXXXXXX")
echo "go test's output goes to $log as well"
check=tests
cd "$root/packages/daemon"
GOCACHE=${GOCACHE:-${TMPDIR:-/tmp}/go-build} GOGC=20 GOMAXPROCS=2 \
  go test -p=1 -tags e2e -count=1 -timeout 30m -v -run '^$' -bench "$bench" -benchtime 1x ./internal/daemon/ 2>&1 | tee "$log"
missing=$(go_tests_passed "$log" "${checks[@]}") ||
  fail "go test exited 0, and printed no --- PASS line for $missing: a -bench that matches no benchmark exits 0; see $log"
