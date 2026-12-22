#!/usr/bin/env bash
# The rig of the client and token-renewal checks below, and of the proxy check: every
# Dispatch client a Legion deployment runs, writing with a token the secrets broker issued, and a
# tool's reads through `dispatch proxy`, against a real broker, a real Dispatch and the real
# clients. The driver
# (packages/daemon/internal/daemon/dispatch_broker_live_test.go, built with `-tags e2e`) starts the
# broker's own test rig on PostgreSQL, builds and starts the real Dispatch server from this
# checkout's packages/envoy on a database of its own behind a recording proxy, and drives the
# daemon's own Dispatch client, the real `dispatch` command (packages/envoy-client/bin/dispatch.ts
# under bun) and scripts/e2e/dispatch-broker-clients.ts, which holds the client that command
# builds and the client the pi-envoy plugin builds:
#   - K2, TestTheDaemonWritesAsItselfOnlyInItsProject: under dispatch_token_broker the daemon's
#     client writes on an issue of its own project and on an issue of another, an issue message
#     on each and on the other a status and its step, rating, plan and role holder records, each
#     accepted under DPoP; one whose proof names an origin outside DISPATCH_PROOF_ORIGINS is
#     refused 401 BROKER_TOKEN_PROOF_INVALID; and `dispatch whoami` in a role's environment acts
#     for that role's person and names the project its token names. Without the setting both
#     messages carry Bearer and are accepted, and whoami runs under the shared token.
#   - K4, TestARoleWritesEveryKindWithItsOwnToken: with a role's token of its project, every write
#     kind a role makes, through the dispatch command and through the plugin's client, three
#     writes of the command on another project's issue, and with the daemon's token every method
#     of the daemon's client, each answered 2xx; with a token of another project every write on
#     the first project's objects is accepted too, but the daemon script's step record, its rating,
#     its experiment, its commits and its plan are refused 403 STEP_WRITER and its role holders 403
#     ROLE_HOLDER_FORBIDDEN, since that token's session is no daemon's, its clear of the first
#     project's controller 403 ROLE_HOLDER_FORBIDDEN, since that token is neither that project's
#     daemon's nor a person's, and an upload into another session's conversation 403 SESSION_SCOPE.
#   - TestARoleOpensADocumentWithItsOwnToken: the document socket
#     GET /ws/doc/<room>, opened through the proxy with the Authorization and DPoP headers the
#     daemon's client puts on that upgrade, admits a broker-issued token as the API scopes it. The
#     daemon's token of its project gets 101 with X-Dispatch-Process on a document of that project,
#     and the room's answer to its token message is readonly, since a token's connection writes
#     nothing; another project's daemon token gets 101 and readonly on the same document, of a
#     public project; the shared bearer alone is refused 401 DOC_SOCKET_CREDENTIAL_REFUSED and no
#     credential 401 NO_IDENTITY, each as JSON with X-Dispatch-Process.
#   - K3, TestEveryClientRenewsAndStopsOnARefusal, with LEGION_E2E_TOKEN_RENEWAL=1 and in place of
#     the three above: the three long-lived clients write over three lifetimes of a 420 s token,
#     renewing it with no restart, and stop with the broker's refusal once their pod's token is
#     one the broker refuses for good, sending Dispatch nothing. It takes about fifteen minutes.
#   - C2, TestTheProxyServesAToolRunWithOneTradeForEachRenewal, with LEGION_E2E_PROXY=1 and alone,
#     in place of every test above, K3 included: `dispatch proxy` in a role's environment runs a
#     Python standard-library client over its unix socket for 480 s, longer than two renewal
#     periods, 420 s, of a 420 s token. The client reads back a file's bytes, posts one comment
#     twice under one Idempotency-Key and makes at least 2,000 requests, each read answered 200;
#     the role's session presents exactly 3 distinct tokens, the second and the third each traded
#     at the half life of the one before, and the proxy trades at most 1 + T / (L - 300) times,
#     the count its exit line names; without DISPATCH_TOKEN_BROKER it exits 2 and runs nothing.
#     It takes about nine minutes past the rig's start.
#   - TestBrokerDaemonPublishesProjectController: the daemon publishes its registration with
#     its broker token. Only the current controller's proven token can set P0. Replacements,
#     revocation and boot use the outbox. A daemon using dispatch_token_file publishes nothing.
#     LEGION_E2E_CONTROLLER=1 runs only this test, overriding the other selectors.
#   - The boot's conversion of an earlier release's task stops (broker_legacy_stop_live_test.go):
#     TestBrokerBootConvertsOnlyTheLegacyOwnersLatestStop converts only a current owner stop to
#     Dispatch backlog with the daemon's marked broker write, launches nothing of that issue, resumes
#     an automatic stop once at its entry and tells the controller once of a due step whose role is
#     gone; TestBrokerBootKeepsAPersonsTodoThatCameAfterAChildsStop keeps a person's later todo;
#     TestBrokerBootTellsTheOperatorOnceOfAConversionDispatchRefuses boots on past a refusal and
#     alerts once. They run no bun client. LEGION_E2E_LEGACY_STOP=1 runs only these three,
#     overriding the other selectors.
# When a test writes a table, it logs the path under TMPDIR. The script sends go test's output
# to the terminal and to a log under TMPDIR. It returns go test's failure status. On success,
# lib/go-tests-passed.sh verifies that each selected test printed its own `--- PASS` line,
# because a skip or a pattern that matches no test can also exit 0. For scripts/red-at-base.sh, it
# prints `== <test>` for each selected test before go test starts, and after go test `ok <test>`
# for each that printed its own `--- PASS` line or `FAIL <test>: <why>` for each that did not.
#
# Run it from a checkout on a Linux host with go, bun, psql and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/dispatch-broker.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL every database of the run is made on:
# the broker's schema (BROKER_TEST_DATABASE_URL, which this script sets to it) and Dispatch's
# database (its role must be allowed to create and drop databases, and the server must offer the
# pgvector extension, which Dispatch's migrations create). That server must be this machine's:
# lib/loopback-dsn.sh's require_loopback_env refuses a host that is not 127.0.0.1, localhost or
# ::1 with exit 2, before anything builds or starts. The DSN is read by name and exported with
# scoped xtrace suppression: `bash -x` prints no credentials, and no child argv holds the DSN.
# Ordinary tracing resumes after the export. This script starts no database. It runs
# `bun install --ignore-scripts` at the checkout's root when node_modules is missing, and builds
# with GOCACHE when it is set, else a cache under TMPDIR. Nothing reaches a deployed broker,
# Dispatch or GitHub.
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
# require_loopback_env assigns db_host the host libpq reads, or its own refusal line.
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" ||
  refuse "$db_host"
