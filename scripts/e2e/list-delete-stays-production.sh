#!/usr/bin/env bash
# The production driver of the list-delete checks c-ordered, c-selection and c-server-write. It
# builds Dispatch's server and web app at the commit --commit names, then runs the list-delete
# rows of the checkout it runs from against them: once on one Dispatch process, once on two behind
# the browser harness's round-robin proxy. The harness starts each run's PostgreSQL and drops it
# at the run's end. An after-merge check runs it from a checkout of the commit production serves,
# with that commit as --commit, so the deployed code is tested on resources of the run's own: the
# run sends no request to production and writes nothing there.
#
#   bash scripts/e2e/list-delete-stays-production.sh --commit <commit> --out <dir>
#
# Run it from inside the checkout: the checkout's HEAD gives the driver and the rows. --commit
# names the commit whose server and web app the run builds, as any revision the checkout holds
# (HEAD, or a commit fetched with `git fetch --depth 1 origin <sha>`). --out names an absent or
# empty directory, which keeps the run's evidence whatever the run did.
#
# Needs: a user other than root, in a container of the CI browser image
# (.github/docker/browser.Dockerfile) or on a host laid out as it is, with go (the version
# packages/envoy/go.mod names) and bun (the version .bun-version pins) added to PATH: PostgreSQL 18
# server programs with pgvector and pg_textsearch, whose postgresql.conf.sample holds
# shared_preload_libraries = 'pg_textsearch', in DISPATCH_E2E_PG_BIN or else in the directory
# `pg_config --bindir` prints; Playwright's Chromium, already downloaded (PLAYWRIGHT_BROWSERS_PATH);
# git, tar, node, jq, cmp, sha256sum, openssl, python3 and psql on PATH; the network to the npm
# registry and the Go module proxy; a short TMPDIR, since the harness puts each PostgreSQL's socket
# under it; and the commit --commit names in the checkout. It runs in a builds-linux Job, and in no CI job.
#
# Before it checks anything else, the run compares the running file's bytes with HEAD's
# scripts/e2e/list-delete-stays-production.sh, and keeps the SHA-256 of both: a copy that differs
# by a byte or more exits 3 and builds nothing. It then refuses, with exit 2, a root user, a missing
# tool, a PostgreSQL other than the one above, a checkout whose tracked files differ from HEAD, and
# a --commit the checkout does not hold.
#
# It builds from `git archive` of --commit, after it checks that the archive carries that commit's
# id, with the steps of the commit's image build (packages/envoy/docker/Dockerfile): bun install
# --frozen-lockfile --ignore-scripts, the contracts' gen:go, build:web, and go build of
# ./cmd/dispatch stamped with -X main.buildCommit=<commit>. It installs the checkout (bun install,
# build:contracts), puts the built web app where the harness serves it from
# (packages/dispatch/web/dist, overwritten), and names the built server to the harness as
# DISPATCH_E2E_SERVER_BIN. It then runs Playwright in Chromium with one worker and no retry:
# e2e/list-delete-stays.e2e.ts, then e2e/list-delete-stays.multiprocess.e2e.ts with
# DISPATCH_E2E_PROCESSES=2, whatever the first run did. A run passes when Playwright exits 0 and its
# JSON report counts at least one row and none unexpected, flaky or skipped.
#
# --out holds driver.sha256, provenance.txt, build.log, checkout.log and summary.txt, and for each
# run (one-process, two-processes) playwright.log (the run's output, the servers' logs among it),
# report.json and test-results/ (each row's attachments and a failed row's trace). It exits 0 when
# both runs pass, 1 when the build or a run failed, and 2 or 3 as above.
# scripts/e2e/docs/list-delete-stays-production.md gives the controls and what each shows.
set -euo pipefail

started=$SECONDS
label='list delete stays production e2e'
usage='bash scripts/e2e/list-delete-stays-production.sh --commit <commit> --out <dir>'
driver_path=scripts/e2e/list-delete-stays-production.sh

refuse() {
  echo "FAIL prerequisites: $*" >&2
  exit 2
}
note() { echo "list-delete-stays-production: $*"; }

self=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/$(basename "${BASH_SOURCE[0]}")
# The checkout is the current directory's, not the running file's: a copy run from elsewhere is
# then judged against the checkout it would run, rather than failing for want of a tree.
root=$(git rev-parse --show-toplevel 2>/dev/null) ||
  refuse "run it from inside a checkout of this repository: the current directory is in no git work tree"

# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

commit=''
out=''
while [ $# -gt 0 ]; do
  case "$1" in
    --commit | --out)
      [ $# -ge 2 ] || refuse "$1 takes a value: $usage"
      if [ "$1" = --commit ]; then commit=$2; else out=$2; fi
      shift 2
      ;;
    --commit=*)
      commit=${1#*=}
      shift
      ;;
    --out=*)
      out=${1#*=}
      shift
      ;;
    *) refuse "unknown argument '$1': $usage" ;;
  esac
