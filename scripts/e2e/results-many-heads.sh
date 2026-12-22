#!/usr/bin/env bash
# The live proof that the default results read, `GET /api/v1/issues/{key}/results` as the packaged
# `dispatch results` command makes it, compares every open pull-request head of a large issue inside
# the client's 60 s bound, with no head, check or result left out, a failed GitHub read answered as
# not known, and each GitHub dependency fetched once in one read (comparisonReader,
# packages/envoy/internal/dispatch/api/results_comparison.go). scripts/e2e/docs/results-many-heads.md
# says what each cell proves and how it fails.
#
# It builds the real envoy-dispatch up to four times: from this checkout (the head), from the
# baseline commit, from the prior commit and from the commit before this checkout's change, each of
# the last three fetched by name from the checkout's origin into a repository of the run's own and
# built from an archive of its packages/envoy. The baseline is
# f6e969538d9747d457ad3cf40e39593b7e7e07c6, a main whose results read fetches its historical
# commits' pull requests one at a time (its api/results_comparison.go reads each result's commit
# through in turn), so it is the read whose timeout the head repairs and whose undelayed answer is
# the oracle every head answer is held to. RESULTS_MANY_HEADS_BASELINE names another commit. The
# prior build is 8e79a10179f1c7ecc5bdb72e02010c3f33810ec3, a main that bounds a commit's
# pull-request page at 1 MiB and counts a pull request's cut commit list whole, which the history
# cells' and the first cold read's controls run; RESULTS_MANY_HEADS_PRIOR names another commit. The
# build before is 414408504cf30abd606e70c350baac1ca2f548f0, which reads a history's compare pages
# one at a time, in a results read and in Delivery's intake, ends a head's check runs' read at 10 s
# and waits out every try of each other GitHub read outside a history: the control of the sized
# histories' cells (9a and 9b), of five of the cells whose GitHub never answers and of the
# intake-width cells; RESULTS_MANY_HEADS_BEFORE names another commit. A run whose chosen cells
# need no prior build or no build before builds none. A binary built from a named commit is kept in
# RESULTS_MANY_HEADS_CACHE_DIR (default $TMPDIR/results-many-heads-cache), keyed by the commit and
# the Go toolchain, and so is the packed client, keyed by this checkout's commit, its changes outside
# packages/envoy and scripts/e2e, and bun's version, so a later run rebuilds the head and natsd, and
# repacks the client after a new commit.
#
# The clients are the packaged `dispatch` command, each run from its own package's bin/dispatch:
# this checkout packed as the release packs it (scripts/e2e/lib/pack-plugin.sh pi-envoy), and the
# released @sjawhar/pi-envoy `latest`, 21.93.0 and 21.56.0 (cell 4) and 21.104.0 (cell 5h), each
# the npm registry's tarball held to its dist.integrity. The run prints each version it took.
#
# Every cell starts cold: a database copied from the seeded one (CREATE DATABASE ... TEMPLATE), and
# a new NATS of the run's own (internal/testnats/cmd/natsd), the e2e harness's fake Envoy listener
# (packages/dispatch/e2e/fake-envoy.ts) and fake GitHub (packages/dispatch/e2e/fake-github.ts, which
# the server reads as DISPATCH_GITHUB_API_BASE and the driver sets each cell's delay, faults and gate
# on), the server, and the capturing proxy between the client and the server
# (results-many-heads-proxy.ts), which records each answer's status, its bytes and whether it ended.
# The driver beside this script (results-many-heads.ts) seeds the case once, on the baseline server,
# has the prior build seed a copy of it for the cells that start from the prior build's writes,
# has the head make one cold read of another copy at production's latency for the cold-read cells,
# runs each cell's steps before its server starts (the fake's and its database's, and the server's
# own settings), and runs and judges each cell; the cells are its `cells` list, and
# RESULTS_MANY_HEADS_CELLS=<id,...> chooses some of them (each id whole or a prefix ending in `*`,
# beside the cells each is judged against). A cold-read cell's server reads its database through
# the delay proxy (lib/pg-delay-proxy.ts), which holds each chunk each way for a hold the head's
# cold read sets from this runner's own cost of a statement, so a statement costs about what
# production's did; RESULTS_MANY_HEADS_PG_DELAY=off has those cells read the database directly,
# the negative control of their judge of that cost.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [RESULTS_MANY_HEADS_BASELINE=<commit>] [RESULTS_MANY_HEADS_PRIOR=<commit>] \
#     [RESULTS_MANY_HEADS_BEFORE=<commit>] [RESULTS_MANY_HEADS_CELLS=<id,...>] \
#     [RESULTS_MANY_HEADS_EVIDENCE_DIR=<dir>] [RESULTS_MANY_HEADS_CACHE_DIR=<dir>] \
#     [RESULTS_MANY_HEADS_PG_DELAY=on|off] \
#     bash scripts/e2e/results-many-heads.sh
#
# DATABASE_URL is required and names a loopback PostgreSQL (127.0.0.1, localhost or ::1, as
# scripts/e2e/lib/loopback-dsn.py reads the DSN with libpq's own parser) whose role may create
# databases: the run creates up to four of its own there, the seeded one, the prior build's seed,
# the head's cold read's seed and each cell's copy, and drops them when it passes. The checkout
# needs `bun install --frozen-lockfile` run at its root, which the pack and the drivers read.
# RESULTS_MANY_HEADS_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed)
# receives the manifest, provenance.json, timings.txt, calibration.json, each cell's directory and
# the summary; the work directory, under TMPDIR, holds the binaries, the clients and the named
# commits' sources, and is removed when the run passes. The server serves, in every stack, on one
# port a lib/held-port.py keeper holds for the whole run (DISPATCH_LISTEN_FD), and the proxy, the
# fake Envoy and the fake GitHub of each stack, and the delay proxy of a stack that has one, bind
# port 0 and report their own, so no fixed port can be held by a client socket of the run.
# RESULTS_MANY_HEADS_DISPATCH_PORT, RESULTS_MANY_HEADS_PROXY_PORT, RESULTS_MANY_HEADS_ENVOY_PORT,
# RESULTS_MANY_HEADS_GITHUB_PORT and RESULTS_MANY_HEADS_PG_PROXY_PORT, when set, give ports to use
# as given, each refused when something already answers on it or when it lies inside the machine's
# ephemeral port range (lib/port-range.sh; a gVisor pod's is 16000-65535). The run exits non-zero
# when a head cell fails, an oracle read fails, a control does not fail as it must, or a negative
# control of cell 8 does not fail. No credential is printed: the agent token and the App key are
# minted for the run and reach only its own processes.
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
# What lib/rig.sh reads of its caller: start_process and await_start log under $evidence/logs,
# which each stack points at its own cell's directory.
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/port-range.sh
. "$root/scripts/e2e/lib/port-range.sh"