echo "PostgreSQL at $db_host (LEGION_TEST_PG_DSN, not printed); BROKER_TEST_DATABASE_URL is set to it"
if [ ! -d "$root/node_modules" ]; then
  echo "$root/node_modules is missing; running bun install at the checkout's root"
  (cd "$root" && bun install --ignore-scripts) || fail "bun install at $root failed"
fi

export_broker_database_url() {
  local -
  set +x
  export BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
}
export_broker_database_url
# The tests the mode selects, and go test's -run for them.
tests=(TestTheDaemonWritesAsItselfOnlyInItsProject TestARoleWritesEveryKindWithItsOwnToken TestARoleOpensADocumentWithItsOwnToken TestBrokerDaemonPublishesProjectController
  TestBrokerBootConvertsOnlyTheLegacyOwnersLatestStop TestBrokerBootKeepsAPersonsTodoThatCameAfterAChildsStop
  TestBrokerBootTellsTheOperatorOnceOfAConversionDispatchRefuses)
if [ "${LEGION_E2E_TOKEN_RENEWAL:-}" = 1 ]; then
  tests=(TestEveryClientRenewsAndStopsOnARefusal)
fi
if [ "${LEGION_E2E_PROXY:-}" = 1 ]; then
  tests=(TestTheProxyServesAToolRunWithOneTradeForEachRenewal)
fi
if [ "${LEGION_E2E_CONTROLLER:-}" = 1 ]; then
  tests=(TestBrokerDaemonPublishesProjectController)
fi
if [ "${LEGION_E2E_LEGACY_STOP:-}" = 1 ]; then
  tests=(TestBrokerBootConvertsOnlyTheLegacyOwnersLatestStop TestBrokerBootKeepsAPersonsTodoThatCameAfterAChildsStop
    TestBrokerBootTellsTheOperatorOnceOfAConversionDispatchRefuses)
fi
run="^($(IFS='|'; echo "${tests[*]}"))\$"
log=$(mktemp "${TMPDIR:-/tmp}/dispatch-broker-go-test.XXXXXXXX")
echo "go test's output goes to $log as well"
check=tests
cd "$root/packages/daemon"
printf '== %s\n' "${tests[@]}"
# go test's status, kept so that each test's result line prints before the script exits with it.
status=0
GOCACHE=${GOCACHE:-${TMPDIR:-/tmp}/go-build} GOGC=20 GOMAXPROCS=2 \
  go test -p=1 -tags e2e -count=1 -timeout 30m -v -run "$run" ./internal/daemon/ 2>&1 | tee "$log" || status=$?
for name in "${tests[@]}"; do
  if go_tests_passed "$log" "$name" >/dev/null; then
    echo "ok $name"
  else
    echo "FAIL $name: go test printed no --- PASS line for it (go test exited $status); see $log" >&2
  fi
done
[ "$status" -eq 0 ] || exit "$status"
missing=$(go_tests_passed "$log" "${tests[@]}") ||
  fail "go test exited 0, and printed no --- PASS line for $missing: a skipped test, or a -run that matches no test, exits 0; see $log"