done
[ -n "$commit" ] || refuse "--commit is required: it names the commit whose server and web app the run builds and tests: $usage"
[ -n "$out" ] || refuse "--out is required: it names the absent or empty directory that keeps the run's evidence: $usage"
mkdir -p -- "$out" || refuse "cannot make $out"
out=$(cd -- "$out" && pwd -P)
[ -z "$(ls -A -- "$out")" ] || refuse "$out holds files: give an absent or empty directory, so its evidence is this run's alone"

rows_sha=$(git -C "$root" rev-parse --verify -q 'HEAD^{commit}') || refuse "the checkout $root has no HEAD commit"
sha256sum -- "$self" >"$out/driver.sha256"
running_sha256=$(cut -d' ' -f1 "$out/driver.sha256")
if committed_sha256=$(git -C "$root" cat-file blob "$rows_sha:$driver_path" 2>/dev/null | sha256sum); then
  committed_sha256=${committed_sha256%% *}
else
  committed_sha256="none: HEAD holds no $driver_path"
fi
{
  echo "rows and driver: HEAD $rows_sha of $root"
  echo "running driver: $self, sha256 $running_sha256"
  echo "HEAD's $driver_path: sha256 $committed_sha256"
} >"$out/provenance.txt"
if ! git -C "$root" cat-file blob "$rows_sha:$driver_path" 2>/dev/null | cmp -s - "$self"; then
  echo "the running driver's bytes differ from HEAD's: this run is no evidence" >>"$out/provenance.txt"
  echo "FAIL driver-bytes: $self (sha256 $running_sha256) is not HEAD $rows_sha's $driver_path (sha256 $committed_sha256), so this run is no evidence" >&2
  exit 3
fi
echo "the running driver's bytes are HEAD's" >>"$out/provenance.txt"
note "the running driver is HEAD $rows_sha's $driver_path, sha256 $running_sha256"

[ "$(id -u)" -ne 0 ] || refuse "run it as a user other than root: initdb, which the browser harness runs, refuses root"
for tool in git tar go bun node jq cmp sha256sum openssl python3 psql; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done

pg_bin=${DISPATCH_E2E_PG_BIN:-$(pg_config --bindir 2>/dev/null || true)}
[ -n "$pg_bin" ] || refuse "DISPATCH_E2E_PG_BIN is unset and no pg_config is on PATH: name PostgreSQL 18's server programs"
for tool in initdb pg_ctl pg_config; do
  [ -x "$pg_bin/$tool" ] || refuse "$pg_bin/$tool is missing: DISPATCH_E2E_PG_BIN must name PostgreSQL 18's server programs"
done
[[ "$("$pg_bin/initdb" --version)" =~ \(PostgreSQL\)\ 18([^0-9]|$) ]] ||
  refuse "$pg_bin/initdb is not PostgreSQL 18's: $("$pg_bin/initdb" --version)"
pg_share=$("$pg_bin/pg_config" --sharedir)
for extension in vector pg_textsearch; do
  [ -f "$pg_share/extension/$extension.control" ] || refuse "$pg_share/extension holds no $extension extension"
done
# The harness's initdb copies this sample into each cluster, and Dispatch's migrations fail on a
# server that does not preload pg_textsearch (packages/dispatch/e2e/harness-postgres.ts, the
# comment over `settings`): refused here rather than after the builds.
grep -Eq "^[[:space:]]*shared_preload_libraries[[:space:]]*=.*pg_textsearch" "$pg_share/postgresql.conf.sample" ||
  refuse "$pg_share/postgresql.conf.sample holds no shared_preload_libraries line that preloads pg_textsearch"

[ -z "$(git -C "$root" status --porcelain --untracked-files=no)" ] ||
  refuse "the checkout's tracked files differ from HEAD $rows_sha, so the rows would not be HEAD's"
code_sha=$(git -C "$root" rev-parse --verify -q "$commit^{commit}") ||
  refuse "--commit '$commit' names no commit this checkout holds: fetch it first (git fetch --depth 1 origin <sha>)"
{
  echo "server and web app: commit $code_sha (--commit $commit)"
  if [ "$code_sha" = "$rows_sha" ]; then
    echo "the code is HEAD's: the rows test the commit they come from"
  else
    echo "the code is not HEAD's: HEAD's rows test commit $code_sha"
  fi
  echo "PostgreSQL: $("$pg_bin/initdb" --version) in $pg_bin"
} >>"$out/provenance.txt"
note "building $code_sha; the rows are HEAD $rows_sha's"

# Nothing the run starts inherits the caller's Dispatch, listener or bus. PLAYWRIGHT_BASE_URL would
# point the rows at a deployed server, and DATABASE_URL at a database the harness did not start.
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE go with them, as scripts/e2e/lib/loopback-dsn.sh says.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | PLAYWRIGHT_BASE_URL | DATABASE_URL | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