baseline=${RESULTS_MANY_HEADS_BASELINE:-f6e969538d9747d457ad3cf40e39593b7e7e07c6}
prior=${RESULTS_MANY_HEADS_PRIOR:-8e79a10179f1c7ecc5bdb72e02010c3f33810ec3}
before=${RESULTS_MANY_HEADS_BEFORE:-414408504cf30abd606e70c350baac1ca2f548f0}
cache=${RESULTS_MANY_HEADS_CACHE_DIR:-${TMPDIR:-/tmp}/results-many-heads-cache}
database_url=${DATABASE_URL:-}
evidence_root=${RESULTS_MANY_HEADS_EVIDENCE_DIR:-}
dispatch_port=${RESULTS_MANY_HEADS_DISPATCH_PORT:-}
proxy_port=${RESULTS_MANY_HEADS_PROXY_PORT:-}
envoy_port=${RESULTS_MANY_HEADS_ENVOY_PORT:-}
github_port=${RESULTS_MANY_HEADS_GITHUB_PORT:-}
pg_proxy_port=${RESULTS_MANY_HEADS_PG_PROXY_PORT:-}
pg_delay=${RESULTS_MANY_HEADS_PG_DELAY:-on}
registry=https://registry.npmjs.org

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

work=''
seed_db=''
prior_db=''
read_db=''
cell_db=''
# Set once the run has created that database, so a failure names only the databases it made.
seed_created=''
prior_created=''
read_created=''
cell_created=''
stack_dir=''
nats_pid=''
fake_envoy_pid=''
fake_github_pid=''
dispatch_pid=''
dispatch_proxy_pid=''
pg_delay_proxy_pid=''
# The delay proxy's hold, which the head's cold read sets (calibration.json), and the PostgreSQL
# server it forwards to, the address and port DATABASE_URL's server accepts this run on.
pg_hold_ms=''
pg_upstream_host=''
pg_upstream_port=''
# The keeper of the server's port (keep_port), when the run holds it; cleanup stops it last.
dispatch_port_keeper_pid=''
dispatch_kept=''

# stop_stack stops one cell's processes, the proxy first and NATS last, and drops what a cold
# start makes again (the NATS store, the empty web build and the server's TMPDIR).
stop_stack() {
  stop_pid "$dispatch_proxy_pid"
  stop_pid "$dispatch_pid"
  stop_pid "$pg_delay_proxy_pid"
  stop_pid "$fake_github_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
  nats_pid='' fake_envoy_pid='' fake_github_pid='' dispatch_pid='' dispatch_proxy_pid=''
  pg_delay_proxy_pid=''
  if [ -n "$stack_dir" ]; then
    rm -rf "${stack_dir:?}/nats-store" "${stack_dir:?}/web-dist" "${stack_dir:?}/tmp"
  fi
  stack_dir=''
}

admin_sql() { psql "$database_url" -X -q -v ON_ERROR_STOP=1 -c "$1" >/dev/null; }

# A stopped server can still have PostgreSQL sessions until its shutdown
# reaches the pools. Never test by killing database sessions: wait for the
# exact fixture database to be idle, or report that the stack did not stop.
clone_fixture_database() {
  local target=$1 source=$2 active second
  for second in $(seq 1 45); do
    active=$(psql "$database_url" -X -Atq -v ON_ERROR_STOP=1 \
      -c "select count(*) from pg_stat_activity where datname = '$source'") || return 1
    if [ "$active" = 0 ]; then
      admin_sql "create database $target template $source"
      return
    fi
    sleep 1
  done
  echo "fixture server for $source still has $active PostgreSQL sessions after stop" >&2
  return 1
}

