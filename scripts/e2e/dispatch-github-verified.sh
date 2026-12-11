#!/usr/bin/env bash
# Repeats five before-merge checks against local builds of the two commits production serves,
# Dispatch's and the GitHub webhook listener's: c-snippet, c-github-account, c-snippet-events and
# c-snippet-lifetimes (GitHub line snippets, the GitHub account link and the snippet cache) and
# c-sublist-editor (a sublist kept under its item in the Proof editor). An after-merge check runs
# it from a checkout of the main commit that merged it, with the serving commits as its inputs, so
# the code production serves is tested on resources of the run's own: no production database,
# bus, listener or secret.
#
#   bash scripts/e2e/dispatch-github-verified.sh --dispatch-commit <commit> --listener-commit <commit>
#
# Each commit is named by its 40 lowercase hex characters, and the two may be the same commit. The
# run fetches each from origin into this repository (a clone made with --filter=blob:none is
# enough) and checks it out in a worktree of its own under TMPDIR, so the checkout it runs from
# keeps its files. Two inputs are optional: DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR (by default a
# fresh directory under TMPDIR; a given one must be empty) keeps each step's log, the Playwright
# reports and the summary, and is kept and printed; DISPATCH_GITHUB_VERIFIED_PG_PORT (19091) is
# the loopback port of the PostgreSQL the Go tests run on.
#
# Run it in a container of the CI browser image that .github/workflows/dispatch-browser.yaml pins
# for its shard job (PostgreSQL 18 in /usr/lib/postgresql/18/bin, Playwright's Chromium, weed, jq
# and wget), as a user other than root, with go and the Bun that .bun-version pins on PATH and the
# network to reach GitHub and the Go and npm registries. Ports 18333, 9333, 8888 and 8080 must be
# free: the file store binds them, as CI starts it.
#
# Before anything is built, the run prints the driver's own commit (this checkout's HEAD) and
# whether the driver is at a merged commit of main: origin is https://github.com/cybermonklabs/legion,
# HEAD is an ancestor of origin/main after a fetch of it, and this file and lib/run-verdict.sh are
# HEAD's. A run whose driver is not (an unmerged branch, a local edit, a copy from elsewhere) still
# makes every step, then says it is no evidence and exits 3.
#
# Each step runs in the run's own environment: every variable the shell inherited is dropped but
# PATH, the locale, TMPDIR, the shell's own, Go's toolchain and module proxy settings and the HTTP
# proxies; the Go, Bun and Playwright caches are named by path, and HOME is a directory of the
# run's own, so no step reads a credential of the caller's. A step's output goes to its log, and
# the run prints the log's last lines, the step's exit and its seconds. A step that fails does not
# keep the next one from running, except the fetch and the worktrees, which every later step
# needs. Every step is bounded at 30 minutes. In order:
#
#   fetch, dispatch-tree,  the commits, and a worktree of each
#   listener-tree
#   toolchain              go, bun (failed unless it is the version the Dispatch commit's
#                          .bun-version pins), PostgreSQL, weed and Playwright's browsers
#   install, contracts,    bun install --frozen-lockfile --ignore-scripts, build:dispatch in
#   dashboard              packages/contracts and build:web in packages/dispatch, as CI's jobs
#   verified-binaries      dispatch, listener, dev-oidc-issuer, natsd and dispatch-iap-e2e, by
#                          .github/scripts/dispatch-browser-verified-github-binaries.sh where the
#                          commit holds it, and by that script's lines where it does not
#   listener               the listener commit's envoy listener, which the cache profile runs
#   static-binaries        the binaries job's CGO_ENABLED=0 builds, which the ordinary profile runs
#   connections            the connection limit each browser stack's PostgreSQL allows
#   postgres               the Go tests' PostgreSQL 18, on a directory and a port of the run's own
#   file-store,            the S3 file store the ordinary profile uploads to, started and waited
#   file-store-ready       for as the shard job does
#   chromium               a launch of Playwright's Chromium
#   go-*                   each check's Go test selection, in packages/envoy
#   <spec>-list, <spec>    each spec alone, listed and then run, under its check's profile
#
# Then the run prints a table of every step (its name, its checks, its exit, the exit it wanted and
# its seconds), also kept as summary.md, and exits 0 when every step met its wanted exit and the
# driver is at a merged commit of main. It exits 3 when the driver is not, whatever its steps did;
# 1 when a step missed its wanted exit; 2 when it refused to start (an argument, a tool, root, a
# port, the checkout, the evidence directory), before it fetched or built anything. A run with
# commits from before the change as its inputs is c-production's negative control: its steps for
# the specs and the Go packages the change added fail, and it exits 1.
# scripts/e2e/docs/dispatch-github-verified.md says what each step runs and why.
set -euo pipefail