check=build
work=''
cleanup() {
  local rc=$1
  trap - EXIT
  set +e
  [ -z "$work" ] || rm -rf -- "$work"
  if run_passed "$rc"; then
    echo "result: both runs passed every row" >>"$out/summary.txt"
  else
    echo "result: failed at $check (exit $(run_status "$rc"))" >>"$out/summary.txt"
  fi
  run_verdict "$rc" \
    "$label: PASS in $((SECONDS - started))s (evidence: $out)" \
    "$label: FAIL at $check after $((SECONDS - started))s (evidence: $out)"
}
trap 'cleanup "$?"' EXIT

fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}

work=$(mktemp -d "${TMPDIR:-/tmp}/list-delete-stays-production.XXXXXXXX")
src=$work/src
mkdir -- "$src"
git -C "$root" archive --format=tar -o "$work/src.tar" "$code_sha" || fail "git archive of $code_sha failed"
archived=$(git get-tar-commit-id <"$work/src.tar") || archived=''
[ "$archived" = "$code_sha" ] || fail "the archive of $code_sha carries the commit id '$archived'"
tar -x -C "$src" -f "$work/src.tar" || fail "the archive of $code_sha did not extract"
rm -f -- "$work/src.tar"
# Not packages/envoy/scripts/build-dispatch-build.sh: its full build refuses a commit unless it can
# show that the commit is an ancestor of HEAD and no older than its release floor tag, which a
# one-commit clone, the shape of a build Job's checkout, cannot show.
note "building the server and the web app of $code_sha (log: $out/build.log)"
{
  (cd "$src" && bun install --frozen-lockfile --ignore-scripts) &&
    (cd "$src/packages/contracts" && bun run gen:go) &&
    (cd "$src/packages/dispatch" && bun run build:web) &&
    (cd "$src/packages/envoy" && go build -ldflags "-X main.buildCommit=$code_sha" -o "$work/envoy-dispatch" ./cmd/dispatch)
} >"$out/build.log" 2>&1 || fail "the build of $code_sha failed: $out/build.log"
[ -f "$src/packages/dispatch/web/dist/index.html" ] || fail "the web build of $code_sha wrote no web/dist/index.html"
build_info=$(go version -m "$work/envoy-dispatch") || fail "go version -m cannot read the built envoy-dispatch"
[[ "$build_info" == *"main.buildCommit=$code_sha"* ]] ||
  fail "the built envoy-dispatch carries no -X main.buildCommit=$code_sha"
{
  echo "archive of $code_sha: carries commit id $archived"
  echo "envoy-dispatch: sha256 $(sha256sum <"$work/envoy-dispatch" | cut -d' ' -f1), stamped main.buildCommit=$code_sha"
  echo "web/dist/index.html: sha256 $(sha256sum <"$src/packages/dispatch/web/dist/index.html" | cut -d' ' -f1)"
} >>"$out/provenance.txt"

check=checkout
note "installing the checkout's harness (log: $out/checkout.log)"
{
  (cd "$root" && bun install --frozen-lockfile --ignore-scripts) &&
    (cd "$root/packages/dispatch" && bun run build:contracts)
} >"$out/checkout.log" 2>&1 || fail "the checkout's install failed: $out/checkout.log"
# Dispatch A serves the checkout's web/dist whatever the harness is told (webDistOf in
# packages/dispatch/e2e/harness-processes.ts), and B serves it too when no B of its own is named.
rm -rf -- "$root/packages/dispatch/web/dist"
cp -R -- "$src/packages/dispatch/web/dist" "$root/packages/dispatch/web/dist" ||
  fail "could not put the web app of $code_sha in packages/dispatch/web/dist"

run_rows() {
  local name=$1 processes=$2 spec=$3 dir=$out/$1 status=0 stats
  mkdir -- "$dir"
  note "running $spec on $processes process(es) (log: $dir/playwright.log)"
  (
    cd "$root/packages/dispatch" &&
      DISPATCH_E2E_PG_BIN=$pg_bin DISPATCH_E2E_SERVER_BIN=$work/envoy-dispatch \
        DISPATCH_E2E_PROCESSES=$processes PLAYWRIGHT_JSON_OUTPUT_NAME=$dir/report.json \
        bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
        --retries=0 --reporter=list,json --output="$dir/test-results" "$spec"
  ) 2>&1 | tee "$dir/playwright.log" || status=$?
  stats=$(jq -c '.stats | {expected, unexpected, flaky, skipped}' "$dir/report.json" 2>/dev/null) ||
    stats='no JSON report'
  echo "$name: $spec, Playwright exit $status, rows $stats" >>"$out/summary.txt"
  [ "$status" -eq 0 ] &&
    jq -e '.stats.expected > 0 and .stats.unexpected == 0 and .stats.flaky == 0 and .stats.skipped == 0' \
      "$dir/report.json" >/dev/null 2>&1
}

check=rows
failed=''
run_rows one-process 1 e2e/list-delete-stays.e2e.ts || failed="one-process"
run_rows two-processes 2 e2e/list-delete-stays.multiprocess.e2e.ts || failed="${failed:+$failed and }two-processes"
[ -z "$failed" ] || {
  check="rows ($failed)"
  fail "a row failed or did not run in: $failed (summary: $out/summary.txt)"
}
run_end