# cleanup stops what the run started and prints the run's last line through lib/run-verdict.sh. A
# pass drops the run's databases and its work directory. A failure keeps the databases the run
# created, and names them, and keeps provenance.json, manifest.json and github-seed.json in the
# work directory; the logs are the evidence directory's. The cache stays either way.
cleanup() {
  local rc=$1
  local kept=()
  trap - EXIT INT TERM
  set +e
  stop_stack
  stop_pid "$dispatch_port_keeper_pid"
  if run_passed "$rc"; then
    [ -z "$cell_db" ] || admin_sql "drop database if exists $cell_db with (force)"
    [ -z "$read_db" ] || admin_sql "drop database if exists $read_db with (force)"
    [ -z "$prior_db" ] || admin_sql "drop database if exists $prior_db with (force)"
    [ -z "$seed_db" ] || admin_sql "drop database if exists $seed_db with (force)"
    [ -z "$work" ] || rm -rf "$work"
  elif [ -n "$work" ]; then
    rm -rf "${work:?}/bin" "${work:?}/base-git" "${work:?}/base-src" "${work:?}/prior-git" \
      "${work:?}/prior-src" "${work:?}/before-git" "${work:?}/before-src" "${work:?}/clients" \
      "${work:?}/pack" "${work:?}/downloads"
  fi
  if ! run_passed "$rc"; then
    [ -z "$seed_created" ] || kept+=("$seed_db")
    [ -z "$prior_created" ] || kept+=("$prior_db")
    [ -z "$read_created" ] || kept+=("$read_db")
    [ -z "$cell_created" ] || kept+=("$cell_db")
    [ "${#kept[@]}" -eq 0 ] || echo "the run's databases kept on the DATABASE_URL server: ${kept[*]}" >&2
  fi
  run_verdict "$rc" \
    "results many heads e2e: PASS in $((SECONDS - started))s (evidence: $evidence_root)" \
    "results many heads e2e: FAIL at $check after $((SECONDS - started))s${evidence_root:+ (evidence: $evidence_root)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "$database_url" ] ||
  fail "DATABASE_URL is required: it names a loopback PostgreSQL server this run creates databases on (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
for tool in go bun curl psql openssl python3 git tar jq nproc sha256sum base64; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
case "$database_url" in
  postgres://* | postgresql://*) ;;
  *) fail "DATABASE_URL must be a postgres:// or postgresql:// URL" ;;
esac
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run creates and drops databases there" || fail "$db_host"
[[ "$baseline" =~ ^[0-9a-f]{40}$ ]] || fail "RESULTS_MANY_HEADS_BASELINE=$baseline is not a 40-hex commit"
[[ "$prior" =~ ^[0-9a-f]{40}$ ]] || fail "RESULTS_MANY_HEADS_PRIOR=$prior is not a 40-hex commit"
[[ "$before" =~ ^[0-9a-f]{40}$ ]] || fail "RESULTS_MANY_HEADS_BEFORE=$before is not a 40-hex commit"
case "$pg_delay" in
  on | off) ;;
  *) fail "RESULTS_MANY_HEADS_PG_DELAY=$pg_delay is neither on nor off" ;;
esac
# An empty port is one the run holds once it starts; a set one is used as given.
port_problem=$(given_ports_problem "results many heads" "$dispatch_port" "$proxy_port" "$envoy_port" "$github_port" "$pg_proxy_port") ||
  fail "$port_problem; leave a port unset so the run holds one"
# The cells the run chooses (RESULTS_MANY_HEADS_CELLS, every cell where it is unset), each with
# its server, the seed it starts from and whether its server reads its database through the delay
# proxy; the driver refuses a name that chooses no cell.
cell_list=$(bun "$root/scripts/e2e/results-many-heads.ts" cells) ||
  fail "the driver could not list the cells RESULTS_MANY_HEADS_CELLS chooses (above)"
[ -n "$cell_list" ] || fail "the driver listed no cells"
mapfile -t cells <<<"$cell_list"
need_prior=''
need_prior_seed=''
need_before=''
# The head's cold read seeds the template of the cold read after expiry and sets the delay proxy's
# hold, so a run that chooses any delayed cell makes it.
need_read_seed=''
need_legacy_warm=''
need_old_attribution=''
for line in "${cells[@]}"; do
  read -r _ server template db <<<"$line"
  [ "$server" != prior ] || need_prior=1
  [ "$server" != before ] || need_before=1
  [ "$template" != prior ] || need_prior=1 need_prior_seed=1
  if [ "$template" = read ] || [ "$db" = delayed ]; then need_read_seed=1; fi
  [ "$template" != read ] || need_legacy_warm=1
  case "$line" in c9g-seeded-*) need_old_attribution=1 ;; esac
done
note "${#cells[@]} cells chosen${RESULTS_MANY_HEADS_CELLS:+ by RESULTS_MANY_HEADS_CELLS=$RESULTS_MANY_HEADS_CELLS}"
# The run's databases, named for this run alone, on the server DATABASE_URL names; the
# connection strings are rebuilt by lib/loopback-dsn.py and never printed.
run_tag=$(openssl rand -hex 4)
seed_db=results_many_heads_${run_tag}_seed
prior_db=results_many_heads_${run_tag}_prior
read_db=results_many_heads_${run_tag}_read
cell_db=results_many_heads_${run_tag}_cell
run_database_url seed_url DATABASE_URL "$database_url" "$seed_db" "this run creates and drops databases there" ||
  fail "$seed_url"
run_database_url prior_url DATABASE_URL "$database_url" "$prior_db" "this run creates and drops databases there" ||
  fail "$prior_url"
run_database_url read_url DATABASE_URL "$database_url" "$read_db" "this run creates and drops databases there" ||
  fail "$read_url"
run_database_url cell_url DATABASE_URL "$database_url" "$cell_db" "this run creates and drops databases there" ||
  fail "$cell_url"
note "database host $db_host (URL not printed); the run's databases are $seed_db, $prior_db, $read_db and $cell_db"
pass

# timed NAME FROM appends NAME and its seconds since FROM to timings.txt, which the timeouts of the
# script's rows of .github/e2e-scripts.json are set from: the builds apart from the cells.
timed() { echo "$1 $((SECONDS - $2))" >>"$evidence_root/timings.txt"; }