self="$(cd "$(dirname "$0")" && pwd -P)/$(basename "$0")"
root=$(cd "$(dirname "$self")/../.." && pwd -P)
started=$SECONDS
label='dispatch github verified e2e'
usage='bash scripts/e2e/dispatch-github-verified.sh --dispatch-commit <commit> --listener-commit <commit>'

refuse() {
  echo "FAIL prerequisites: $*" >&2
  exit 2
}

# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

dispatch_commit=''
listener_commit=''
while [ $# -gt 0 ]; do
  case "$1" in
    --dispatch-commit | --listener-commit)
      [ $# -ge 2 ] || refuse "$1 takes a commit: $usage"
      if [ "$1" = --dispatch-commit ]; then dispatch_commit=$2; else listener_commit=$2; fi
      shift 2
      ;;
    --dispatch-commit=*)
      dispatch_commit=${1#*=}
      shift
      ;;
    --listener-commit=*)
      listener_commit=${1#*=}
      shift
      ;;
    *) refuse "unknown argument '$1': $usage" ;;
  esac
done
[[ "$dispatch_commit" =~ ^[0-9a-f]{40}$ ]] ||
  refuse "--dispatch-commit must name the commit production's Dispatch serves by its 40 lowercase hex characters: $usage"
[[ "$listener_commit" =~ ^[0-9a-f]{40}$ ]] ||
  refuse "--listener-commit must name the commit production's GitHub webhook listener serves by its 40 lowercase hex characters: $usage"

# The run's own inputs, read before the environment below is dropped.
evidence=${DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR:-}
pg_port=${DISPATCH_GITHUB_VERIFIED_PG_PORT:-19091}
caller_home=$HOME
pg_bin=/usr/lib/postgresql/18/bin

port_answers() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

# initdb refuses root, and this run and the browser harness both run it.
[ "$(id -u)" -ne 0 ] || refuse "run it as a user other than root: initdb, which this run and the browser harness run, refuses root"
for tool in git go bun curl wget weed jq timeout localedef sha256sum; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
for tool in initdb pg_ctl postgres psql; do
  [ -x "$pg_bin/$tool" ] || refuse "$pg_bin/$tool is missing: the run needs PostgreSQL 18 there, as the CI browser image installs it"
done
# Every step runs with a HOME of the run's own, where a shim that reads its versions from the
# caller's HOME (mise's, say) finds none.
(cd / && HOME=/nonexistent go version) >/dev/null 2>&1 ||
  refuse "go does not run without the caller's HOME: put the go binary itself on PATH, not a shim"
(cd / && HOME=/nonexistent bun --version) >/dev/null 2>&1 ||
  refuse "bun does not run without the caller's HOME: put the bun binary itself on PATH, not a shim"
if ! [[ "$pg_port" =~ ^[1-9][0-9]{0,4}$ ]] || [ "$pg_port" -gt 65535 ]; then
  refuse "DISPATCH_GITHUB_VERIFIED_PG_PORT='$pg_port' is not a port"
fi
# 18333 is the S3 port the ordinary profile's DISPATCH_E2E_FILE_STORE_ENDPOINT names; 9333, 8888
# and 8080 are the master, filer and volume ports `weed server` binds by default, which
# packages/envoy/internal/tests3/one-collection.sh drives.
for port in "$pg_port" 18333 9333 8888 8080; do
  if port_answers "$port"; then
    refuse "something already answers on 127.0.0.1:$port, which this run binds"
  fi
done
git -C "$root" rev-parse --git-dir >/dev/null 2>&1 ||
  refuse "$root is no git checkout: run the driver from a clone of this repository"
git -C "$root" remote get-url origin >/dev/null 2>&1 ||
  refuse "the checkout has no remote origin to fetch the commits from"
# The caches each step keeps using under the run's own HOME, read while HOME is still the caller's.
# They hold builds, modules, packages and browsers, never a credential.
go_cache=${GOCACHE:-$(cd / && go env GOCACHE)}
go_module_cache=${GOMODCACHE:-$(cd / && go env GOMODCACHE)}
bun_cache=${BUN_INSTALL_CACHE_DIR:-$caller_home/.bun/install/cache}
browsers=${PLAYWRIGHT_BROWSERS_PATH:-$caller_home/.cache/ms-playwright}

