#!/usr/bin/env bash
# The live proof that the default results read, `GET /api/v1/issues/{key}/results` as the packaged
# `dispatch results` command makes it, compares every open pull-request head of a large issue inside
# the client's 60 s bound, with no head, check or result left out, a failed GitHub read answered as
# not known, and each GitHub dependency fetched once in one read (comparisonReader,
# packages/envoy/internal/dispatch/api/results_comparison.go). scripts/e2e/docs/results-many-heads.md
# says what each cell proves and how it fails.
#
# It builds the real envoy-dispatch twice: from this checkout (the head), and from the baseline
# commit, which it fetches by name from the checkout's origin into a repository of the run's own and
# builds from an archive of its packages/envoy. The baseline is
# f6e969538d9747d457ad3cf40e39593b7e7e07c6, the last main before the results read fetched its
# historical commits' pull requests eight at a time: it reads them one at a time, so it is the read
# whose timeout the head repairs and whose undelayed answer is the oracle every head answer is held
# to. RESULTS_MANY_HEADS_BASELINE names another commit.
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
# A head cell's stack also runs the head's real Envoy listener on that NATS, with GitHub's webhooks
# and the CI copies on (packages/dispatch/e2e/run-github-listener.sh), and a webhook secret made for
# the run: the head build reads a check CI proves only from Dispatch's CI record, which its CI
# intake fills from those copies, so the driver records in the cell's database an activation of the
# CI lane dated long before the case's CI, and posts the case's CI runs to the listener as GitHub
# delivers them before the cell's reads, while the baseline lists the same runs at the fake GitHub.
# The driver beside this script (results-many-heads.ts) seeds the case once, on the baseline server,
# and runs and judges each cell; the cells are its `cells` list.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [RESULTS_MANY_HEADS_BASELINE=<commit>] [RESULTS_MANY_HEADS_EVIDENCE_DIR=<dir>] \
#     bash scripts/e2e/results-many-heads.sh
#
# DATABASE_URL is required and names a loopback PostgreSQL (127.0.0.1, localhost or ::1, as
# scripts/e2e/lib/loopback-dsn.py reads the DSN with libpq's own parser) whose role may create
# databases: the run creates two of its own there, the seeded one and each cell's copy, and drops
# both when it passes. The checkout needs `bun install --frozen-lockfile` run at its root, which the
# pack and the drivers read. RESULTS_MANY_HEADS_EVIDENCE_DIR (default a fresh directory under
# TMPDIR, kept and printed) receives the manifest, provenance.json, each cell's directory and the
# summary; the work directory, under TMPDIR, holds the binaries, the clients and the baseline's
# source, and is removed when the run passes. The server serves, in every stack, on one port a
# lib/held-port.py keeper holds for the whole run (DISPATCH_LISTEN_FD), and the proxy, the fake
# Envoy and the fake GitHub of each stack bind port 0 and report their own, so no fixed port can be
# held by a client socket of the run. RESULTS_MANY_HEADS_DISPATCH_PORT, RESULTS_MANY_HEADS_PROXY_PORT,
# RESULTS_MANY_HEADS_ENVOY_PORT and RESULTS_MANY_HEADS_GITHUB_PORT, when set, give ports to use as
# given, each refused when something already answers on it or when it lies inside the machine's
# ephemeral port range (lib/port-range.sh; a gVisor pod's is 16000-65535). The run
# exits non-zero when a head cell fails, an oracle read fails, or a negative control of cell 3 or
# cell 8 does not fail. No credential is printed: the agent token, the App key and the webhook
# secret are minted for the run and reach only its own processes.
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
database_url=${DATABASE_URL:-}
evidence_root=${RESULTS_MANY_HEADS_EVIDENCE_DIR:-}
dispatch_port=${RESULTS_MANY_HEADS_DISPATCH_PORT:-}
proxy_port=${RESULTS_MANY_HEADS_PROXY_PORT:-}
envoy_port=${RESULTS_MANY_HEADS_ENVOY_PORT:-}
github_port=${RESULTS_MANY_HEADS_GITHUB_PORT:-}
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
cell_db=''
# Set once the run has created that database, so a failure names only the databases it made.
seed_created=''
cell_created=''
stack_dir=''
nats_pid=''
fake_envoy_pid=''
fake_github_pid=''
listener_pid=''
dispatch_pid=''
dispatch_proxy_pid=''
# The keeper of the server's port (keep_port), when the run holds it; cleanup stops it last.
dispatch_port_keeper_pid=''
dispatch_kept=''