begin build
build_started=$SECONDS
work=$(mktemp -d "${TMPDIR:-/tmp}/results-many-heads.XXXXXXXX")
if [ -z "$evidence_root" ]; then
  evidence_root=$(mktemp -d "${TMPDIR:-/tmp}/results-many-heads-evidence.XXXXXXXX")
fi
mkdir -p "$evidence_root/cells" "$work/bin" "$work/clients" "$work/downloads" "$cache"
note "work directory $work; evidence directory $evidence_root; cache $cache"
head_commit=$(git -C "$root" rev-parse HEAD)
changed=$(git -C "$root" status --porcelain | wc -l)
head_bin=$work/bin/envoy-dispatch-head
base_bin=$work/bin/envoy-dispatch-base
prior_bin=$work/bin/envoy-dispatch-prior
before_bin=$work/bin/envoy-dispatch-before
go -C "$root/packages/envoy" build -tags testhooks -o "$head_bin" ./cmd/dispatch || fail "the head's ./cmd/dispatch did not build"
go -C "$root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
  fail "./internal/testnats/cmd/natsd did not build"
note "built the head's envoy-dispatch from $head_commit ($changed paths changed in the working copy)"
origin=$(git -C "$root" remote get-url origin) || fail "the checkout has no origin to fetch the named commits from"
toolchain=$(go -C "$root/packages/envoy" env GOVERSION GOOS GOARCH | tr '\n' '-') ||
  fail "go did not name its toolchain"
# build_commit LABEL COMMIT OUT puts the envoy-dispatch of COMMIT's packages/envoy at OUT, built
# with the testhooks tag that every test-launched server takes (a commit that names no such tag
# builds as without it): the cache's binary of that commit and toolchain where it holds one, or
# else a build of an archive of that tree, for which COMMIT is fetched by name into a repository of
# the run's own, so the checkout's own clone takes no object of it. A build is kept in the cache.
build_commit() {
  local label=$1 commit=$2 out=$3
  local cached=$cache/envoy-dispatch-testhooks-$commit-$toolchain
  if [ -x "$cached" ]; then
    cp "$cached" "$out" || fail "could not copy the $label's envoy-dispatch out of $cache"
    note "took the $label's envoy-dispatch $commit from $cache"
    return
  fi
  git init -q "$work/$label-git"
  git -C "$work/$label-git" remote add origin "$origin"
  git -C "$work/$label-git" fetch -q --depth 1 origin "$commit" ||
    fail "could not fetch the $label $commit from the checkout's origin"
  mkdir -p "$work/$label-src"
  git -C "$work/$label-git" archive "$commit" packages/envoy | tar -x -C "$work/$label-src" ||
    fail "could not take packages/envoy out of the $label $commit"
  go -C "$work/$label-src/packages/envoy" build -tags testhooks -o "$out" ./cmd/dispatch ||
    fail "the $label's ./cmd/dispatch did not build"
  if ! cp "$out" "$cached.$$" || ! mv "$cached.$$" "$cached"; then
    fail "could not keep the $label's envoy-dispatch in $cache"
  fi
}
build_commit base "$baseline" "$base_bin"
head_sha256=$(sha256sum "$head_bin" | cut -c1-64)
base_sha256=$(sha256sum "$base_bin" | cut -c1-64)
note "head envoy-dispatch $head_commit sha256 $head_sha256"
note "base envoy-dispatch $baseline sha256 $base_sha256"
servers=$(jq -n --arg head "$head_commit" --arg head_sha "$head_sha256" \
  --arg base "$baseline" --arg base_sha "$base_sha256" \
  '{head: {commit: $head, sha256: $head_sha, source: "this checkout"},
    base: {commit: $base, sha256: $base_sha, source: "fetched by name from the origin"}}')
if [ -n "$need_prior" ]; then
  build_commit prior "$prior" "$prior_bin"
  prior_sha256=$(sha256sum "$prior_bin" | cut -c1-64)
  note "prior envoy-dispatch $prior sha256 $prior_sha256"
  servers=$(jq --arg prior "$prior" --arg prior_sha "$prior_sha256" \
    '. + {prior: {commit: $prior, sha256: $prior_sha, source: "fetched by name from the origin"}}' <<<"$servers")
fi
if [ -n "$need_before" ]; then
  build_commit before "$before" "$before_bin"
  before_sha256=$(sha256sum "$before_bin" | cut -c1-64)
  note "before envoy-dispatch $before sha256 $before_sha256"
  servers=$(jq --arg before "$before" --arg before_sha "$before_sha256" \
    '. + {before: {commit: $before, sha256: $before_sha, source: "fetched by name from the origin"}}' <<<"$servers")
fi
timed build "$build_started"
pass

begin clients
clients_started=$SECONDS
released_list=$(bun "$root/scripts/e2e/results-many-heads.ts" released) ||
  fail "the driver could not list the released clients"