if [ -n "$evidence" ]; then
  mkdir -p "$evidence" || refuse "DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR=$evidence cannot be made"
  [ -z "$(ls -A "$evidence")" ] ||
    refuse "DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR=$evidence holds files already: name an empty directory, so the summary is this run's alone"
else
  evidence=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-github-verified-evidence.XXXXXXXX")
fi
evidence=$(cd "$evidence" && pwd -P)
mkdir -p "$evidence/logs" "$evidence/playwright"
: >"$evidence/steps.tsv"

# The work directory holds the worktrees, the builds, the Go tests' PostgreSQL and the file
# store's data; the teardown removes it whatever the run did, and the evidence directory stays.
work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-github-verified.XXXXXXXX")
dispatch_tree=$work/dispatch-tree
listener_tree=$work/listener-tree
[ "$listener_commit" != "$dispatch_commit" ] || listener_tree=$dispatch_tree
verified_dir=$dispatch_tree/packages/envoy/out/dispatch-verified-github
static_dir=$dispatch_tree/packages/envoy/out/dispatch-e2e-broker
listener_bin=$work/listener-bin/listener
store_dir=$evidence/file-store
trees=()
step_seconds=1800
step_log=''
last_rc=0
final_status=1
merged='not read'

# repo_git runs git on the checkout the driver runs from, with the caller's HOME (whose git
# configuration says, say, that the checkout is a safe directory) and no prompt for a credential.
repo_git() { HOME=$caller_home GIT_TERMINAL_PROMPT=0 git -C "$root" "$@"; }

# teardown stops the file store and the Go tests' PostgreSQL, removes each worktree from this
# repository and the work directory with it. The browser harness stops its own stacks.
teardown() {
  local pid tree
  if [ -s "$work/weed.pid" ]; then
    pid=$(cat "$work/weed.pid")
    kill "$pid" 2>/dev/null
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      kill -0 "$pid" 2>/dev/null || break
      sleep 1
    done
    kill -9 "$pid" 2>/dev/null
  fi
  if [ -f "$work/pg/postmaster.pid" ]; then
    "$pg_bin/pg_ctl" -D "$work/pg" -m fast -w -t 60 stop >/dev/null 2>&1
  fi
  for tree in "${trees[@]}"; do
    [ ! -d "$tree" ] || repo_git worktree remove --force "$tree" >/dev/null 2>&1
  done
  repo_git worktree prune >/dev/null 2>&1
  rm -rf "$work"
}

# cleanup is the EXIT trap: the teardown, then the run's last line through lib/run-verdict.sh,
# which exits with the run's status.
cleanup() {
  local rc=$1
  trap - EXIT
  set +e
  teardown
  run_verdict "$rc" \
    "$label: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "$label: FAIL after $((SECONDS - started))s (evidence: $evidence)"
}
trap 'cleanup "$?"' EXIT

# The run's own environment, which every step inherits.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    PATH | TMPDIR | LANG | LANGUAGE | LC_* | TZ | TERM | USER | LOGNAME | SHELL | HOSTNAME | PWD | OLDPWD | SHLVL) ;;
    GOROOT | GOTOOLCHAIN | GOPROXY | GOSUMDB | GONOSUMDB | GOPRIVATE | GONOPROXY | GOINSECURE) ;;
    http_proxy | https_proxy | no_proxy | HTTP_PROXY | HTTPS_PROXY | NO_PROXY | SSL_CERT_FILE | SSL_CERT_DIR) ;;
    *) unset "$name" 2>/dev/null || true ;;
  esac
done
export HOME=$work/home GOCACHE=$go_cache GOMODCACHE=$go_module_cache
export BUN_INSTALL_CACHE_DIR=$bun_cache PLAYWRIGHT_BROWSERS_PATH=$browsers
mkdir -p "$HOME"

# step NAME CHECKS DIR CMD... runs CMD in DIR, a command or a function of this file, under
# `timeout`, which ends the step's whole process group at step_seconds. Its output goes to
# $evidence/logs/NAME.log, which the step's own judge reads as step_log. step prints the log's last
# lines, the exit and the seconds, appends the summary's row with the wanted exit 0, and sets
# last_rc; it returns 0, so the run goes on to its next step.
step() {
  local name=$1 checks=$2 dir=$3
  shift 3
  local from=$SECONDS seconds
  step_log=$evidence/logs/$name.log
  last_rc=0
  echo "== $name ($checks)"
  echo "   in $dir: $*"
  (cd "$dir" && exec timeout -k 30 "$step_seconds" bash -c '"$@"' "$name" "$@") \
    >"$step_log" 2>&1 </dev/null || last_rc=$?
  tail -n 15 "$step_log" | cut -c1-400 | sed 's/^/   | /'
  seconds=$((SECONDS - from))
  printf '%s\t%s\t%s\t0\t%s\n' "$name" "$checks" "$last_rc" "$seconds" >>"$evidence/steps.tsv"
  if [ "$last_rc" -eq 0 ]; then
    echo "ok $name (${seconds}s)"
  else
    echo "FAIL $name: exit $last_rc, wanted 0 (${seconds}s); its log is $step_log"
  fi
}

