#!/usr/bin/env bash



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
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/port-range.sh
. "$root/scripts/e2e/lib/port-range.sh"

baseline=${RESULTS_MANY_HEADS_BASELINE:-87434baede0a3a710905dbc369e2248b3bfe5cb0}
serial=f6e969538d9747d457ad3cf40e39593b7e7e07c6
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

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | FAKE_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

work=''
seed_db=''
stored_db=''
stored_created=''
before_db=''
before_created=''
prior_db=''
read_db=''
cell_db=''
seed_created=''
prior_created=''
read_created=''
cell_created=''
stack_dir=''
nats_pid=''
fake_envoy_pid=''
fake_github_pid=''
listener_pid=''
dispatch_pid=''
dispatch_proxy_pid=''
github_paths_pid=''
pg_delay_proxy_pid=''
pg_hold_ms=''
pg_upstream_host=''
pg_upstream_port=''
dispatch_port_keeper_pid=''
dispatch_kept=''

stop_stack() {
  stop_pid "$dispatch_proxy_pid"
  stop_pid "$github_paths_pid"
  github_paths_pid=''
  stop_pid "$dispatch_pid"
  stop_pid "$pg_delay_proxy_pid"
  stop_pid "$listener_pid"
  stop_pid "$fake_github_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
  nats_pid='' fake_envoy_pid='' fake_github_pid='' listener_pid='' dispatch_pid='' dispatch_proxy_pid=''
  pg_delay_proxy_pid=''
  if [ -n "$stack_dir" ]; then
    rm -rf "${stack_dir:?}/nats-store" "${stack_dir:?}/web-dist" "${stack_dir:?}/tmp"
  fi
  stack_dir=''
}

admin_sql() { psql "$database_url" -X -q -v ON_ERROR_STOP=1 -c "$1" >/dev/null; }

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
    [ -z "$before_db" ] || admin_sql "drop database if exists $before_db with (force)"
    [ -z "$seed_db" ] || admin_sql "drop database if exists $seed_db with (force)"
    [ -z "$stored_db" ] || admin_sql "drop database if exists $stored_db with (force)"
    [ -z "$work" ] || rm -rf "$work"
  elif [ -n "$work" ]; then
    rm -rf "${work:?}/bin" "${work:?}/base-git" "${work:?}/base-src" "${work:?}/prior-git" \
      "${work:?}/prior-src" "${work:?}/before-git" "${work:?}/before-src" "${work:?}/clients" \
      "${work:?}/pack" "${work:?}/downloads"
  fi
  if ! run_passed "$rc"; then
    [ -z "$seed_created" ] || kept+=("$seed_db")
    [ -z "$stored_created" ] || kept+=("$stored_db")
    [ -z "$prior_created" ] || kept+=("$prior_db")
    [ -z "$before_created" ] || kept+=("$before_db")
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
port_problem=$(given_ports_problem "results many heads" "$dispatch_port" "$proxy_port" "$envoy_port" "$github_port" "$pg_proxy_port") ||
  fail "$port_problem; leave a port unset so the run holds one"
cell_list=$(bun "$root/scripts/e2e/results-many-heads.ts" cells) ||
  fail "the driver could not list the cells RESULTS_MANY_HEADS_CELLS chooses (above)"
[ -n "$cell_list" ] || fail "the driver listed no cells"
mapfile -t cells <<<"$cell_list"
need_prior=''
need_prior_seed=''
need_before=''
need_serial=''
need_read_seed=''
need_stored_seed=''
for line in "${cells[@]}"; do
  read -r _ server template db <<<"$line"
  [ "$server" != prior ] || need_prior=1
  [ "$server" != before ] || need_before=1
  [ "$server" != serial ] || need_serial=1
  [ "$template" != prior ] || need_prior=1 need_prior_seed=1
  if [ "$template" = read ] || [ "$db" = delayed ] || [ "$db" = cold-history ]; then need_read_seed=1; fi
  [ "$template" != stored ] || need_stored_seed=1
done
note "${#cells[@]} cells chosen${RESULTS_MANY_HEADS_CELLS:+ by RESULTS_MANY_HEADS_CELLS=$RESULTS_MANY_HEADS_CELLS}"
run_tag=$(openssl rand -hex 4)
seed_db=results_many_heads_${run_tag}_seed
prior_db=results_many_heads_${run_tag}_prior
before_db=results_many_heads_${run_tag}_before
read_db=results_many_heads_${run_tag}_read
cell_db=results_many_heads_${run_tag}_cell
stored_db=results_many_heads_${run_tag}_stored
run_database_url stored_url DATABASE_URL "$database_url" "$stored_db" "this run creates and drops databases there" ||
  fail "$stored_url"