released=()
[ -z "$released_list" ] || mapfile -t released <<<"$released_list"
# unpack_client LABEL TARBALL unpacks one client package and checks it carries its command.
unpack_client() {
  mkdir -p "$work/clients/$1"
  tar -xzf "$2" -C "$work/clients/$1" || fail "could not unpack the $1 client"
  [ -x "$work/clients/$1/package/bin/dispatch" ] || fail "the $1 client holds no executable bin/dispatch"
}
# The packed client is kept in the cache, keyed by what the pack reads: this checkout's commit, its
# changes outside packages/envoy and scripts/e2e, which no client holds, and bun's version.
client_key=$(
  {
    git -C "$root" rev-parse HEAD
    bun --version
    git -C "$root" diff HEAD --binary -- . ':(exclude)packages/envoy' ':(exclude)scripts/e2e'
    # One sha256sum a file rather than xargs, whose arguments come from its input, which the start
    # scan of lib/start-settings.test.ts cannot read; the lines are the same, in the same order.
    git -C "$root" ls-files --others --exclude-standard -z -- . ':(exclude)packages/envoy' \
      ':(exclude)scripts/e2e' |
      (cd "$root" && while IFS= read -r -d '' file; do sha256sum -- "$file" || exit; done)
  } | sha256sum | cut -c1-64
) || fail "could not key the packed client"
packed=$cache/pi-envoy-$client_key.tgz
if [ -f "$packed" ]; then
  note "took the packed client from $cache"
else
  fresh=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$work/pack") ||
    fail "scripts/e2e/lib/pack-plugin.sh pi-envoy did not pack this checkout"
  if ! cp "$fresh" "$packed.$$" || ! mv "$packed.$$" "$packed"; then
    fail "could not keep the packed client in $cache"
  fi
fi
unpack_client head "$packed"
clients=$(jq -n \
  --arg dir "$work/clients/head/package" \
  --arg version "$(jq -r .version "$work/clients/head/package/package.json")" \
  --arg integrity "sha512-$(openssl dgst -sha512 -binary "$packed" | base64 -w0)" \
  '{head: {dir: $dir, version: $version, integrity: $integrity, source: "this checkout, packed by scripts/e2e/lib/pack-plugin.sh pi-envoy"}}')
note "client head: this checkout packed, version $(jq -r .head.version <<<"$clients")"
for label in "${released[@]}"; do
  curl -fsS --max-time 60 "$registry/@sjawhar%2fpi-envoy/$label" -o "$work/downloads/$label.json" ||
    fail "the registry did not answer for @sjawhar/pi-envoy $label"
  version=$(jq -r .version "$work/downloads/$label.json")
  tarball=$(jq -r .dist.tarball "$work/downloads/$label.json")
  integrity=$(jq -r .dist.integrity "$work/downloads/$label.json")
  curl -fsS --max-time 120 "$tarball" -o "$work/downloads/$label.tgz" ||
    fail "could not download @sjawhar/pi-envoy $version"
  got="sha512-$(openssl dgst -sha512 -binary "$work/downloads/$label.tgz" | base64 -w0)"
  [ "$got" = "$integrity" ] || fail "@sjawhar/pi-envoy $version's tarball is $got, its dist.integrity $integrity"
  unpack_client "$label" "$work/downloads/$label.tgz"
  clients=$(jq --arg label "$label" --arg dir "$work/clients/$label/package" --arg version "$version" \
    --arg integrity "$integrity" --arg source "$tarball" \
    '. + {($label): {dir: $dir, version: $version, integrity: $integrity, source: $source}}' <<<"$clients")
  note "client $label: @sjawhar/pi-envoy $version, integrity $integrity checked"
done
[ "${#released[@]}" -gt 0 ] || note "no chosen cell reads a released client, so none was downloaded"
jq -n --argjson clients "$clients" --argjson cpus "$(nproc)" --argjson servers "$servers" \
  '{servers: $servers, clients: $clients, cpus: $cpus}' >"$work/provenance.json"
cp "$work/provenance.json" "$evidence_root/provenance.json"
note "the runner has $(nproc) CPUs"
timed clients "$clients_started"
pass

begin identity
agent_token=$(openssl rand -hex 24)
app_pem=$(openssl genrsa 2048 2>/dev/null) || fail "could not generate the throwaway App key"
# The server's port is one for the whole run, so every stack's server, the seed's and each cell's,
# is the same URL: a keeper holds it from here to the end (keep_port, lib/rig.sh), and between two
# stacks it still listens and nothing answers, so every poll of it carries a timeout.
if [ -z "$dispatch_port" ]; then
  mkdir -p "$work/logs"
  evidence=$work
  keep_port dispatch_port_keeper dispatch_port
  dispatch_kept=yes
fi
dispatch_url=http://127.0.0.1:$dispatch_port
note "every stack's server serves $dispatch_url"
pass

# Where the processes of the stack that runs now listen, each set as its process reports its port:
# start_fakes sets the fakes' and NATS's, start_server the proxy's, start_pg_delay_proxy its own.
stack_nats_url=''
stack_envoy_port=''
stack_github_url=''
stack_proxy_url=''
stack_pg_proxy_port=''

# write_stack DIR writes DIR/stack.json, which names each URL of the stack known so far: the
# server's, NATS's and the fake GitHub's once start_fakes has run, the proxy's once start_server
# has started it, and the delay proxy's (pg_proxy_url) where the stack has one; and the server's
# log, the proxy's exchanges directory and the cell's directory.
write_stack() {
  local dir=$1 pg_proxy_url=''
  [ -z "$stack_pg_proxy_port" ] || pg_proxy_url=postgres://127.0.0.1:$stack_pg_proxy_port
  jq -n --arg dispatch "$dispatch_url" --arg proxy "$stack_proxy_url" --arg github "$stack_github_url" \
    --arg nats "$stack_nats_url" --arg pg_proxy "$pg_proxy_url" --arg log "$dir/logs/dispatch.log" \
    --arg exchanges "$dir/exchanges" --arg cell "$dir" \
    '{dispatch_url: $dispatch, proxy_url: $proxy, github_url: $github, nats_url: $nats,
      pg_proxy_url: $pg_proxy, server_log: $log, exchanges_dir: $exchanges, cell_dir: $cell}
     | with_entries(select(.value != ""))' >"$dir/stack.json"
}