# report prints the summary table, keeps it as summary.md, and sets final_status: 3 when the
# driver is not at a merged commit of main, else 1 when a step missed its wanted exit, else 0.
report() {
  local missed
  {
    echo "| Step | Checks | Exit | Wanted exit | Seconds |"
    echo "| --- | --- | ---: | ---: | ---: |"
    awk -F'\t' '{ printf "| %s | %s | %s | %s | %s |\n", $1, $2, $3, $4, $5 }' "$evidence/steps.tsv"
  } >"$evidence/summary.md"
  echo "== summary"
  cat "$evidence/summary.md"
  missed=$(awk -F'\t' '$3 != $4 { n++ } END { print n + 0 }' "$evidence/steps.tsv")
  echo "steps that missed their wanted exit: $missed of $(wc -l <"$evidence/steps.tsv")"
  echo "Dispatch commit $dispatch_commit, listener commit $listener_commit"
  if [ "$merged" != yes ]; then
    echo "this run is no evidence: the driver is not at a merged commit of main ($merged)"
    final_status=3
  elif [ "$missed" -ne 0 ]; then
    final_status=1
  else
    final_status=0
  fi
}

# need runs a step that every later step needs: when it misses, the run reports and ends there.
need() {
  step "$@"
  [ "$last_rc" -ne 0 ] || return 0
  echo "every later step needs what $1 makes, so none of them ran"
  report
  exit "$final_status"
}

# read_provenance prints the driver's commit and each fact the merged-commit rule reads, and sets
# merged to yes or to the reason the driver is not at a merged commit of main.
read_provenance() {
  local head main pair path file blob own
  merged=yes
  head=$(repo_git rev-parse --verify -q 'HEAD^{commit}') || head=''
  echo "driver commit: ${head:-none} (HEAD of $root)"
  [ -n "$head" ] || merged="the checkout's HEAD names no commit"
  # The URL is not printed: a clone's URL can carry a token.
  case "$(repo_git remote get-url origin)" in
    https://github.com/cybermonklabs/legion | https://github.com/cybermonklabs/legion.git)
      echo "origin: https://github.com/cybermonklabs/legion"
      ;;
    *)
      echo "origin: not https://github.com/cybermonklabs/legion"
      [ "$merged" != yes ] || merged="origin is not https://github.com/cybermonklabs/legion, so its main is not this repository's"
      ;;
  esac
  main=''
  if repo_git fetch --quiet --no-tags origin +refs/heads/main:refs/remotes/origin/main; then
    main=$(repo_git rev-parse --verify -q refs/remotes/origin/main) || main=''
  fi
  echo "origin/main: ${main:-not read}"
  if [ -z "$main" ]; then
    [ "$merged" != yes ] || merged="origin's main could not be fetched"
  elif [ -n "$head" ] && repo_git merge-base --is-ancestor "$head" "$main"; then
    echo "the driver commit is an ancestor of origin/main: yes"
  else
    echo "the driver commit is an ancestor of origin/main: no"
    [ "$merged" != yes ] || merged="the driver commit is not an ancestor of origin/main"
  fi
  for pair in "scripts/e2e/dispatch-github-verified.sh=$self" "scripts/e2e/lib/run-verdict.sh=$root/scripts/e2e/lib/run-verdict.sh"; do
    path=${pair%%=*}
    file=${pair#*=}
    blob=$(repo_git rev-parse --verify -q "${head:-HEAD}:$path") || blob=''
    own=$(repo_git hash-object --path="$path" -- "$file")
    if [ -n "$blob" ] && [ "$blob" = "$own" ]; then
      echo "$file: the driver commit's $path"
    else
      echo "$file: not the driver commit's $path"
      [ "$merged" != yes ] || merged="$file is not the driver commit's $path"
    fi
  done
  if [ "$merged" = yes ]; then
    echo "the driver is at a merged commit of main: yes"
  else
    echo "the driver is at a merged commit of main: no, $merged; the run makes every step and then exits 3"
  fi
}

