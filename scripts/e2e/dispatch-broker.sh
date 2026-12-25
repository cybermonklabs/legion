#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
check=prerequisites
refuse() { echo "FAIL $check: $*" >&2; exit 2; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the broker and Dispatch run on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
driver=
if [ -n "${LEGION_TEST_BUILD_BAZEL:-}" ]; then
  driver="${TEST_SRCDIR:?}/${LEGION_E2E_DRIVER:?}"
  [ -x "$driver" ] || fail "the declared broker test driver is not executable"
else
  command -v go >/dev/null || fail "go is not on PATH"
fi
for tool in bun psql python3 tmux; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" ||
  refuse "$db_host"
echo "PostgreSQL at $db_host (LEGION_TEST_PG_DSN, not printed); BROKER_TEST_DATABASE_URL is set to it"
if [ -z "$driver" ] && [ ! -d "$root/node_modules" ]; then
  echo "$root/node_modules is missing; running bun install at the checkout's root"
  (cd "$root" && bun install --ignore-scripts) || fail "bun install at $root failed"
fi

export_broker_database_url() {
  local -
  set +x
  export BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
}
export_broker_database_url
tests=(TestTheDaemonWritesAsItselfOnlyInItsProject TestARoleWritesEveryKindWithItsOwnToken TestBrokerDaemonPublishesProjectController TestATmuxArchitectPaneSetsItsTriageChildToTodoAsItsOwnSession)
if [ "${LEGION_E2E_TOKEN_RENEWAL:-}" = 1 ]; then
  tests=(TestEveryClientRenewsAndStopsOnARefusal)
fi
if [ "${LEGION_E2E_PROXY:-}" = 1 ]; then
  tests=(TestTheProxyServesAToolRunWithOneTradeForEachRenewal)
fi
if [ "${LEGION_E2E_HELD:-}" = 1 ]; then
  tests=(TestAPaneBearerProvesNoBridgeSessionToHeldReports TestHeldReportsAndTheMirrorGapReplyUnderEachCredential
    TestAnExpiredOrAnotherSessionsBrokerTokenChangesNoHoldLive TestHeldReportsChangeNoRecoveryReceiptOrGoneDeadlineDecisionLive
    TestHeldReportsRollOutBehindDispatch)
fi
if [ "${LEGION_E2E_CONTROLLER:-}" = 1 ]; then
  tests=(TestBrokerDaemonPublishesProjectController)
fi
if [ -n "$driver" ]; then
  [ "$#" -eq 1 ] || fail "the Bazel target must name one broker test"
  for name in "${tests[@]}"; do
    if [ "$name" = "$1" ]; then
      tests=("$name")
      break
    fi
  done
  [ "${#tests[@]}" -eq 1 ] && [ "${tests[0]}" = "$1" ] || fail "no broker test is named $1"
elif [ "$#" -ne 0 ]; then
  fail "unexpected argument $1"
fi
if [ "${tests[*]}" != "${tests[*]#*TestHeldReportsRollOutBehindDispatch}" ] &&
  { [ -z "${LEGION_E2E_HELD_BASE_DISPATCH:-}" ] || [ -z "${LEGION_E2E_HELD_BASE_LEGION:-}" ]; }; then
  check='merge base'
  for tool in git tar; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  # shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh disable=SC1091
  . "$root/scripts/e2e/lib/merge-base.sh"
  base_work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-broker-base.XXXXXXXX")
  trap 'rm -rf -- "$base_work"' EXIT
  head=$(git -C "$root" rev-parse HEAD) || fail "could not read HEAD"
  base_sha=${BASE_COMMIT:-}
  if [ -z "$base_sha" ]; then
    base_sha=$(merge_base_with_main "$root" "$head" "$base_work") || fail "git could not read the merge base of main and $head from origin"
  fi
  fetch_base_commit "$root" "$base_sha" || fail "could not fetch $base_sha from origin"
  echo "main's builds come from $base_sha"
  mkdir -p "$base_work/tree"
  git -C "$root" archive "$base_sha" | tar -x -C "$base_work/tree" || fail "could not take the tree of $base_sha"
  if [ -z "${LEGION_E2E_HELD_BASE_DISPATCH:-}" ]; then
    go -C "$base_work/tree/packages/envoy" build -o "$base_work/envoy-dispatch" ./cmd/dispatch || fail "the base commit's ./cmd/dispatch did not build"
    export LEGION_E2E_HELD_BASE_DISPATCH=$base_work/envoy-dispatch
  fi
  if [ -z "${LEGION_E2E_HELD_BASE_LEGION:-}" ]; then
    go -C "$base_work/tree/packages/daemon" build -o "$base_work/legion" ./cmd/legion || fail "the base commit's ./cmd/legion did not build"
    export LEGION_E2E_HELD_BASE_LEGION=$base_work/legion
  fi
fi
run="^($(IFS='|'; echo "${tests[*]}"))\$"
log=$(mktemp "${TMPDIR:-/tmp}/dispatch-broker-go-test.XXXXXXXX")
echo "go test's output goes to $log as well"
check=tests
printf '== %s\n' "${tests[@]}"
status=0
if [ -n "$driver" ]; then
  cd "$root/packages/daemon/internal/daemon"
  "$driver" -test.count=1 -test.v -test.run "$run" 2>&1 | tee "$log" || status=$?
else
  cd "$root/packages/daemon"
  GOCACHE=${GOCACHE:-${TMPDIR:-/tmp}/go-build} GOGC=20 GOMAXPROCS=2 \
    go test -p=1 -tags e2e -count=1 -timeout 30m -v -run "$run" ./internal/daemon/ 2>&1 | tee "$log" || status=$?
fi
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
