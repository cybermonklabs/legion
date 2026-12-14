#!/usr/bin/env bash
# Real receiver proof and five independent source controls. Run only on a build runner:
#   LEGION_TEST_PG_DSN=... TMPDIR=<private scratch> bash scripts/e2e/issue-create-receiver.sh
# The loopback PostgreSQL role must create/drop databases; the server needs pgvector.
# BASE_BIN, DISPATCH_BIN and BROKER_BIN may name already-built binaries. Otherwise BASE_COMMIT
# selects the compatible pre-migration producer below. --baseline-only omits controls and is
# NOT the complete approved check. Credentials and keys never enter the evidence directory.
set -eu

root=$(cd "$(dirname "$0")/../.." && pwd -P)
stage=prerequisites
work=''
started=$SECONDS
baseline_only=false
case "${1:-}" in
  '') ;;
  --baseline-only) baseline_only=true; shift ;;
  *) printf 'usage: bash scripts/e2e/issue-create-receiver.sh [--baseline-only]\n' >&2; exit 2 ;;
esac
[ "$#" -eq 0 ] || exit 2
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/print-log.sh
. "$root/scripts/e2e/lib/print-log.sh"
# retry_fetch, for the dependencies and the Go modules this run fetches into caches of its own.
# shellcheck source=.github/scripts/ci-retry.sh
. "$root/.github/scripts/ci-retry.sh"
fail() { printf 'FAIL %s: %s\n' "$stage" "$*" >&2; exit 1; }
finish() {
  local status=$1
  trap - EXIT
  if [ -n "$work" ]; then rm -rf -- "$work" || status=1; fi
  run_verdict "$status" \
    "issue-create receiver: PASS in $((SECONDS - started))s (baseline-only=$baseline_only; evidence: ${evidence:-not created})" \
    "issue-create receiver: FAIL at $stage (evidence: ${evidence:-not created}); private scratch removed"
}
trap 'finish "$?"' EXIT
[ -n "${LEGION_TEST_PG_DSN:+set}" ] || fail 'LEGION_TEST_PG_DSN is required'
export TMPDIR=${TMPDIR:-${RUNNER_TEMP:-}}
[ -n "${TMPDIR:-}" ] && [[ $TMPDIR = /* ]] || fail 'TMPDIR must name an absolute private scratch directory'
TMPDIR=$(cd "$TMPDIR" && pwd -P)
case "$TMPDIR/" in "$root/"*) fail 'private scratch must be outside the checkout and shared build inputs' ;; esac
for tool in go bun git tar patch python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
host=''
require_loopback_env host LEGION_TEST_PG_DSN 'the proof creates and drops databases there' || fail "$host"
work=$(mktemp -d "$TMPDIR/issue-create-receiver-private.XXXXXXXX")
chmod 700 "$work"
evidence=${ISSUE_CREATE_EVIDENCE_DIR:-}
if [ -z "$evidence" ]; then evidence=$(mktemp -d "$TMPDIR/issue-create-receiver-evidence.XXXXXXXX"); fi
mkdir -p "$evidence" "$work/bin" "$work/tmp"
evidence=$(cd "$evidence" && pwd)
case "$evidence/" in "$work/"*) fail 'evidence must be outside private scratch' ;; esac
printf 'PostgreSQL host: %s; evidence: %s\n' "$host" "$evidence"

# No production Dispatch, broker, listener, proxy or OIDC environment reaches the driver.
mapfile -t inherited < <(compgen -e)
dispatch_bin=${DISPATCH_BIN:-}
base_bin=${BASE_BIN:-}
broker_bin=${BROKER_BIN:-}
base_commit=${BASE_COMMIT:-8d2eb38266121b187acf5710b430b5fb2e18a838}
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | BROKER_* | AGENT_SECRETS_* | PERSON_SIGNIN_* | ISSUE_CREATE_*) unset "$name" ;;
  esac
done
export GOCACHE=${GOCACHE:-$TMPDIR/go-build}
export GOMODCACHE=${GOMODCACHE:-$TMPDIR/go-mod}
export GOMAXPROCS=2
export GOFLAGS="${GOFLAGS:-} -p=1"
if [ ! -d "$root/node_modules" ]; then
  stage=dependencies
  (cd "$root" && retry_fetch "the repository's dependencies" 180 -- bun install --frozen-lockfile --ignore-scripts >&2)
fi
absolute_binary() {
  [ -f "$1" ] && [ -x "$1" ] || fail 'a binary override is not an executable file'
  printf '%s/%s\n' "$(cd "$(dirname "$1")" && pwd)" "$(basename "$1")"
}
stage=build
if [ -z "$base_bin" ]; then
  git -C "$root" cat-file -e "$base_commit^{commit}" 2>/dev/null ||
    git -C "$root" fetch --depth=1 origin "$base_commit" ||
    fail 'cannot fetch the compatible pre-migration producer'
  mkdir "$work/base"
  (set -o pipefail; git -C "$root" archive "$base_commit" | tar -x -C "$work/base") || fail 'cannot archive the pre-migration producer'
  base_bin=$work/bin/dispatch-base
  retry_fetch "the producer tree's Go modules" 180 -- go -C "$work/base/packages/envoy" mod download
  go -C "$work/base/packages/envoy" build -buildvcs=false -o "$base_bin" ./cmd/dispatch
else base_bin=$(absolute_binary "$base_bin"); fi
# GOMODCACHE is this run's own (above), so the job's module download fills none of it. The control
# tree below is a copy of this checkout, so its builds read the modules this download fetches.
retry_fetch "the checkout's Go modules" 180 -- go -C "$root/packages/envoy" mod download
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/dispatch-head
  go -C "$root/packages/envoy" build -buildvcs=false -o "$dispatch_bin" ./cmd/dispatch
else dispatch_bin=$(absolute_binary "$dispatch_bin"); fi
if [ -z "$broker_bin" ]; then
  broker_bin=$work/bin/broker
  go -C "$root/packages/envoy" build -buildvcs=false -o "$broker_bin" ./cmd/cipherd
else broker_bin=$(absolute_binary "$broker_bin"); fi
# Compile the driver once. Controls replace only the real Dispatch binary it boots.
go -C "$root/packages/envoy" test -c -tags e2e -o "$work/bin/receiver.test" ./cmd/dispatch

run_case() {
  local label=$1 binary=$2
  mkdir -p "$evidence/$label"
  (
    export_databases() {
      local -
      set +x
      export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
    }
    export_databases
    export ISSUE_CREATE_BASE_BIN="$base_bin" ISSUE_CREATE_DISPATCH_BIN="$binary" ISSUE_CREATE_BROKER_BIN="$broker_bin"
    export ISSUE_CREATE_EVIDENCE_DIR="$evidence/$label" TMPDIR="$work/tmp"
    cd "$root/packages/envoy/cmd/dispatch"
    "$work/bin/receiver.test" -test.v -test.run '^TestIssueCreateReceiverLive$' -test.timeout 12m
  ) >"$evidence/$label.log" 2>&1
}
stage=baseline
status=0
run_case baseline "$dispatch_bin" || status=$?
print_log "$evidence/baseline.log"
[ "$status" -eq 0 ] || fail "real-process baseline exited $status"
missing=$(go_tests_passed "$evidence/baseline.log" TestIssueCreateReceiverLive) || fail "$missing printed no PASS line"
if [ "$baseline_only" = true ]; then
  printf 'Baseline only: five mutation controls were not run. This is not the whole approved check.\n'
  run_end
  exit 0
fi

# The existing patch convention, on a private source copy. Reverse each patch before the next
# build; the checkout, producer, broker and compiled driver are never changed by a control.
stage=control-sources
mkdir "$work/source"
(set -o pipefail; tar -C "$root" --exclude=.git --exclude=.jj --exclude=node_modules --exclude=.codegraph -cf - . | tar -x -C "$work/source") || fail 'copy receiver build inputs'
for control in v1-only owner unknown-off no-person backfill; do
  stage="control-$control"
  fixture=$root/scripts/e2e/testdata/issue-create-receiver-$control.patch
  patch --batch --fuzz=0 -p1 -d "$work/source" <"$fixture" || fail 'control patch did not apply'
  binary=$work/bin/dispatch-$control
  go -C "$work/source/packages/envoy" build -buildvcs=false -o "$binary" ./cmd/dispatch || fail 'control did not build; no behavioral result'
  patch --batch --fuzz=0 -R -p1 -d "$work/source" <"$fixture" || fail 'control source restore failed'
  status=0
  run_case "$control" "$binary" || status=$?
  print_log "$evidence/$control.log"
  [ "$status" -ne 0 ] || fail 'the mutation passed the real-process check'
  case "$control" in
    v1-only) assertion='ASSERT on-p0-only-v2-root FAIL' ;;
    owner) assertion='ASSERT on-p0-only-v1-root FAIL' ;;
    unknown-off) assertion='ASSERT yes-refuses-before-serving: startup did not terminate within 15s' ;;
    no-person) assertion='ASSERT on-person-v1-root FAIL' ;;
    backfill) assertion='ASSERT migration-preserves-every-token-scope: before and after differ' ;;
  esac
  # Read fixed assertions, not an arbitrary nonzero exit, skip, build error or harness failure.
  grep -F -- "$assertion" "$evidence/$control.log" || fail 'mutation missed its intended assertion'
  grep -F -- 'ASSERT unrelated-public-project-read ok=true' "$evidence/$control.log" >/dev/null || fail 'unrelated passing assertion is missing'
  grep -F -- '--- FAIL: TestIssueCreateReceiverLive' "$evidence/$control.log" >/dev/null || fail 'no actual receiver test failed'
  printf 'ok control-%s: %s\n' "$control" "$assertion"
done
printf 'Control (a) is literal v1-handler-only: v2 exposes it; the actual CLI uses v1 and remains refused.\n'
run_end