# The functions below are what the steps run, each in a shell of its own (step's `bash -c`), so
# each sets its own options and reads only the variables exported further down.

fetch_commits() {
  set -euo pipefail
  local commit
  repo_git fetch --no-tags origin "$@"
  for commit in "$@"; do
    echo "$commit: $(repo_git log -1 --format='tree %T, parents %P, committed %cI' "$commit")"
  done
}

# add_tree DIR COMMIT checks COMMIT out in a detached worktree at DIR.
add_tree() {
  set -euo pipefail
  local checked_out
  repo_git worktree add --detach "$1" "$2"
  checked_out=$(git -C "$1" rev-parse HEAD)
  if [ "$checked_out" != "$2" ]; then
    echo "$1 holds $checked_out, not $2"
    return 1
  fi
  git -C "$1" log -1 --format='%H tree %T parents %P'
}

toolchain() {
  set -uo pipefail
  local status=0 go_version bun_version pin weed_version
  go_version=$(cd packages/envoy && go version) || status=1
  echo "go in packages/envoy: $go_version"
  bun_version=$(bun --version) || status=1
  echo "bun: $bun_version"
  if [ -f .bun-version ]; then
    pin=$(tr -d '[:space:]' <.bun-version)
    if [ "$bun_version" != "$pin" ]; then
      echo "bun $bun_version is not the $pin this commit's .bun-version pins, which CI installs and runs"
      status=1
    fi
  fi
  "$pg_bin/postgres" --version || status=1
  weed_version=$(weed version 2>&1) || status=1
  echo "weed: ${weed_version%%$'\n'*}"
  echo "Playwright's browsers: $PLAYWRIGHT_BROWSERS_PATH"
  return "$status"
}

# dashboard is the dashboard job's step of .github/workflows/dispatch-browser.yaml.
dashboard() {
  set -euo pipefail
  bun run build:web
  ls -l web/dist/THIRD_PARTY_NOTICES.txt
}