# start_fakes DIR starts the first half of one cold stack, whose logs, exchanges and stack.json go
# under DIR: natsd, the fake Envoy and the fake GitHub (seeded with the case once the seed wrote
# it). The fake Envoy and the fake GitHub bind port 0 unless the run was given their ports, and
# each one's own line names the port it got (lib/report-port.sh). It writes stack.json, so a
# cell's steps before its server starts can reach the fakes.
start_fakes() {
  local dir=$1 port nats_address stack_github_port=$github_port
  local -a fixed=("$envoy_port" "$github_port" "$proxy_port" "$pg_proxy_port")
  [ -n "$dispatch_kept" ] || fixed+=("$dispatch_port")
  stack_dir=$dir
  evidence=$dir
  stack_envoy_port=$envoy_port stack_proxy_url='' stack_pg_proxy_port=''
  mkdir -p "$dir/logs" "$dir/exchanges" "$dir/web-dist" "$dir/tmp"
  for port in "${fixed[@]}"; do
    [ -n "$port" ] || continue
    port_answers "$port" && fail "something already answers on 127.0.0.1:$port"
  done
  start_process nats "$work/bin/natsd" -envoy-stream -p -1 -store_dir "$dir/nats-store"
  await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
    grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$dir/logs/nats.log"
  # The port is the kernel's pick (`-p -1`) and the address natsd's own, both read back from the
  # line the server logs once it listens.
  nats_address=$(report_address "$dir/logs/nats.log" 'Listening for client connections on ') ||
    fail "natsd logged no client address; see $dir/logs/nats.log"
  stack_nats_url=nats://$nats_address
  FAKE_ENVOY_PORT=$envoy_port start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
  if [ -z "$stack_envoy_port" ]; then
    await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to report its port" \
      reported_port "$dir/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:' stack_envoy_port
  fi
  await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to answer /healthz" \
    curl -fsS --max-time 2 "http://127.0.0.1:$stack_envoy_port/healthz"
  FAKE_GITHUB_PORT=$github_port start_process fake_github bun "$root/packages/dispatch/e2e/fake-github.ts"
  if [ -z "$stack_github_port" ]; then
    await_start fake_github "$fake_github_pid" 60 "the fake GitHub to report its port" \
      reported_port "$dir/logs/fake_github.log" 'fake github listener on 127\.0\.0\.1:' stack_github_port
  fi
  stack_github_url=http://127.0.0.1:$stack_github_port
  await_start fake_github "$fake_github_pid" 60 "the fake GitHub to answer /healthz" \
    curl -fsS --max-time 2 "$stack_github_url/healthz"
  if [ -f "$work/github-seed.json" ]; then
    curl -fsS --max-time 30 -X PUT -H 'Content-Type: application/json' \
      --data-binary @"$work/github-seed.json" "$stack_github_url/__fixture/repos" >/dev/null ||
      fail "the fake GitHub did not take the case's seed"
  fi
  write_stack "$dir"
}

# start_server DIR SERVER DATABASE [SETTING...] starts the second half of the stack start_fakes
# began under DIR: the server SERVER on the database whose connection string DATABASE holds, with
# the settings below and each NAME=value SETTING a cell names for its own server, and the proxy,
# which binds port 0 unless the run was given its port and names the port it got in its own line.
# It writes stack.json again, naming the proxy and the delay proxy, where the stack has one.
start_server() {
  local dir=$1 server=$2 db=$3 stack_proxy_port=$proxy_port
  local -a settings
  shift 3
  # The server gets this environment and nothing else, as verification-results.sh starts it: the
  # dev sign-in, an insecure cookie, the agent token minted for the run, and a throwaway App key
  # beside a fake client id, so every GitHub call it makes reaches the fake GitHub. The settings
  # reach it through the environment (start_with_settings, start_kept), so the database password,
  # the agent token and the App key are in no process's arguments, which every user of the machine
  # reads. On the held port it serves on a copy of the keeper's socket (DISPATCH_LISTEN_FD), whose
  # port DISPATCH_PORT names, and binds nothing.
  settings=(
    PATH="$PATH"
    TMPDIR="$dir/tmp"
    HOME=/nonexistent
    XDG_CACHE_HOME=/nonexistent
    XDG_CONFIG_HOME=/nonexistent
    XDG_DATA_HOME=/nonexistent
    DATABASE_URL="$db"
    DISPATCH_AGENT_TOKEN="$agent_token"
    DISPATCH_APP_CLIENT_ID=Iv1.e2efake
    DISPATCH_APP_PEM_B64="$app_pem"
    DISPATCH_DEV_SIGNIN=1
    DISPATCH_GITHUB_API_BASE="$stack_github_url"
    DISPATCH_IDENTITY=cookie
    DISPATCH_INSECURE_COOKIE=1
    DISPATCH_LISTEN_HOST=127.0.0.1
    DISPATCH_PORT="$dispatch_port"
    DISPATCH_SERVER_URL="$dispatch_url"
    DISPATCH_TEST_HOOKS=1
    DISPATCH_WEB_DIST="$dir/web-dist"
    ENVOY_ACCOUNT_TOKEN_FILE="$root/packages/dispatch/e2e/fake-listener-account-token"
    ENVOY_URL="http://127.0.0.1:$stack_envoy_port"
    NATS_URLS="$stack_nats_url"
  )
  if [ -n "$dispatch_kept" ]; then
    setting_flags "${settings[@]}" "$@"
    start_kept dispatch dispatch_port_keeper DISPATCH_LISTEN_FD "${setting_flags[@]}" -- "$server"
  else
    start_with_settings dispatch "${settings[@]}" "$@" -- "$server"
  fi
  await_start dispatch "$dispatch_pid" 120 "envoy-dispatch to answer /healthz" \
    curl -fsS --max-time 2 "$dispatch_url/healthz"
  RESULTS_MANY_HEADS_PROXY_PORT=$proxy_port RESULTS_MANY_HEADS_PROXY_UPSTREAM=$dispatch_url \
    RESULTS_MANY_HEADS_PROXY_DIR=$dir/exchanges \
    start_process dispatch_proxy bun "$root/scripts/e2e/results-many-heads-proxy.ts"
  if [ -z "$stack_proxy_port" ]; then
    await_start dispatch_proxy "$dispatch_proxy_pid" 60 "the capturing proxy to report its port" \
      reported_port "$dir/logs/dispatch_proxy.log" 'results-many-heads proxy on 127\.0\.0\.1:' stack_proxy_port
  fi
  await_start dispatch_proxy "$dispatch_proxy_pid" 60 "the capturing proxy to listen" port_answers "$stack_proxy_port"
  stack_proxy_url=http://127.0.0.1:$stack_proxy_port
  write_stack "$dir"
}

