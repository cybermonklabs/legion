#!/usr/bin/env bash
# Real receiver proof and seven independent source controls. Run only on a build runner:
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
scope=''
case "${1:-}" in
  '') ;;
  --baseline-only) baseline_only=true; shift ;;
  --scope-controls|--scope-candidate) scope=${1#--scope-}; shift ;;
  *) printf 'usage: bash scripts/e2e/issue-create-receiver.sh [--baseline-only|--scope-controls|--scope-candidate]\n' >&2; exit 2 ;;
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
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"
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
  (cd "$root" && bun install --frozen-lockfile --ignore-scripts)
fi
absolute_binary() {
  [ -f "$1" ] && [ -x "$1" ] || fail 'a binary override is not an executable file'
  printf '%s/%s\n' "$(cd "$(dirname "$1")" && pwd)" "$(basename "$1")"
}
stage=build
if [ -n "$scope" ]; then
  base_bin=''
elif [ -z "$base_bin" ]; then
  # A fetch with a depth only into a shallow checkout (lib/merge-base.sh): one into a developer's
  # whole clone would make it, and every worktree that shares it, shallow.
  fetch_base_commit "$root" "$base_commit" || fail 'cannot fetch the compatible pre-migration producer'
  mkdir "$work/base"
  (set -o pipefail; git -C "$root" archive "$base_commit" | tar -x -C "$work/base") || fail 'cannot archive the pre-migration producer'
  base_bin=$work/bin/dispatch-base
  go -C "$work/base/packages/envoy" build -buildvcs=false -tags testhooks -o "$base_bin" ./cmd/dispatch
else base_bin=$(absolute_binary "$base_bin"); fi
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/dispatch-head
  go -C "$root/packages/envoy" build -buildvcs=false -tags testhooks -o "$dispatch_bin" ./cmd/dispatch
else dispatch_bin=$(absolute_binary "$dispatch_bin"); fi
if [ -z "$broker_bin" ]; then
  broker_bin=$work/bin/broker
  go -C "$root/packages/envoy" build -buildvcs=false -o "$broker_bin" ./cmd/cipherd
else broker_bin=$(absolute_binary "$broker_bin"); fi
# Compile the driver once. Controls replace only the real binary their patch mutates.
go -C "$root/packages/envoy" test -c -tags e2e,testhooks -o "$work/bin/receiver.test" ./cmd/dispatch

run_case() {
  local label=$1 binary=$2 broker=${3:-$broker_bin}
  mkdir -p "$evidence/$label"
  (
    export_databases() {
      local -
      set +x
      export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
    }
    export_databases
    export ISSUE_CREATE_BASE_BIN="$base_bin" ISSUE_CREATE_DISPATCH_BIN="$binary" ISSUE_CREATE_BROKER_BIN="$broker"
    if [ -n "$scope" ]; then export ISSUE_CREATE_SCOPE_CASE="$label"; fi
    export ISSUE_CREATE_EVIDENCE_DIR="$evidence/$label" TMPDIR="$work/tmp"
    cd "$root/packages/envoy/cmd/dispatch"
    "$work/bin/receiver.test" -test.v -test.run '^TestIssueCreateReceiverLive$' -test.timeout 12m
  ) >"$evidence/$label.log" 2>&1
}
apply_control() {
  local control=$1 fixture=$2
  patch --batch --forward --fuzz=0 -p1 -d "$work/source" <"$fixture" || fail 'control patch did not apply'
  binary=$dispatch_bin
  broker=$broker_bin
  if [[ $control = pod-name || $control = fixed-session ]]; then
    broker=$work/bin/broker-$control
    go -C "$work/source/packages/envoy" build -buildvcs=false -o "$broker" ./cmd/cipherd || fail 'control did not build; no behavioral result'
  else
    binary=$work/bin/dispatch-$control
    go -C "$work/source/packages/envoy" build -buildvcs=false -tags testhooks -o "$binary" ./cmd/dispatch || fail 'control did not build; no behavioral result'
  fi
  patch --batch --fuzz=0 -R -p1 -d "$work/source" <"$fixture" || fail 'control source restore failed'
}
copy_control_sources() {
  mkdir "$work/source"
  (set -o pipefail; tar -C "$root" --exclude=.git --exclude=.jj --exclude=node_modules --exclude=.codegraph -cf - . | tar -x -C "$work/source") || fail 'copy receiver build inputs'
}
if [ "$scope" = candidate ]; then
  stage='scope-candidate'
  status=0
  run_case candidate "$dispatch_bin" || status=$?
  print_log "$evidence/candidate.log"
  [ "$status" -eq 0 ] || fail "real-process scope candidate exited $status"
  missing=$(go_tests_passed "$evidence/candidate.log" TestIssueCreateReceiverLive) || fail "$missing printed no PASS line"
  run_end
  exit 0