# verified_binaries builds, from packages/envoy, the binaries of the verified GitHub rows: by the
# script CI builds them with, where this commit holds it, and by that script's lines where it does
# not.
verified_binaries() {
  set -euo pipefail
  local script=../../.github/scripts/dispatch-browser-verified-github-binaries.sh
  mkdir -p "$verified_dir"
  if [ -f "$script" ]; then
    echo "built by ${script#../../}"
    DISPATCH_E2E_BROKER_BIN_DIR=$verified_dir DISPATCH_E2E_IAP_SERVER_BIN=$verified_dir/dispatch-iap-e2e bash "$script"
  else
    echo "this commit holds no ${script#../../}: built by its lines"
    go build -o "$verified_dir/" ./cmd/dispatch ./cmd/listener ./cmd/dev-oidc-issuer ./internal/testnats/cmd/natsd
    go test -c -o "$verified_dir/dispatch-iap-e2e" ./cmd/dispatch
  fi
  (cd "$verified_dir" && sha256sum ./*)
}

# listener_build builds, from the listener commit's packages/envoy, the listener the cache profile
# runs (DISPATCH_E2E_LISTENER_BIN), with the plain go build the verified binaries' script uses.
listener_build() {
  set -euo pipefail
  mkdir -p "${listener_bin%/*}"
  go build -o "$listener_bin" ./cmd/listener
  sha256sum "$listener_bin"
}

# static_binaries makes the binaries job's two builds into packages/envoy/out/dispatch-e2e-broker,
# where the shard job places them: e2e/run-broker.sh serves its broker from that one directory.
static_binaries() {
  set -euo pipefail
  mkdir -p "$static_dir"
  CGO_ENABLED=0 go build -ldflags='-s -w' -o "$static_dir/" ./cmd/dispatch ./cmd/dev-oidc-issuer ./internal/cipher/ciphertest/requestseed ./internal/testnats/cmd/natsd
  CGO_ENABLED=0 go build -ldflags='-s -w' -o "$static_dir/broker" ./cmd/cipherd
  (cd "$static_dir" && sha256sum ./*)
}

# read_connections is the binaries job's step that reads the connections each stack's PostgreSQL
# must allow, which the browser steps pass the harness as DISPATCH_E2E_PG_CONNECTIONS.
read_connections() {
  set -euo pipefail
  local connections
  connections=$(go run ./internal/dispatch/store/cmd/connections)
  [[ "$connections" =~ ^[1-9][0-9]*$ ]] || {
    echo "go run ./internal/dispatch/store/cmd/connections printed '$connections', not a positive whole number"
    return 1
  }
  echo "$connections" >"$work/connections"
  echo "connections=$connections"
}

# postgres_start starts the Go tests' PostgreSQL 18 on the run's own directory and port. The image
# holds no en_US.utf8 locale, and TestTheMigrationRefusesADatabaseItCannotRead creates databases in
# it, as production's database uses it; so the run compiles that locale with localedef into its
# own directory, which LOCPATH names to the server beside the image's own C.utf8, and then creates
# and drops a database in it. The settings are the ones the runs this driver repeats used.
postgres_start() {
  set -euo pipefail
  mkdir -p "$work/locale" "$work/pg-socket"
  localedef -i en_US -f UTF-8 "$work/locale/en_US.utf8" || [ -f "$work/locale/en_US.utf8/LC_COLLATE" ]
  export LOCPATH="$work/locale:/usr/lib/locale"
  "$pg_bin/initdb" -D "$work/pg" -U postgres --auth=trust -E UTF8
  "$pg_bin/pg_ctl" -D "$work/pg" -l "$evidence/logs/postgres-server.log" -w -t 60 start \
    -o "-c listen_addresses=127.0.0.1 -c port=$pg_port -c unix_socket_directories='$work/pg-socket' -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1030 -c max_prepared_transactions=10"
  "$pg_bin/psql" -X -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$pg_port" -U postgres -d postgres -At \
    -c 'select version()' \
    -c "create database locale_probe encoding 'UTF8' locale 'en_US.utf8' template template0" \
    -c 'drop database locale_probe'
  echo "the Go tests' DISPATCH_TEST_DATABASE_URL: postgres://postgres@127.0.0.1:$pg_port/postgres?sslmode=disable"
}

# file_store_start starts the S3 file store with the shard job's command, its log where
# .github/scripts/dispatch-browser-wait-for-store.sh reads it ($RUNNER_TEMP/weed.log).
file_store_start() {
  set -euo pipefail
  mkdir -p "$work/weed" "$store_dir"
  nohup weed server -s3 -dir="$work/weed" -ip=127.0.0.1 -s3.port=18333 \
    -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 \
    -master.raftHashicorp -master.raftBootstrap >"$store_dir/weed.log" 2>&1 </dev/null &
  echo "$!" >"$work/weed.pid"
  echo "weed server pid $!, its log $store_dir/weed.log"
}

chromium_launch() {
  bun -e 'import("@playwright/test").then(({ chromium }) => chromium.launch()).then(async (b) => { console.log("chromium", b.version()); await b.close(); })'
}

# go_tests GO-TEST-ARGUMENT... runs go test on the run's PostgreSQL, then reads its own log:
# go test exits 0 for a -run that matches no test, so the step also needs a top-level PASS line,
# no FAIL line and no package that ran no test. A skipped test is printed and allowed: a package
# run whole has the opt-in tests that skip without their own setting.
go_tests() {
  set -uo pipefail
  local status=0
  DISPATCH_TEST_DATABASE_URL="postgres://postgres@127.0.0.1:$pg_port/postgres?sslmode=disable" go test "$@" || status=$?
  awk '
    /^--- PASS: / { passed++ }
    /^--- FAIL: / { failed++ }
    /^--- SKIP: / { skipped++; names = names " " $3 }
    /^[ \t]+--- PASS: / { sub_passed++ }
    /^[ \t]+--- FAIL: / { sub_failed++ }
    /^[ \t]+--- SKIP: / { sub_skipped++ }
    /\[no tests to run\]/ { empty = empty " " $2 }
    END {
      printf "go tests: top level %d passed, %d failed, %d skipped; subtests %d passed, %d failed, %d skipped\n", passed, failed, skipped, sub_passed, sub_failed, sub_skipped
      if (skipped) print "skipped:" names
      if (empty != "") print "no test ran in" empty
      exit !(passed > 0 && failed == 0 && sub_failed == 0 && empty == "")
    }
  ' "$step_log" || [ "$status" -ne 0 ] || status=1
  return "$status"
}

# profile_env PROFILE prints, one assignment a line, the harness's environment for a profile:
# verified, the two-process OIDC profile with the verified binaries; cache, the same
# with DISPATCH_E2E_GITHUB_EVENTS=1, whose stack starts the listener; ordinary, the shard job's
# profile with the static binaries and the file store.
profile_env() {
  echo "DISPATCH_E2E_PG_BIN=$pg_bin"
  if [ -s "$work/connections" ]; then
    echo "DISPATCH_E2E_PG_CONNECTIONS=$(cat "$work/connections")"
  fi
  case "$1" in
    verified | cache)
      echo DISPATCH_E2E_PROCESSES=2
      echo DISPATCH_E2E_SIGNIN=oidc
      echo "DISPATCH_E2E_BROKER_BIN_DIR=$verified_dir"
      echo "DISPATCH_E2E_SERVER_BIN=$verified_dir/dispatch"
      echo "DISPATCH_E2E_IAP_SERVER_BIN=$verified_dir/dispatch-iap-e2e"
      echo "DISPATCH_E2E_ISSUER_BIN=$verified_dir/dev-oidc-issuer"
      echo "DISPATCH_E2E_LISTENER_BIN=$listener_bin"
      if [ "$1" = cache ]; then echo DISPATCH_E2E_GITHUB_EVENTS=1; fi
      ;;
    ordinary)
      echo "DISPATCH_E2E_SERVER_BIN=$static_dir/dispatch"
      echo "DISPATCH_E2E_ISSUER_BIN=$static_dir/dev-oidc-issuer"
      echo "DISPATCH_E2E_BROKER_BIN_DIR=$static_dir"
      echo DISPATCH_E2E_FILE_STORE_ENDPOINT=http://127.0.0.1:18333
      echo DISPATCH_E2E_FILE_STORE_BUCKET=dispatch-e2e-files
      ;;
  esac
}

# pw_list NAME PROFILE SPEC lists SPEC's rows under PROFILE and keeps their count for pw_run; a
# list that selects no row fails.
pw_list() {
  set -uo pipefail
  local status=0 listed
  local -a assignments
  mapfile -t assignments < <(profile_env "$2")
  printf 'environment: %s\n' "${assignments[@]}"
  env "${assignments[@]}" bunx playwright test --config e2e/playwright.config.ts --project=chromium \
    --workers=1 --retries=0 --list "$3" || status=$?
  listed=$(sed -nE 's/^Total: ([0-9]+) tests? in .*/\1/p' "$step_log" | tail -n 1)
  echo "${listed:-0}" >"$evidence/playwright/$1.listed"
  [ "$status" -eq 0 ] || return "$status"
  if [ "${listed:-0}" -eq 0 ]; then
    echo "the list selects no row of $3 under the $2 profile"
    return 1
  fi
  echo "listed $listed rows"
}

# pw_run NAME PROFILE SPEC runs SPEC's rows under PROFILE, with its JSON report and its traces in
# the evidence directory. Every row pw_list counted must pass: a skipped, flaky or failed row, or a
# count that differs from the list's, fails the step.
pw_run() {
  set -uo pipefail
  local status=0 listed report="$evidence/playwright/$1.json"
  local -a assignments
  listed=$(cat "$evidence/playwright/$1.listed" 2>/dev/null) || listed=0
  mapfile -t assignments < <(profile_env "$2")
  printf 'environment: %s\n' "${assignments[@]}"
  env "${assignments[@]}" PLAYWRIGHT_JSON_OUTPUT_FILE="$report" PLAYWRIGHT_JSON_OUTPUT_NAME="$report" \
    bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
    --retries=0 --reporter=list,json --output "$evidence/playwright/$1" "$3" || status=$?
  if [ ! -s "$report" ]; then
    echo "Playwright wrote no JSON report to $report"
    return 1
  fi
  jq -r '.suites[]? | recurse(.suites[]?) | .specs[]? | .title as $title | .tests[]? |
    "row \(.status) (\(.results[-1].status // "not run")): \($title)"' "$report"
  jq -r --argjson listed "${listed:-0}" '.stats |
    "rows: \(.expected) expected, \(.unexpected) unexpected, \(.flaky) flaky, \(.skipped) skipped; \($listed) listed"' "$report"
  jq -e --argjson listed "${listed:-0}" '.stats |
    $listed > 0 and .expected == $listed and .unexpected == 0 and .flaky == 0 and .skipped == 0' \
    "$report" >/dev/null || [ "$status" -ne 0 ] || status=1
  return "$status"
}

export root caller_home evidence work pg_bin pg_port dispatch_tree listener_tree verified_dir
export static_dir listener_bin store_dir step_log
export -f repo_git fetch_commits add_tree toolchain dashboard verified_binaries listener_build
export -f static_binaries read_connections postgres_start file_store_start chromium_launch
export -f go_tests profile_env pw_list pw_run

echo "== driver"
read_provenance >"$evidence/provenance.txt"
sed 's/^/   /' "$evidence/provenance.txt"
echo "   evidence: $evidence"

every='c-snippet, c-github-account, c-snippet-events, c-snippet-lifetimes, c-sublist-editor'
verified='c-snippet, c-github-account, c-snippet-events, c-snippet-lifetimes'
cache='c-snippet, c-snippet-events, c-snippet-lifetimes'
ordinary='c-snippet, c-sublist-editor'
envoy=$dispatch_tree/packages/envoy
web=$dispatch_tree/packages/dispatch

# spec NAME PROFILE CHECKS SPEC lists SPEC under PROFILE and then runs it, from packages/dispatch.
spec() {
  step "$1-list" "$3" "$web" pw_list "$1" "$2" "$4"
  step "$1" "$3" "$web" pw_run "$1" "$2" "$4"
}

if [ "$listener_tree" = "$dispatch_tree" ]; then
  need fetch "$every" "$root" fetch_commits "$dispatch_commit"
else
  need fetch "$every" "$root" fetch_commits "$dispatch_commit" "$listener_commit"
fi
trees+=("$dispatch_tree")
need dispatch-tree "$every" "$work" add_tree "$dispatch_tree" "$dispatch_commit"
if [ "$listener_tree" != "$dispatch_tree" ]; then
  trees+=("$listener_tree")
  need listener-tree "$cache" "$work" add_tree "$listener_tree" "$listener_commit"
fi

step toolchain "$every" "$dispatch_tree" toolchain
step install "$every" "$dispatch_tree" bun install --frozen-lockfile --ignore-scripts
step contracts "$every" "$dispatch_tree/packages/contracts" bun run build:dispatch
step dashboard "$every" "$web" dashboard
step verified-binaries "$verified" "$envoy" verified_binaries
step listener "$cache" "$listener_tree/packages/envoy" listener_build
step static-binaries "$ordinary" "$envoy" static_binaries
step connections "$every" "$envoy" read_connections
step postgres 'c-snippet, c-github-account, c-snippet-lifetimes' "$work" postgres_start
step file-store "$ordinary" "$work" file_store_start
step file-store-ready "$ordinary" "$dispatch_tree" \
  env RUNNER_TEMP="$store_dir" sh .github/scripts/dispatch-browser-wait-for-store.sh
step chromium "$every" "$web" chromium_launch

# Each check's Go test selection, in the check's own words.
step go-store 'c-snippet, c-github-account' "$envoy" go_tests -count=1 -v -timeout 300s \
  -run 'GitHub|Refresh|Link|Migration|^TestEveryCheckConstraintHasAKind$|^TestEveryEnumerationCheckMatchesItsGoSet$|^TestEveryPredicateCheckAgreesWithItsGoCode$' \
  ./internal/dispatch/store/
step go-store-locale 'c-snippet, c-github-account' "$envoy" go_tests -count=1 -v \
  -run '^TestTheMigrationRefusesADatabaseItCannotRead$' ./internal/dispatch/store/
step go-api-github c-snippet "$envoy" go_tests -count=1 -v -run GitHub ./internal/dispatch/api/
step go-api-read-class c-snippet "$envoy" go_tests -count=1 -v -run 'EveryRead|ReadClass' ./internal/dispatch/api/
step go-githuboauth c-github-account "$envoy" go_tests -count=1 -v ./internal/dispatch/githuboauth/
step go-routes c-github-account "$envoy" go_tests -count=1 -v -run 'GitHubLink|BrowserPrincipal' ./internal/dispatch/routes/
step go-cmd-dispatch c-github-account "$envoy" go_tests -count=1 -v -run 'Settings|README|GitHub' ./cmd/dispatch/
step go-github-lifetimes c-snippet-lifetimes "$envoy" go_tests -count=1 -v \
  ./internal/dispatch/githubapp/ ./internal/dispatch/githubauthority/

# Each spec alone, under the profile its check names.
spec ui verified c-snippet e2e/github-line-snippets.e2e.ts
spec account verified c-github-account e2e/github-account-link.multiprocess.e2e.ts
spec cache cache "$cache" e2e/github-snippet-cache.multiprocess.e2e.ts
spec places ordinary c-snippet e2e/github-snippet-places.e2e.ts
spec sublist ordinary c-sublist-editor e2e/sublist-kept.e2e.ts

report
[ "$final_status" -eq 0 ] || exit "$final_status"
run_end