# stop_stack stops one cell's processes, the proxy first and NATS last, and drops what a cold
# start makes again (the NATS store, the empty web build and the server's TMPDIR).
stop_stack() {
  stop_pid "$dispatch_proxy_pid"
  stop_pid "$dispatch_pid"
  stop_pid "$listener_pid"
  stop_pid "$fake_github_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
  nats_pid='' fake_envoy_pid='' fake_github_pid='' listener_pid='' dispatch_pid='' dispatch_proxy_pid=''
  if [ -n "$stack_dir" ]; then
    rm -rf "${stack_dir:?}/nats-store" "${stack_dir:?}/web-dist" "${stack_dir:?}/tmp"
  fi
  stack_dir=''
}

admin_sql() { psql "$database_url" -X -q -v ON_ERROR_STOP=1 -c "$1" >/dev/null; }

# cleanup stops what the run started and prints the run's last line through lib/run-verdict.sh. A
# pass drops the run's two databases and its work directory. A failure keeps the databases the run
# created, and names them, and keeps provenance.json, manifest.json and github-seed.json in the
# work directory; the logs are the evidence directory's.
cleanup() {
  local rc=$1
  local kept=()
  trap - EXIT INT TERM
  set +e
  stop_stack
  stop_pid "$dispatch_port_keeper_pid"
  if run_passed "$rc"; then
    [ -z "$cell_db" ] || admin_sql "drop database if exists $cell_db with (force)"
    [ -z "$seed_db" ] || admin_sql "drop database if exists $seed_db with (force)"
    [ -z "$work" ] || rm -rf "$work"
  elif [ -n "$work" ]; then
    rm -rf "${work:?}/bin" "${work:?}/baseline-git" "${work:?}/baseline-src" "${work:?}/clients" \
      "${work:?}/pack" "${work:?}/downloads"
  fi
  if ! run_passed "$rc"; then
    [ -z "$seed_created" ] || kept+=("$seed_db")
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
# An empty port is one the run holds once it starts; a set one is used as given.
port_problem=$(given_ports_problem "results many heads" "$dispatch_port" "$proxy_port" "$envoy_port" "$github_port") ||
  fail "$port_problem; leave a port unset so the run holds one"
# The run's two databases, named for this run alone, on the server DATABASE_URL names; the
# connection strings are rebuilt by lib/loopback-dsn.py and never printed.
run_tag=$(openssl rand -hex 4)
seed_db=results_many_heads_${run_tag}_seed
cell_db=results_many_heads_${run_tag}_cell
run_database_url seed_url DATABASE_URL "$database_url" "$seed_db" "this run creates and drops databases there" ||
  fail "$seed_url"
run_database_url cell_url DATABASE_URL "$database_url" "$cell_db" "this run creates and drops databases there" ||
  fail "$cell_url"
note "database host $db_host (URL not printed); the run's databases are $seed_db and $cell_db"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/results-many-heads.XXXXXXXX")
if [ -z "$evidence_root" ]; then
  evidence_root=$(mktemp -d "${TMPDIR:-/tmp}/results-many-heads-evidence.XXXXXXXX")
fi
mkdir -p "$evidence_root/cells" "$work/bin" "$work/baseline-src" "$work/clients" "$work/downloads"
note "work directory $work; evidence directory $evidence_root"
head_commit=$(git -C "$root" rev-parse HEAD)
changed=$(git -C "$root" status --porcelain | wc -l)
head_bin=$work/bin/envoy-dispatch-head
base_bin=$work/bin/envoy-dispatch-base
go -C "$root/packages/envoy" build -tags testhooks -o "$head_bin" ./cmd/dispatch || fail "the head's ./cmd/dispatch did not build"
go -C "$root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
  fail "./internal/testnats/cmd/natsd did not build"
# run-github-listener.sh takes the fixturebuckets beside the listener it starts.
go -C "$root/packages/envoy" build -o "$work/bin/listener" ./cmd/listener ||
  fail "the head's ./cmd/listener did not build"
go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "./internal/testnats/cmd/fixturebuckets did not build"
note "built the head's envoy-dispatch and envoy-listener from $head_commit ($changed paths changed in the working copy)"
# The baseline is fetched by name into a repository of the run's own, so the checkout's own clone
# takes no object of it, and only its packages/envoy is taken out of it.
origin=$(git -C "$root" remote get-url origin) || fail "the checkout has no origin to fetch the baseline from"
git init -q "$work/baseline-git"
git -C "$work/baseline-git" remote add origin "$origin"
git -C "$work/baseline-git" fetch -q --depth 1 origin "$baseline" ||
  fail "could not fetch the baseline $baseline from the checkout's origin"
git -C "$work/baseline-git" archive "$baseline" packages/envoy | tar -x -C "$work/baseline-src" ||
  fail "could not take packages/envoy out of the baseline $baseline"
go -C "$work/baseline-src/packages/envoy" build -tags testhooks -o "$base_bin" ./cmd/dispatch ||
  fail "the baseline's ./cmd/dispatch did not build"
head_sha256=$(sha256sum "$head_bin" | cut -c1-64)
base_sha256=$(sha256sum "$base_bin" | cut -c1-64)
note "head envoy-dispatch $head_commit sha256 $head_sha256"
note "base envoy-dispatch $baseline sha256 $base_sha256"
pass

begin clients
mapfile -t released < <(bun "$root/scripts/e2e/results-many-heads.ts" released)
[ "${#released[@]}" -gt 0 ] || fail "the driver listed no released clients"
# unpack_client LABEL TARBALL unpacks one client package and checks it carries its command.
unpack_client() {
  mkdir -p "$work/clients/$1"
  tar -xzf "$2" -C "$work/clients/$1" || fail "could not unpack the $1 client"
  [ -x "$work/clients/$1/package/bin/dispatch" ] || fail "the $1 client holds no executable bin/dispatch"
}
packed=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$work/pack") ||
  fail "scripts/e2e/lib/pack-plugin.sh pi-envoy did not pack this checkout"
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
jq -n --argjson clients "$clients" --argjson cpus "$(nproc)" \
  --arg head "$head_commit" --arg head_sha "$head_sha256" \
  --arg base "$baseline" --arg base_sha "$base_sha256" \
  '{servers: {head: {commit: $head, sha256: $head_sha, source: "this checkout"},
               base: {commit: $base, sha256: $base_sha, source: "fetched by name from the origin"}},
    clients: $clients, cpus: $cpus}' >"$work/provenance.json"