run_database_url seed_url DATABASE_URL "$database_url" "$seed_db" "this run creates and drops databases there" ||
  fail "$seed_url"
run_database_url prior_url DATABASE_URL "$database_url" "$prior_db" "this run creates and drops databases there" ||
  fail "$prior_url"
run_database_url before_url DATABASE_URL "$database_url" "$before_db" "this run creates and drops databases there" ||
  fail "$before_url"
run_database_url read_url DATABASE_URL "$database_url" "$read_db" "this run creates and drops databases there" ||
  fail "$read_url"
run_database_url cell_url DATABASE_URL "$database_url" "$cell_db" "this run creates and drops databases there" ||
  fail "$cell_url"
note "database host $db_host (URL not printed); the run's databases are $seed_db, $prior_db, $read_db and $cell_db"
pass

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
serial_bin=$work/bin/envoy-dispatch-serial
go -C "$root/packages/envoy" build -tags testhooks -o "$head_bin" ./cmd/dispatch || fail "the head's ./cmd/dispatch did not build"
go -C "$root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
  fail "./internal/testnats/cmd/natsd did not build"
go -C "$root/packages/envoy" build -o "$work/bin/listener" ./cmd/listener ||
  fail "the head's ./cmd/listener did not build"
go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "./internal/testnats/cmd/fixturebuckets did not build"
note "built the head's envoy-dispatch and envoy-listener from $head_commit ($changed paths changed in the working copy)"
origin=$(git -C "$root" remote get-url origin) || fail "the checkout has no origin to fetch the named commits from"
toolchain=$(go -C "$root/packages/envoy" env GOVERSION GOOS GOARCH | tr '\n' '-') ||
  fail "go did not name its toolchain"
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
if [ -n "$need_serial" ]; then
  build_commit serial "$serial" "$serial_bin"
  serial_sha256=$(sha256sum "$serial_bin" | cut -c1-64)
  servers=$(jq --arg serial "$serial" --arg sha "$serial_sha256" \
    '. + {serial: {commit: $serial, sha256: $sha, source: "fetched by name from the origin"}}' <<<"$servers")
fi
timed build "$build_started"
pass

begin clients
clients_started=$SECONDS
released_list=$(bun "$root/scripts/e2e/results-many-heads.ts" released) ||
  fail "the driver could not list the released clients"