# start_pg_delay_proxy starts the delay proxy (lib/pg-delay-proxy.ts) of the stack start_fakes
# began, in front of the PostgreSQL server DATABASE_URL names, holding each chunk each way for the
# hold the head's cold read set. It binds port 0 unless the run was given its port, and its own
# line names the port it got, which stack_pg_proxy_port holds.
start_pg_delay_proxy() {
  stack_pg_proxy_port=$pg_proxy_port
  PG_DELAY_PROXY_PORT=${pg_proxy_port:-0} PG_DELAY_PROXY_HOLD_MS=$pg_hold_ms \
    PG_DELAY_PROXY_UPSTREAM_HOST=$pg_upstream_host PG_DELAY_PROXY_UPSTREAM_PORT=$pg_upstream_port \
    start_process pg_delay_proxy bun "$root/scripts/e2e/lib/pg-delay-proxy.ts"
  if [ -z "$stack_pg_proxy_port" ]; then
    await_start pg_delay_proxy "$pg_delay_proxy_pid" 60 "the delay proxy to report its port" \
      reported_port "$stack_dir/logs/pg_delay_proxy.log" 'pg delay proxy on 127\.0\.0\.1:' stack_pg_proxy_port
  fi
  await_start pg_delay_proxy "$pg_delay_proxy_pid" 60 "the delay proxy to listen" \
    port_answers "$stack_pg_proxy_port"
}

# start_stack DIR SERVER DATABASE [SETTING...] starts one whole cold stack, its server with the
# settings named.
start_stack() {
  start_fakes "$1"
  start_server "$@"
}

# driver ARG... runs results-many-heads.ts with the run's token, work and evidence directories, and
# the connection string driver_db holds, all through its environment.
driver_db=''
driver() {
  RESULTS_MANY_HEADS_AGENT_TOKEN=$agent_token \
    RESULTS_MANY_HEADS_DATABASE_URL=$driver_db \
    RESULTS_MANY_HEADS_WORK=$work \
    RESULTS_MANY_HEADS_EVIDENCE=$evidence_root \
    bun "$root/scripts/e2e/results-many-heads.ts" "$@"
}

begin seed
seed_started=$SECONDS
# The baseline seeds the case on an empty database it migrates; the head migrates each copy
# forward as it boots, as a release that rolls over the baseline's database does.
admin_sql "drop database if exists $seed_db with (force)" || fail "could not drop a database of an earlier run"
admin_sql "create database $seed_db" || fail "could not create the seed database $seed_db"
seed_created=1
start_stack "$evidence_root/seed" "$base_bin" "$seed_url"
driver_db=$seed_url
status=0
driver seed "$evidence_root/seed/stack.json" || status=$?
stop_stack
[ "$status" -eq 0 ] || fail "the seed stopped with status $status; see $evidence_root/seed/logs"
timed seed "$seed_started"
pass

if [ -n "$need_prior_seed" ]; then
  begin seed-prior
  prior_started=$SECONDS
  # The prior build migrates a copy of the baseline's seed forward and writes on it what the cells
  # that start from its writes read; the head migrates each copy of that as it boots.
  admin_sql "drop database if exists $prior_db with (force)" || fail "could not drop a database of an earlier run"
  clone_fixture_database "$prior_db" "$seed_db" || fail "could not copy the seeded database for the prior build"
  prior_created=1
  if [ -n "$need_old_attribution" ]; then
    start_stack "$evidence_root/seed-prior" "$prior_bin" "$prior_url"
    driver_db=$prior_url
    status=0
    driver seed-prior "$evidence_root/seed-prior/stack.json" || status=$?
    stop_stack
    [ "$status" -eq 0 ] || fail "the prior build's seed stopped with status $status; see $evidence_root/seed-prior/logs"
  fi
  timed seed-prior "$prior_started"
  pass
fi