cp "$work/provenance.json" "$evidence_root/provenance.json"
note "the runner has $(nproc) CPUs"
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
webhook_secret=$(openssl rand -hex 32)
dispatch_url=http://127.0.0.1:$dispatch_port
note "every stack's server serves $dispatch_url"
pass

# start_stack DIR SERVER DATABASE starts one cold stack whose logs, exchanges and stack.json go
# under DIR: natsd, the fake Envoy, the fake GitHub (seeded with the case once the seed wrote it),
# the server SERVER on the database whose connection string DATABASE holds, for the head server the
# head's real listener with the CI copies on, and the proxy. The fake Envoy, the fake GitHub and the
# proxy bind port 0 unless the run was given their ports, and each one's own line names the port it
# got (lib/report-port.sh); stack.json names them.
start_stack() {
  local dir=$1 server=$2 db=$3 port nats_address nats_url stack_envoy_port=$envoy_port
  local stack_github_port=$github_port stack_proxy_port=$proxy_port github_url proxy_url
  local listener_url='' listener_address
  local -a fixed=("$envoy_port" "$github_port" "$proxy_port") settings
  [ -n "$dispatch_kept" ] || fixed+=("$dispatch_port")
  stack_dir=$dir
  evidence=$dir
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
  nats_url=nats://$nats_address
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
  github_url=http://127.0.0.1:$stack_github_port
  await_start fake_github "$fake_github_pid" 60 "the fake GitHub to answer /healthz" \
    curl -fsS --max-time 2 "$github_url/healthz"
  if [ -f "$work/github-seed.json" ]; then
    curl -fsS --max-time 30 -X PUT -H 'Content-Type: application/json' \
      --data-binary @"$work/github-seed.json" "$github_url/__fixture/repos" >/dev/null ||
      fail "the fake GitHub did not take the case's seed"
  fi
  # The head's listener, before the server, as a deployment starts them: run-github-listener.sh
  # sweeps every other variable, provisions this NATS with the buckets a listener copies, and runs
  # it on a loopback port of the kernel's, with GitHub's webhooks and the CI copies on and the
  # run's webhook secret, which reaches it through its environment alone.
  if [ "$server" = "$head_bin" ]; then
    start_with_settings listener \
      PATH="$PATH" \
      TMPDIR="$dir/tmp" \
      DISPATCH_E2E_LISTENER_BIN="$work/bin/listener" \
      DISPATCH_E2E_NATS_URLS="$nats_url" \
      DISPATCH_E2E_GITHUB_WEBHOOK_SECRET="$webhook_secret" \
      -- bash "$root/packages/dispatch/e2e/run-github-listener.sh"
    await_start listener "$listener_pid" 60 "the listener to report its address" \
      grep -qE '"msg":"envoy-listener listening".*"addr":"127\.0\.0\.1:[0-9]+"' "$dir/logs/listener.log"
    listener_address=$(grep -m1 -oE '"addr":"127\.0\.0\.1:[0-9]+"' "$dir/logs/listener.log")
    listener_address=${listener_address#'"addr":"'}
    listener_url=http://${listener_address%'"'}
    await_start listener "$listener_pid" 60 "the listener's /healthz to report it healthy" \
      bash -c 'curl -fsS --max-time 2 "$1/healthz" | grep -qF "\"status\":\"healthy\""' _ "$listener_url"
  fi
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
    DISPATCH_GITHUB_API_BASE="$github_url"
    DISPATCH_IDENTITY=cookie
    DISPATCH_INSECURE_COOKIE=1
    DISPATCH_LISTEN_HOST=127.0.0.1
    DISPATCH_PORT="$dispatch_port"
    DISPATCH_SERVER_URL="$dispatch_url"
    DISPATCH_TEST_HOOKS=1
    DISPATCH_WEB_DIST="$dir/web-dist"
    ENVOY_ACCOUNT_TOKEN_FILE="$root/packages/dispatch/e2e/fake-listener-account-token"
    ENVOY_URL="http://127.0.0.1:$stack_envoy_port"
    NATS_URLS="$nats_url"
  )
  if [ -n "$dispatch_kept" ]; then
    setting_flags "${settings[@]}"
    start_kept dispatch dispatch_port_keeper DISPATCH_LISTEN_FD "${setting_flags[@]}" -- "$server"
  else
    start_with_settings dispatch "${settings[@]}" -- "$server"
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
  proxy_url=http://127.0.0.1:$stack_proxy_port
  jq -n --arg dispatch "$dispatch_url" --arg proxy "$proxy_url" --arg github "$github_url" \
    --arg nats "$nats_url" --arg listener "$listener_url" --arg log "$dir/logs/dispatch.log" \
    --arg exchanges "$dir/exchanges" --arg cell "$dir" \
    '{dispatch_url: $dispatch, proxy_url: $proxy, github_url: $github, nats_url: $nats,
      listener_url: $listener, server_log: $log, exchanges_dir: $exchanges, cell_dir: $cell}' >"$dir/stack.json"
}