released=()
[ -z "$released_list" ] || mapfile -t released <<<"$released_list"
unpack_client() {
  mkdir -p "$work/clients/$1"
  tar -xzf "$2" -C "$work/clients/$1" || fail "could not unpack the $1 client"
  [ -x "$work/clients/$1/package/bin/dispatch" ] || fail "the $1 client holds no executable bin/dispatch"
}
client_key=$(
  {
    git -C "$root" rev-parse HEAD
    bun --version
    git -C "$root" diff HEAD --binary -- . ':(exclude)packages/envoy' ':(exclude)scripts/e2e'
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

stack_nats_url=''
stack_envoy_port=''
stack_github_url=''
stack_github_sends=''
stack_proxy_url=''
stack_pg_proxy_port=''
stack_listener_url=''

write_stack() {
  local dir=$1 pg_proxy_url=''
  [ -z "$stack_pg_proxy_port" ] || pg_proxy_url=postgres://127.0.0.1:$stack_pg_proxy_port
  jq -n --arg dispatch "$dispatch_url" --arg proxy "$stack_proxy_url" --arg github "$stack_github_url" \
    --arg nats "$stack_nats_url" --arg listener "$stack_listener_url" --arg pg_proxy "$pg_proxy_url" \
    --arg log "$dir/logs/dispatch.log" --arg exchanges "$dir/exchanges" --arg cell "$dir" \
    --arg github_sends "$stack_github_sends" \
    '{dispatch_url: $dispatch, proxy_url: $proxy, github_url: $github, nats_url: $nats,
      listener_url: $listener, pg_proxy_url: $pg_proxy, server_log: $log, exchanges_dir: $exchanges,
      github_sends_file: $github_sends, cell_dir: $cell}
     | with_entries(select(.value != ""))' >"$dir/stack.json"
}

start_fakes() {
  local dir=$1 port nats_address stack_github_port=$github_port
  local -a fixed=("$envoy_port" "$github_port" "$proxy_port" "$pg_proxy_port")
  [ -n "$dispatch_kept" ] || fixed+=("$dispatch_port")
  stack_dir=$dir
  evidence=$dir
  stack_envoy_port=$envoy_port stack_proxy_url='' stack_pg_proxy_port='' stack_listener_url=''
  stack_github_sends=''
  mkdir -p "$dir/logs" "$dir/exchanges" "$dir/web-dist" "$dir/tmp"
  for port in "${fixed[@]}"; do
    [ -n "$port" ] || continue
    port_answers "$port" && fail "something already answers on 127.0.0.1:$port"
  done
  start_process nats "$work/bin/natsd" -envoy-stream -p -1 -store_dir "$dir/nats-store"
  await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
    grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$dir/logs/nats.log"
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

start_server() {
  local dir=$1 server=$2 db=$3 stack_proxy_port=$proxy_port listener_address
  local github_api_base=${stack_github_api_base:-$stack_github_url}
  local -a settings
  shift 3
  if [ "$server" = "$head_bin" ]; then
    start_with_settings listener \
      PATH="$PATH" \
      TMPDIR="$dir/tmp" \
      DISPATCH_E2E_LISTENER_BIN="$work/bin/listener" \
      DISPATCH_E2E_NATS_URLS="$stack_nats_url" \
      DISPATCH_E2E_GITHUB_WEBHOOK_SECRET="$webhook_secret" \
      -- bash "$root/packages/dispatch/e2e/run-github-listener.sh"
    await_start listener "$listener_pid" 60 "the listener to report its address" \
      grep -qE '"msg":"envoy-listener listening".*"addr":"127\.0\.0\.1:[0-9]+"' "$dir/logs/listener.log"
    listener_address=$(grep -m1 -oE '"addr":"127\.0\.0\.1:[0-9]+"' "$dir/logs/listener.log")
    listener_address=${listener_address#'"addr":"'}
    stack_listener_url=http://${listener_address%'"'}
    await_start listener "$listener_pid" 60 "the listener's /healthz to report it healthy" \
      bash -c 'curl -fsS --max-time 2 "$1/healthz" | grep -qF "\"status\":\"healthy\""' _ "$stack_listener_url"
  fi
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
    DISPATCH_GITHUB_API_BASE="$github_api_base"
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

start_stack() {
  start_fakes "$1"
  start_server "$@"
}

driver_db=''
driver() {
  RESULTS_MANY_HEADS_AGENT_TOKEN=$agent_token \
    RESULTS_MANY_HEADS_DISPATCH_BIN=$head_bin \
    RESULTS_MANY_HEADS_APP_KEY=$app_pem \
    RESULTS_MANY_HEADS_DATABASE_URL=$driver_db \
    RESULTS_MANY_HEADS_WEBHOOK_SECRET=$webhook_secret \
    RESULTS_MANY_HEADS_WORK=$work \
    RESULTS_MANY_HEADS_EVIDENCE=$evidence_root \
    bun "$root/scripts/e2e/results-many-heads.ts" "$@"
}

begin seed
seed_started=$SECONDS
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

if [ -n "$need_stored_seed" ]; then
  begin seed-stored
  stored_started=$SECONDS
  admin_sql "create database $stored_db" || fail "could not create the stored seed database"
  stored_created=1
  start_stack "$evidence_root/seed-stored" "$head_bin" "$stored_url" DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=8760h
  driver_db=$stored_url
  driver seed-stored "$evidence_root/seed-stored/stack.json" || fail "the stored seed stopped"
  stop_stack
  timed seed-stored "$stored_started"
  pass
fi

if [ -n "$need_prior_seed" ]; then
  begin seed-prior
  prior_started=$SECONDS
  admin_sql "drop database if exists $prior_db with (force)" || fail "could not drop a database of an earlier run"
  admin_sql "create database $prior_db" || fail "could not create a database for the prior build's own migrations"
  prior_created=1
  start_stack "$evidence_root/seed-prior" "$prior_bin" "$prior_url"
  driver_db=$prior_url
  status=0
  driver seed-prior "$evidence_root/seed-prior/stack.json" || status=$?
  stop_stack
  [ "$status" -eq 0 ] || fail "the prior build's seed stopped with status $status; see $evidence_root/seed-prior/logs"
  timed seed-prior "$prior_started"
  pass
fi

if [ -n "$need_before" ]; then
  begin seed-before
  before_started=$SECONDS
  admin_sql "create database $before_db" || fail "could not create a database for the before build's own migrations"
  before_created=1
  start_stack "$evidence_root/seed-before" "$before_bin" "$before_url"
  driver_db=$before_url
  driver seed-before "$evidence_root/seed-before/stack.json" || fail "the before build's seed stopped"
  stop_stack
  timed seed-before "$before_started"
  pass
fi

if [ -n "$need_read_seed" ]; then
  begin seed-read
  read_started=$SECONDS
  admin_sql "drop database if exists $read_db with (force)" || fail "could not drop a database of an earlier run"
  admin_sql "create database $read_db template $seed_db" || fail "could not copy the seeded database for the head's cold read"
  read_created=1
  start_stack "$evidence_root/seed-read" "$head_bin" "$read_url" DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=8760h
  driver_db=$read_url
  status=0
  driver seed-read "$evidence_root/seed-read/stack.json" || status=$?
  stop_stack
  [ "$status" -eq 0 ] || fail "the head's cold read stopped with status $status; see $evidence_root/seed-read/logs"
  pg_hold_ms=$(jq -r .hold_ms "$work/calibration.json") || fail "could not read the delay proxy's hold from $work/calibration.json"
  [[ "$pg_hold_ms" =~ ^[0-9]+(\.[0-9]+)?$ ]] || fail "calibration.json names the hold '$pg_hold_ms'"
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
    serial) bin=$serial_bin ;;
    *) fail "the driver names the server '$server' for cell $id" ;;
  esac
  case "$template" in
    base) from=$seed_db ;;
    prior) from=$prior_db ;;
    before) from=$before_db ;;
    read) from=$read_db ;;
    stored) from=$stored_db ;;
    *) fail "the driver names the seed '$template' for cell $id" ;;
  esac
  case "$db" in
    direct | delayed | cold-history) ;;
    *) fail "the driver names the database path '$db' for cell $id" ;;
  esac
  admin_sql "drop database if exists $cell_db with (force)" || fail "could not drop the last cell's database"
  cell_created=''
  admin_sql "create database $cell_db template $from" || fail "could not copy the seeded database"
  cell_created=1
  dir=$evidence_root/cells/$id
  if [ "$db" = cold-history ]; then
    start_stack "$dir/keyed-seed" "$head_bin" "$cell_url" DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=8760h
    driver seed-cold-history "$dir/keyed-seed/stack.json" || fail "the keyed seed stopped; see $dir/keyed-seed"
    stop_stack
    start_stack "$dir/keyless-seed" "$head_bin" "$cell_url" DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=8760h \
      DISPATCH_APP_CLIENT_ID= DISPATCH_APP_PEM_B64=
    driver record-cold-misses "$dir/keyless-seed/stack.json" || fail "the keyless record stopped; see $dir/keyless-seed"
    stop_stack
  fi
  case "$id" in
    c9508-unrecorded-pull | c9508-unrecorded-pull-baseline)
      start_stack "$dir/keyless-seed" "$bin" "$cell_url" DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=8760h \
        DISPATCH_APP_CLIENT_ID= DISPATCH_APP_PEM_B64=
      driver seed-unrecorded-pull "$dir/keyless-seed/stack.json" || fail "the keyless seed stopped; see $dir/keyless-seed"
      stop_stack
      ;;
  esac
  start_fakes "$dir"
  status=0
  settings=$(driver before "$id" "$dir/stack.json") || status=$?
  [ "$status" -eq 0 ] || fail "the driver's setup of cell $id stopped with status $status; see $dir"
  cell_settings=()
  [ -z "$settings" ] || mapfile -t cell_settings <<<"$settings"
  for setting in "${cell_settings[@]}"; do
    [[ "$setting" =~ ^DISPATCH_TEST_[A-Z_]+=[A-Za-z0-9._]+$ ]] ||
      fail "the driver names the setting '$setting' for cell $id"
  done
  server_db=$cell_url
  if { [ "$db" = delayed ] || [ "$db" = cold-history ]; } && [ "$pg_delay" = on ]; then
    start_pg_delay_proxy
    server_db="$cell_url host='127.0.0.1' port='$stack_pg_proxy_port'"
  fi
  stack_github_api_base=''
  if [ "$db" = cold-history ]; then
    stack_github_sends=$dir/github-sends.txt
    start_process github_paths bun "$root/scripts/e2e/results-many-heads.ts" github-paths \
      "$stack_github_url" "$stack_github_sends"
    await_start github_paths "$github_paths_pid" 60 "the GitHub path proxy to report its port" \
      reported_port "$dir/logs/github_paths.log" 'results-many-heads GitHub proxy on 127\.0\.0\.1:' github_capture_port
    stack_github_api_base=http://127.0.0.1:$github_capture_port
  fi
  start_server "$dir" "$bin" "$server_db" "${cell_settings[@]}"
  stack_github_api_base=''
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
