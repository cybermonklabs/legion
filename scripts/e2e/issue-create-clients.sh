#!/usr/bin/env bash
# Real-process/browser c-issue-create-clients and eight independent source controls.
# Build runner only: LEGION_TEST_PG_DSN=... TMPDIR=<private scratch> bash scripts/e2e/issue-create-clients.sh
# Needs Go, Bun, Git, tar, patch, curl, openssl, Python 3, libpq, Chromium's OS libraries,
# and loopback PostgreSQL with pgvector, with a login that creates and drops databases.
# The previous packaged CLI is pinned and integrity-checked, not rebuilt from checkout sources.
# Each real-process case keeps the receiver proof's 12m bound. The 45m outer limit allows
# twice one complete off-pod run's 1350s (1323s in timed stages), not a hosted-runner percentile.
# BASE_BIN, DISPATCH_BIN, BROKER_BIN, WEB_DIST, CHROMIUM and RELEASED_CLI_TGZ may supply inputs.
# --baseline-only is a measurement aid, never the complete approved check.
set -eu
umask 077
root=$(cd "$(dirname "$0")/../.." && pwd -P) || exit 1
stage=prerequisites
work=''
browser_tmp=''
started=$SECONDS
baseline_only=false
case "${1:-}" in
  '') ;;
  --baseline-only) baseline_only=true; shift ;;
  *) printf 'usage: bash scripts/e2e/issue-create-clients.sh [--baseline-only]\n' >&2; exit 2 ;;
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
# retry_fetch, for the released CLI's registry download.
# shellcheck source=.github/scripts/ci-retry.sh
. "$root/.github/scripts/ci-retry.sh"
fail() { printf 'FAIL %s: %s\n' "$stage" "$*" >&2; exit 1; }
finish() {
  local status=$1
  trap - EXIT
  if [ -n "$browser_tmp" ]; then rm -rf -- "$browser_tmp" || status=1; fi
  if [ -n "$work" ]; then rm -rf -- "$work" || status=1; fi
  run_verdict "$status" \
    "issue-create clients: PASS in $((SECONDS - started))s (baseline-only=$baseline_only; evidence: ${evidence:-not created})" \
    "issue-create clients: FAIL at $stage (evidence: ${evidence:-not created}); private scratch removed"
}
trap 'finish "$?"' EXIT
[ -n "${LEGION_TEST_PG_DSN:+set}" ] || fail 'LEGION_TEST_PG_DSN is required'
export TMPDIR=${TMPDIR:-${RUNNER_TEMP:-}}
[ -n "${TMPDIR:-}" ] && [[ $TMPDIR = /* ]] || fail 'TMPDIR must name an absolute scratch directory'
TMPDIR=$(cd "$TMPDIR" && pwd -P) || fail 'cannot open TMPDIR'
case "$TMPDIR/" in "$root/"*) fail 'private scratch must be outside checkout and build inputs' ;; esac
for tool in go bun git tar patch curl openssl python3 sha256sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
host=''
require_loopback_env host LEGION_TEST_PG_DSN 'the proof creates and drops databases there' || fail "$host"
# Chromium's singleton socket needs a short path, outside the nested driver scratch.
browser_tmp=$(mktemp -d "$TMPDIR/b.XXXXXXXX") || fail 'create private browser scratch'
chmod 700 "$browser_tmp" || fail 'protect private browser scratch'
work=$(mktemp -d "$TMPDIR/issue-create-clients-private.XXXXXXXX") || fail 'create private scratch'
chmod 700 "$work" || fail 'protect private scratch'
evidence=${ISSUE_CREATE_CLIENTS_EVIDENCE_DIR:-}
if [ -z "$evidence" ]; then evidence=$(mktemp -d "$TMPDIR/issue-create-clients-evidence.XXXXXXXX") || fail 'create evidence directory'; fi
mkdir -p "$evidence" "$work/bin" "$work/tmp" "$work/release" || fail 'create proof directories'
evidence=$(cd "$evidence" && pwd -P) || fail 'open evidence directory'
case "$evidence/" in "$work/"* | "$browser_tmp/"*) fail 'evidence must stay outside private scratch' ;; esac
case "$browser_tmp/" in "$evidence/"*) fail 'browser scratch must stay outside evidence' ;; esac
# Inputs are paths or public source identities. No credential is put in argv or a public file.
dispatch_bin=${DISPATCH_BIN:-}
base_bin=${BASE_BIN:-}
broker_bin=${BROKER_BIN:-}
web_dist=${WEB_DIST:-}
chromium=${CHROMIUM:-}
released_cli_tgz=${RELEASED_CLI_TGZ:-}
base_commit=${BASE_COMMIT:-8d2eb38266121b187acf5710b430b5fb2e18a838}
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in DISPATCH_* | ENVOY_* | NATS_* | BROKER_* | AGENT_SECRETS_* | PERSON_SIGNIN_* | ISSUE_CREATE_*) unset "$name" ;; esac
done
export GOCACHE=${GOCACHE:-$TMPDIR/go-build}
export GOMODCACHE=${GOMODCACHE:-$TMPDIR/go-mod}
export BUN_INSTALL_CACHE_DIR=${BUN_INSTALL_CACHE_DIR:-$TMPDIR/bun-cache}
export PLAYWRIGHT_BROWSERS_PATH=${PLAYWRIGHT_BROWSERS_PATH:-$TMPDIR/ms-playwright}
export GOMAXPROCS=2
export GOFLAGS="${GOFLAGS:-} -p=1"
printf 'PostgreSQL host: %s; evidence: %s\n' "$host" "$evidence"
printf 'stage\tseconds\tstatus\n' >"$evidence/timings.tsv" || fail 'write timing header'
timed() {
  local label=$1 began=$SECONDS status=0
  shift
  "$@" || status=$?
  printf '%s\t%s\t%s\n' "$label" "$((SECONDS - began))" "$status" >>"$evidence/timings.tsv" || return 1
  return "$status"
}
absolute_binary() {
  [ -f "$1" ] && [ -x "$1" ] || fail 'binary override is not an executable file'
  printf '%s/%s\n' "$(cd "$(dirname "$1")" && pwd -P)" "$(basename "$1")"
}
stage=released-cli
released_cli_version=21.115.0
archive=$work/release/pi-envoy-$released_cli_version.tgz
if [ -n "$released_cli_tgz" ]; then
  cp -- "$released_cli_tgz" "$archive" || fail 'copy supplied released CLI archive'
else
  retry_fetch "@sjawhar/pi-envoy $released_cli_version" 120 -- \
    curl -fsSL --max-time 120 -o "$archive" "https://registry.npmjs.org/@sjawhar/pi-envoy/-/pi-envoy-$released_cli_version.tgz" ||
    fail 'download pinned released CLI'
fi
integrity=$(openssl dgst -sha512 -binary "$archive" | openssl base64 -A)
[ "$integrity" = 'iDbSXee8QG900/jx+Y40aPp9HnapRW9UbBJ4ueBUjZpjpg11muy//PwT1BmcLP8BjW2R7gMcjWP7cnhaxTa+ng==' ] || fail 'released CLI integrity mismatch; archive not extracted'
tar -xzf "$archive" -C "$work/release" || fail 'extract verified released CLI'
old_cli=$work/release/package/bin/dispatch
[ -x "$old_cli" ] && [ -f "$work/release/package/dist/dispatch.js" ] || fail 'released CLI package lacks its executable or bundle'
bun -e 'const p=await Bun.file(process.argv[1]).json(); if(p.name!=="@sjawhar/pi-envoy"||p.version!==process.argv[2])process.exit(1)' "$work/release/package/package.json" "$released_cli_version" || fail 'wrong released package name/version'
stage=dependencies
if [ ! -d "$root/node_modules" ]; then
  (cd "$root" && timed dependencies retry_fetch "the repository's dependencies" 180 -- bun install --frozen-lockfile --ignore-scripts >&2) || fail 'install repository dependencies'
fi
if [ -z "$chromium" ]; then
  chromium=$(cd "$root/packages/dispatch" && bun -e 'const { chromium } = await import("@playwright/test"); console.log(chromium.executablePath())') || chromium=''
  if [ -z "$chromium" ] || [ ! -x "$chromium" ]; then
    (cd "$root/packages/dispatch" && timed chromium-install retry_fetch "Playwright's Chromium" 300 -- bunx playwright install chromium >&2) || fail 'install pinned Playwright Chromium'
    chromium=$(cd "$root/packages/dispatch" && bun -e 'const { chromium } = await import("@playwright/test"); console.log(chromium.executablePath())') || fail 'resolve Playwright Chromium'
  fi
fi
chromium=$(absolute_binary "$chromium") || fail 'resolve Chromium executable'
stage=build
if [ -z "$base_bin" ]; then
  git -C "$root" cat-file -e "$base_commit^{commit}" 2>/dev/null ||
    git -C "$root" fetch --depth=1 origin "$base_commit" || fail 'fetch compatible pre-migration producer'
  mkdir "$work/base" || fail 'create producer tree'
  (set -o pipefail; git -C "$root" archive "$base_commit" | tar -x -C "$work/base") || fail 'archive producer'
  base_bin=$work/bin/dispatch-base
  timed producer-modules retry_fetch "the producer tree's Go modules" 180 -- go -C "$work/base/packages/envoy" mod download ||
    fail "download the producer tree's Go modules"
  timed build-producer go -C "$work/base/packages/envoy" build -buildvcs=false -o "$base_bin" ./cmd/dispatch || fail 'build producer'
else base_bin=$(absolute_binary "$base_bin") || fail 'resolve producer'; fi
# GOMODCACHE is this run's own (above), so the job's module download fills none of it. The control
# tree below is a copy of this checkout, so its builds read the modules this download fetches.
timed head-modules retry_fetch "the checkout's Go modules" 180 -- go -C "$root/packages/envoy" mod download ||
  fail "download the checkout's Go modules"
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/dispatch-head
  timed build-dispatch go -C "$root/packages/envoy" build -buildvcs=false -o "$dispatch_bin" ./cmd/dispatch || fail 'build Dispatch'
else dispatch_bin=$(absolute_binary "$dispatch_bin") || fail 'resolve Dispatch'; fi
if [ -z "$broker_bin" ]; then
  broker_bin=$work/bin/broker
  timed build-broker go -C "$root/packages/envoy" build -buildvcs=false -o "$broker_bin" ./cmd/cipherd || fail 'build broker'
else broker_bin=$(absolute_binary "$broker_bin") || fail 'resolve broker'; fi
head_commit=$(git -C "$root" rev-parse HEAD) || fail 'read checkout commit'
if [ -z "$web_dist" ]; then
  (cd "$root/packages/dispatch" && DISPATCH_BUILD="$head_commit" timed build-dashboard bun run build:web) || fail 'build actual dashboard'
  web_dist=$root/packages/dispatch/web/dist
fi
web_dist=$(cd "$web_dist" && pwd -P) || fail 'resolve actual dashboard directory'
[ -f "$web_dist/index.html" ] || fail 'dashboard has no index.html'
timed build-driver go -C "$root/packages/envoy" test -c -tags e2e -o "$work/bin/clients.test" ./cmd/dispatch || fail 'compile real-process driver'
# Public provenance contains only versions, source/binary hashes and tool versions.
{
  printf 'candidate_checkout_commit=%s\nproducer_requested_commit=%s\n' "$head_commit" "$base_commit"
  printf 'candidate_and_broker_release=unreleased-source-builds\n'
  printf 'released_package=@sjawhar/pi-envoy\nreleased_version=%s\n' "$released_cli_version"
  printf 'released_url=https://registry.npmjs.org/@sjawhar/pi-envoy/-/pi-envoy-%s.tgz\n' "$released_cli_version"
  printf 'released_integrity=sha512-%s\n' "$integrity"
  go version
  bun --version
  git --version
  "$chromium" --version
  sha256sum "$archive" "$old_cli" "$work/release/package/dist/dispatch.js" "$base_bin" "$dispatch_bin" "$broker_bin" "$work/bin/clients.test" "$web_dist/index.html"
  go version -m "$base_bin"
  go version -m "$dispatch_bin"
  go version -m "$broker_bin"
  (set -o pipefail; git -C "$root" diff --binary HEAD | sha256sum)
} >"$evidence/versions-and-hashes.txt" || fail 'record actual provenance'
run_case() {
  local label=$1 binary=$2 broker=$3 web=$4 cli_root=$5
  mkdir -p "$evidence/$label" || return 1
  (
    export_databases() {
      local -
      set +x
      export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
    }
    export_databases
    export ISSUE_CREATE_BASE_BIN="$base_bin" ISSUE_CREATE_DISPATCH_BIN="$binary" ISSUE_CREATE_BROKER_BIN="$broker"
    export ISSUE_CREATE_WEB_DIST="$web" ISSUE_CREATE_CLI_ROOT="$cli_root" ISSUE_CREATE_OLD_CLI="$old_cli" ISSUE_CREATE_CHROMIUM="$chromium"
    export ISSUE_CREATE_BROWSER_TMPDIR="$browser_tmp"
    export ISSUE_CREATE_CLIENTS_EVIDENCE_DIR="$evidence/$label" TMPDIR="$work/tmp"
    cd "$root/packages/envoy/cmd/dispatch" || exit 1
    "$work/bin/clients.test" -test.v -test.run '^TestIssueCreateClientsLive$' -test.timeout 12m
  ) >"$evidence/$label.log" 2>&1
}
stage=baseline
status=0
timed baseline run_case baseline "$dispatch_bin" "$broker_bin" "$web_dist" "$root" || status=$?
print_log "$evidence/baseline.log"
[ "$status" -eq 0 ] || fail "real-process/browser baseline exited $status"
missing=$(go_tests_passed "$evidence/baseline.log" TestIssueCreateClientsLive) || fail "no actual PASS for $missing"
if [ "$baseline_only" = true ]; then
  printf 'Baseline only: eight mutation families were not run. This is not c-issue-create-clients.\n'
  run_end
  exit 0
fi
stage=control-sources
mkdir "$work/source" || fail 'create private control source tree'
# Same private-copy convention as issue-create-receiver.sh. No mutation edits the checkout.
(set -o pipefail; tar -C "$root" --exclude=.git --exclude=.jj --exclude=node_modules --exclude=.codegraph --exclude=e2e-evidence --exclude=dist -cf - . | tar -x -C "$work/source") || fail 'copy control build inputs'
(cd "$work/source" && timed control-dependencies retry_fetch "the control tree's dependencies" 180 -- bun install --frozen-lockfile --ignore-scripts >&2) || fail 'install private control dependencies'
(cd "$work/source" && timed control-gen-api bun packages/contracts/scripts/gen-api.ts) || fail 'generate private control API types'
for control in signin-scopes old-constraint edit-drops read-beside p0 mint-authority read-only settings-drops; do
  stage="control-$control"
  fixture=$root/scripts/e2e/testdata/issue-create-clients-$control.patch
  patch --batch --fuzz=0 -p1 -d "$work/source" <"$fixture" || fail 'apply independent control'
  binary=$dispatch_bin
  broker=$broker_bin
  web=$web_dist
  cli_root=$root
  case "$control" in
    signin-scopes)
      (cd "$work/source/packages/contracts" && timed "$control-generate" bun run gen:go) || fail 'generate mutated scope contract'
      (cd "$work/source/packages/contracts" && timed "$control-contracts-types" bunx tsc --noEmit) || fail 'mutant contracts did not typecheck'
      (cd "$work/source/packages/cipher-client" && timed "$control-cipher-types" bunx tsc --noEmit) || fail 'mutant cipher-client did not typecheck'
      broker=$work/bin/broker-$control
      timed "$control-broker" go -C "$work/source/packages/envoy" build -buildvcs=false -o "$broker" ./cmd/cipherd || fail 'mutant broker did not compile'
      cli_root=$work/source
      ;;
  esac
  case "$control" in
    signin-scopes | settings-drops)
      # A type failure is setup failure, never a behavioral control result.
      (cd "$work/source/packages/dispatch" && timed "$control-types" bunx tsc -b web/tsconfig.app.json --force) || fail 'mutant dashboard did not typecheck'
      (cd "$work/source/packages/dispatch" && DISPATCH_BUILD="$head_commit-$control" timed "$control-dashboard" bun run build:web) || fail 'mutant dashboard did not build'
      web=$work/source/packages/dispatch/web/dist
      ;;
  esac
  if [ "$control" != settings-drops ]; then
    binary=$work/bin/dispatch-$control
    timed "$control-dispatch" go -C "$work/source/packages/envoy" build -buildvcs=false -o "$binary" ./cmd/dispatch || fail 'mutant Dispatch did not compile'
  fi
  status=0
  timed "$control-live" run_case "$control" "$binary" "$broker" "$web" "$cli_root" || status=$?
  patch --batch --fuzz=0 -R -p1 -d "$work/source" <"$fixture" || fail 'restore control source'
  if [ "$control" = signin-scopes ]; then
    (cd "$work/source/packages/contracts" && bun run gen:go) || fail 'restore generated scope contract'
  fi
  print_log "$evidence/$control.log"
  [ "$status" -ne 0 ] || fail 'mutation passed the real-process/browser proof'
  case "$control" in
    signin-scopes) assertions=('cli-consent-grants-exactly-issue-create') ;;
    old-constraint) assertions=('api-v1-mint-issue-create-only' 'api-v2-mint-issue-create-only') ;;
    edit-drops) assertions=('api-v1-restore-stored' 'api-v2-restore-stored' 'api-v1-restored-v1-creates-once' 'api-v1-restored-v2-creates-once' 'api-v2-restored-v1-creates-once' 'api-v2-restored-v2-creates-once') ;;
    read-beside) assertions=('api-v1-read-plus-issue-create-refuses' 'api-v2-read-plus-issue-create-refuses') ;;
    p0) assertions=('issue-create-only-v1-p0-refuses' 'issue-create-only-v2-p0-refuses') ;;
    mint-authority) assertions=('issue-create-only-v1-mint-refuses' 'issue-create-only-v2-mint-refuses') ;;
    read-only) assertions=('read-plus-person-v1-write-refuses' 'read-plus-person-v2-write-refuses') ;;
    settings-drops) assertions=('settings-tick-person-real-patch' 'settings-tick-person-stored' 'settings-untick-person-real-patch' 'settings-untick-person-stored' 'settings-final-v1-creates-once' 'settings-final-v2-creates-once') ;;
  esac
  for assertion in "${assertions[@]}"; do
    grep -F -- "ASSERT $assertion FAIL" "$evidence/$control.log" || fail 'mutation missed its intended live assertion'
  done
  grep -F -- 'ASSERT browser-real-oidc-cookie-context ok=true' "$evidence/$control.log" >/dev/null || fail 'mutation lost real browser authentication'
  grep -F -- 'ASSERT clients-unrelated-public-project-read ok=true' "$evidence/$control.log" >/dev/null || fail 'unrelated live read is missing'
  grep -F -- '--- FAIL: TestIssueCreateClientsLive' "$evidence/$control.log" >/dev/null || fail 'no actual test failed'
  printf 'ok control-%s: intended live assertion failed\n' "$control"
done
run_end