# driver ARG... runs results-many-heads.ts with the run's token, webhook secret, work and evidence
# directories, and the connection string driver_db holds, all through its environment.
driver_db=''
driver() {
  RESULTS_MANY_HEADS_AGENT_TOKEN=$agent_token \
    RESULTS_MANY_HEADS_DATABASE_URL=$driver_db \
    RESULTS_MANY_HEADS_WEBHOOK_SECRET=$webhook_secret \
    RESULTS_MANY_HEADS_WORK=$work \
    RESULTS_MANY_HEADS_EVIDENCE=$evidence_root \
    bun "$root/scripts/e2e/results-many-heads.ts" "$@"
}

begin seed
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
pass

mapfile -t cells < <(bun "$root/scripts/e2e/results-many-heads.ts" cells)
[ "${#cells[@]}" -gt 0 ] || fail "the driver listed no cells"
driver_db=$cell_url
for line in "${cells[@]}"; do
  read -r id server <<<"$line"
  check=$id
  case "$server" in
    base) bin=$base_bin ;;
    head) bin=$head_bin ;;
    *) fail "the driver names the server '$server' for cell $id" ;;
  esac
  admin_sql "drop database if exists $cell_db with (force)" || fail "could not drop the last cell's database"
  cell_created=''
  admin_sql "create database $cell_db template $seed_db" || fail "could not copy the seeded database"
  cell_created=1
  start_stack "$evidence_root/cells/$id" "$bin" "$cell_url"
  status=0
  driver cell "$id" "$evidence_root/cells/$id/stack.json" || status=$?
  kill -0 "$dispatch_pid" 2>/dev/null || note "envoy-dispatch exited during cell $id; see $evidence_root/cells/$id/logs/dispatch.log"
  stop_stack
  [ "$status" -eq 0 ] || fail "the driver stopped in cell $id with status $status; see $evidence_root/cells/$id"
done

check=report
status=0
driver report || status=$?
case "$status" in
  0) ;;
  1) fail "a head cell failed, an oracle read failed, or a negative control did not fail (above)" ;;
  *) fail "the report stopped with status $status" ;;
esac
run_end