if [ -n "$need_read_seed" ]; then
  begin seed-read
  read_started=$SECONDS
  # The head migrates a copy of the baseline's seed and makes one cold read of the main issue at
  # production's latency with no delay proxy: the template of the cold read after expiry, and the
  # read whose statement cost on this runner sets the proxy's hold (calibration.json). Its server
  # takes the far reconcile interval every head server of a cell takes (results-many-heads.ts,
  # farReconcileInterval), so no reconcile pass runs inside the read.
  admin_sql "drop database if exists $read_db with (force)" || fail "could not drop a database of an earlier run"
  clone_fixture_database "$read_db" "$seed_db" || fail "could not copy the seeded database for the head's cold read"
  read_created=1
  if [ -n "$need_legacy_warm" ]; then
    # The new GET cannot leave old discovery answers. Seed those real
    # pre-cutover records with the legacy reader before the candidate calibrates.
    start_stack "$evidence_root/seed-legacy-read" "$base_bin" "$read_url" DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=8760h
    driver_db=$read_url
    status=0
    driver seed-legacy-read "$evidence_root/seed-legacy-read/stack.json" || status=$?
    stop_stack
    [ "$status" -eq 0 ] || fail "the legacy warm read stopped with status $status; see $evidence_root/seed-legacy-read/logs"
  fi
  start_stack "$evidence_root/seed-read" "$head_bin" "$read_url" DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=8760h
  driver_db=$read_url
  status=0
  driver seed-read "$evidence_root/seed-read/stack.json" || status=$?
  stop_stack
  [ "$status" -eq 0 ] || fail "the head's cold read stopped with status $status; see $evidence_root/seed-read/logs"
  pg_hold_ms=$(jq -r .hold_ms "$work/calibration.json") || fail "could not read the delay proxy's hold from $work/calibration.json"
  [[ "$pg_hold_ms" =~ ^[0-9]+(\.[0-9]+)?$ ]] || fail "calibration.json names the hold '$pg_hold_ms'"
  # The proxy forwards to the address and port the server accepts this run's connections on.
  pg_upstream_host=$(psql "$database_url" -X -Atq -v ON_ERROR_STOP=1 -c 'select host(inet_server_addr())') ||
    fail "could not read the address of the PostgreSQL server DATABASE_URL names"
  pg_upstream_port=$(psql "$database_url" -X -Atq -v ON_ERROR_STOP=1 -c 'select inet_server_port()') ||
    fail "could not read the port of the PostgreSQL server DATABASE_URL names"
  [ -n "$pg_upstream_host" ] && [[ "$pg_upstream_port" =~ ^[1-9][0-9]*$ ]] ||
    fail "the PostgreSQL server DATABASE_URL names accepted this run on no TCP address and port"
  if [ "$pg_delay" = on ]; then
    note "the delay proxy holds each chunk $pg_hold_ms ms each way in front of $pg_upstream_host:$pg_upstream_port"
  else
    note "RESULTS_MANY_HEADS_PG_DELAY=off: each cold-read cell's server reads its database directly"
  fi
  timed seed-read "$read_started"
  pass
fi

driver_db=$cell_url
for line in "${cells[@]}"; do
  read -r id server template db <<<"$line"
  check=$id
  cell_started=$SECONDS
  case "$server" in
    base) bin=$base_bin ;;
    head) bin=$head_bin ;;
    prior) bin=$prior_bin ;;
    before) bin=$before_bin ;;
    *) fail "the driver names the server '$server' for cell $id" ;;
  esac
  case "$template" in
    base) from=$seed_db ;;
    prior) from=$prior_db ;;
    read) from=$read_db ;;
    *) fail "the driver names the seed '$template' for cell $id" ;;
  esac
  case "$db" in
    direct | delayed) ;;
    *) fail "the driver names the database path '$db' for cell $id" ;;
  esac
  admin_sql "drop database if exists $cell_db with (force)" || fail "could not drop the last cell's database"
  cell_created=''
  clone_fixture_database "$cell_db" "$from" || fail "could not copy the seeded database"
  cell_created=1
  dir=$evidence_root/cells/$id
  start_fakes "$dir"
  # The cell's steps before its server starts, the fake GitHub's and its database's, and the
  # settings its server takes of its own, one NAME=value a line.
  status=0
  settings=$(driver before "$id" "$dir/stack.json") || status=$?
  [ "$status" -eq 0 ] || fail "the driver's setup of cell $id stopped with status $status; see $dir"
  cell_settings=()
  [ -z "$settings" ] || mapfile -t cell_settings <<<"$settings"
  for setting in "${cell_settings[@]}"; do
    [[ "$setting" =~ ^DISPATCH_TEST_[A-Z_]+=[A-Za-z0-9.]+$ ]] ||
      fail "the driver names the setting '$setting' for cell $id"
  done
  server_db=$cell_url
  if [ "$db" = delayed ] && [ "$pg_delay" = on ]; then
    start_pg_delay_proxy
    # libpq and pgx each read the last value a connection string gives a keyword, so the server
    # reaches the cell's database through the proxy with every other keyword the string names.
    server_db="$cell_url host='127.0.0.1' port='$stack_pg_proxy_port'"
  fi
  start_server "$dir" "$bin" "$server_db" "${cell_settings[@]}"
  driver cell "$id" "$dir/stack.json" || status=$?
  kill -0 "$dispatch_pid" 2>/dev/null || note "envoy-dispatch exited during cell $id; see $dir/logs/dispatch.log"
  stop_stack
  [ "$status" -eq 0 ] || fail "the driver stopped in cell $id with status $status; see $dir"
  timed "cell $id" "$cell_started"
done

check=report
status=0
driver report || status=$?
case "$status" in
  0) ;;
  1) fail "a head cell failed, an oracle read failed, a control did not fail as it must, or a negative control did not fail (above)" ;;
  *) fail "the report stopped with status $status" ;;
esac
run_end