fi
if [ "$scope" = controls ]; then
  stage='scope-control-sources'
  copy_control_sources
  for control in no-refusal skip-v1 v1-only other-project pod-name fixed-session; do
    stage="scope-control-$control"
    case "$control" in
      no-refusal) probes='1-v1 1-v2'; prefix=scope ;;
      skip-v1) probes='1-v1'; prefix=scope ;;
      v1-only) probes='1-v2'; prefix=receiver ;;
      other-project) probes='5-v1 5-v2'; prefix=receiver ;;
      pod-name) probes='1-v1 1-v2'; prefix=receiver ;;
      fixed-session) probes='9-fresh-v1 9-fresh-v2'; prefix=scope ;;
    esac
    apply_control "$control" "$root/scripts/e2e/testdata/issue-create-$prefix-$control.patch"
    status=0
    run_case "$control" "$binary" "$broker" || status=$?
    log=$evidence/$control.log
    print_log "$log"
    [ "$status" -ne 0 ] || fail 'control unexpectedly passed'
    grep -F -- '--- FAIL: TestIssueCreateReceiverLive' "$log" || fail 'the real receiver test did not fail'
    grep -F -- 'ASSERT unrelated-public-project-read ok=true' "$log" || fail 'the receiver did not complete its independent read'
    cause='"status":201,"made":true'
    [ "$control" != fixed-session ] || cause='"status":403,"made":false,"refused":true'
    for probe in $probes; do
      grep -F -- "ASSERT scope-create-$probe FAIL" "$log" || fail "missing scope-create-$probe failure"
      grep -F -- "ASSERT scope-create-$probe ok=false {$cause" "$log" || fail "scope-create-$probe failed for another reason"
    done
    case "$control" in
      skip-v1) grep -F -- 'ASSERT scope-create-1-v2 ok=true' "$log" || fail 'the v1-only bypass also broke v2' ;;
      v1-only) grep -F -- 'ASSERT scope-create-1-v1 ok=true' "$log" || fail 'the v2-only bypass also broke v1' ;;
      pod-name) grep -F -- 'ASSERT role-key-real-credential-scopes ok=false {"status":200,"scopes":["issue-create"]' "$log" || fail 'the issue pod did not get the account-wide grant' ;;
      fixed-session)
        grep -F -- 'ASSERT replacement-key-real-credential-scopes ok=false {"status":200,"scopes":[]' "$log" || fail 'the replacement did not lose only the scope'
        for path in v1 v2; do
          grep -F -- "ASSERT scope-create-4-$path ok=true" "$log" || fail 'the fixed-session control also broke the original session'
        done
        ;;
    esac
    printf 'SCOPE CONTROL %s: PASS (%s)\n' "$control" "$probes"
  done
  run_end
  exit 0
fi
stage=baseline
status=0
run_case baseline "$dispatch_bin" || status=$?
print_log "$evidence/baseline.log"
[ "$status" -eq 0 ] || fail "real-process baseline exited $status"
missing=$(go_tests_passed "$evidence/baseline.log" TestIssueCreateReceiverLive) || fail "$missing printed no PASS line"
if [ "$baseline_only" = true ]; then
  printf 'Baseline only: seven mutation controls were not run. This is not the whole approved check.\n'
  run_end
  exit 0
fi

stage='control-sources'
copy_control_sources
for control in v1-only owner unknown-off no-person backfill other-project pod-name; do
  stage="control-$control"
  fixture=$root/scripts/e2e/testdata/issue-create-receiver-$control.patch
  apply_control "$control" "$fixture"
  status=0
  run_case "$control" "$binary" "$broker" || status=$?
  print_log "$evidence/$control.log"
  [ "$status" -ne 0 ] || fail 'the mutation passed the real-process check'
  cause=''
  case "$control" in
    v1-only) assertion='ASSERT on-p0-only-v2-root FAIL' ;;
    owner) assertion='ASSERT on-p0-only-v1-root FAIL' ;;
    unknown-off) assertion='ASSERT yes-refuses-before-serving: startup did not terminate within 15s' ;;
    no-person) assertion='ASSERT on-person-v1-root FAIL' ;;
    backfill) assertion='ASSERT migration-preserves-every-token-scope: before and after differ' ;;
    # Require the controller's create in the other project to have succeeded, not failed otherwise.
    other-project)
      assertion='ASSERT on-controller-other-project-v1-root FAIL'
      cause='ASSERT on-controller-other-project-v1-root ok=false {"status":201'
      ;;
    # Require the broker to have granted the issue pod issue-create, besides the failed create.
    pod-name)
      assertion='ASSERT on-issue-pod-v1-root FAIL'
      cause='ASSERT issue-pod-real-credential-scopes ok=false {"status":200,"scopes":["issue-create"]'
      ;;
  esac
  # Read fixed assertions, not an arbitrary nonzero exit, skip, build error or harness failure.
  grep -F -- "$assertion" "$evidence/$control.log" || fail 'mutation missed its intended assertion'
  [ -z "$cause" ] || grep -F -- "$cause" "$evidence/$control.log" >/dev/null || fail 'mutation failed its assertion for another cause'
  grep -F -- 'ASSERT unrelated-public-project-read ok=true' "$evidence/$control.log" >/dev/null || fail 'unrelated passing assertion is missing'
  grep -F -- '--- FAIL: TestIssueCreateReceiverLive' "$evidence/$control.log" >/dev/null || fail 'no actual receiver test failed'
  printf 'ok control-%s: %s\n' "$control" "$assertion"
done
printf 'Control (a) is literal v1-handler-only: v2 exposes it; the actual CLI uses v1 and remains refused.\n'
run_end
