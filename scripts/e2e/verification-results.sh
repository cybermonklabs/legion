#!/usr/bin/env bash





set -euo pipefail

if [ "${1:-}" = --bundle ]; then
  out=${2:?name the bundle output directory}
  mkdir -p "$out/testdata"
  bun build --target=bun --format=esm --entry-naming='[name].[ext]' --outdir="$out" \
    scripts/e2e/verification-results.ts \
    packages/dispatch/e2e/fake-envoy.ts packages/dispatch/e2e/fake-github.ts packages/dispatch/e2e/fake-broker.ts
  cp -- scripts/e2e/testdata/quoted-metadata-neutral.json "$out/testdata/"
  cp -R -- packages/dispatch/e2e/testdata/github-provider "$out/testdata/"
  exit
fi

root=${TEST_SRCDIR:+$TEST_SRCDIR/_main}
root=${root:-$(cd "$(dirname "$0")/../.." && pwd)}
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

dispatch_bin=${DISPATCH_BIN:-}
dispatch_cli=${VERIFICATION_RESULTS_E2E_DISPATCH_CLI:-}
cases=${VERIFICATION_RESULTS_E2E_CASES:-}
database_url=${DATABASE_URL:-}
dispatch_port=${VERIFICATION_RESULTS_E2E_DISPATCH_PORT:-}
envoy_port=${VERIFICATION_RESULTS_E2E_ENVOY_PORT:-}
github_port=${VERIFICATION_RESULTS_E2E_GITHUB_PORT:-}
nats_bin=''
driver=$root/scripts/e2e/verification-results.ts
fake_envoy=$root/packages/dispatch/e2e/fake-envoy.ts
fake_github=$root/packages/dispatch/e2e/fake-github.ts
if [ -n "${TEST_SRCDIR:-}" ]; then
  database_url=${LEGION_TEST_PG_DSN:?the Bazel proof needs its PostgreSQL service}
  export DATABASE_URL=$database_url
  dispatch_bin=$TEST_SRCDIR/${VERIFICATION_RESULTS_DISPATCH_RUNFILE:?}
  dispatch_cli=$TEST_SRCDIR/${VERIFICATION_RESULTS_CLI_RUNFILE:?}
  nats_bin=$TEST_SRCDIR/${VERIFICATION_RESULTS_NATSD_RUNFILE:?}
  bundle=$TEST_SRCDIR/${VERIFICATION_RESULTS_BUNDLE_RUNFILE:?}
  driver=$bundle/verification-results.js
  fake_envoy=$bundle/fake-envoy.js
  fake_github=$bundle/fake-github.js
  dispatch_broker_program=$bundle/fake-broker.js
  [ -x "$nats_bin" ] || fail "the declared natsd is not executable"
fi

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | FAKE_* | AGENT_SECRETS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-broker.sh
. "$root/scripts/e2e/lib/dispatch-broker.sh"

work=''
nats_pid=''
fake_envoy_pid=''
fake_github_pid=''
dispatch_pid=''

cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  signal_group "$dispatch_pid" KILL
  stop_pid "$dispatch_pid"
  stop_pid "$fake_github_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
  stop_pid "$dispatch_broker_pid"
  if [ -n "$work" ]; then
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin" "${work:?}/nats-store"
    fi
  fi
  run_verdict "$rc" \
    "verification results e2e: PASS in $((SECONDS - started))s" \
    "verification results e2e: FAIL at $check after $((SECONDS - started))s${work:+ (logs: $work)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "$database_url" ] ||
  fail "DATABASE_URL is required: it names a loopback PostgreSQL database this run resets (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
if [ -z "$nats_bin" ]; then
  command -v go >/dev/null || fail "go is not on PATH"
fi
for tool in bun curl psql openssl python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done

case "$database_url" in
  postgres://* | postgresql://*) ;;
  *) fail "DATABASE_URL must be a postgres:// or postgresql:// URL" ;;
esac
db_host=''
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" || fail "$db_host"
if [ -n "$dispatch_bin" ]; then
  [ -x "$dispatch_bin" ] || fail "DISPATCH_BIN=$dispatch_bin is not an executable file"
fi
if [ -n "$dispatch_cli" ]; then
  if [ ! -f "$dispatch_cli" ] || [ ! -r "$dispatch_cli" ]; then
    fail "VERIFICATION_RESULTS_E2E_DISPATCH_CLI=$dispatch_cli is not a readable file"
  fi
  dispatch_cli=$(cd "$(dirname "$dispatch_cli")" && pwd)/$(basename "$dispatch_cli")
fi
port_problem=$(given_ports_problem "verification results" "$dispatch_port" "$envoy_port" "$github_port") ||
  fail "$port_problem; leave a port unset so the run holds one"
note "database host $db_host (URL not printed)"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/verification-results.XXXXXXXX")
evidence=$work
note "work directory $work"
mkdir -p "$work/bin" "$work/web-dist" "$work/logs"
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/dispatchd-test
  go -C "$root/packages/envoy" build -tags testhooks -o "$dispatch_bin" ./cmd/dispatch || fail "./cmd/dispatch did not build"
  note "built dispatchd-test (-tags testhooks) from $root/packages/envoy"
else
  note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
fi
if [ -z "$nats_bin" ]; then
  nats_bin=$work/bin/natsd
  go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$nats_bin" ./internal/testnats/cmd/natsd ||
    fail "./internal/testnats/cmd/natsd did not build"
fi
pass

begin reset-database
empty_public_schema "$database_url" || fail "could not empty the database's public schema"
pass

begin broker
if [ -n "${TEST_SRCDIR:-}" ]; then
  bun_bin=$(command -v bun) || fail "the Bazel proof's tools put no bun on PATH"
else
  bun_bin=$(pinned_bun "the run starts this checkout's fake secrets broker, packages/dispatch/e2e/fake-broker.ts, on it") || exit 1
fi
dispatch_broker_start
pass

begin nats
start_process nats "$nats_bin" -envoy-stream -p -1 -store_dir "$work/nats-store"
await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
  grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$work/logs/nats.log"
nats_address=$(report_address "$work/logs/nats.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address; see $work/logs/nats.log"
nats_url=nats://$nats_address
note "JetStream on $nats_url"
pass

begin fake-envoy
FAKE_ENVOY_PORT=$envoy_port start_process fake_envoy bun "$fake_envoy"
if [ -z "$envoy_port" ]; then
  await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to report its port" \
    reported_port "$work/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:' envoy_port
fi
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$envoy_port/healthz"
note "fake Envoy listener on http://127.0.0.1:$envoy_port"
pass

begin fake-github
FAKE_GITHUB_PORT=$github_port start_process fake_github bun "$fake_github"
if [ -z "$github_port" ]; then
  await_start fake_github "$fake_github_pid" 60 "the fake GitHub to report its port" \
    reported_port "$work/logs/fake_github.log" 'fake github listener on 127\.0\.0\.1:' github_port
fi
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$github_port/healthz"
github_url=http://127.0.0.1:$github_port
note "fake GitHub on $github_url"
pass

begin dispatch
agent_token=$(openssl rand -hex 24)
app_pem=$(openssl genrsa 2048 2>/dev/null) || fail "could not generate the throwaway App key"
verification_settings=(
  PATH="$PATH"
  TMPDIR="$work"
  HOME=/nonexistent
  XDG_CACHE_HOME=/nonexistent
  XDG_CONFIG_HOME=/nonexistent
  XDG_DATA_HOME=/nonexistent
  DATABASE_URL="$database_url"
  DISPATCH_AGENT_TOKEN="$agent_token"
  DISPATCH_APP_CLIENT_ID=Iv1.e2efake
  DISPATCH_APP_PEM_B64="$app_pem"
  DISPATCH_DEV_SIGNIN=1
  DISPATCH_GITHUB_API_BASE="$github_url"
  DISPATCH_IDENTITY=cookie
  DISPATCH_INSECURE_COOKIE=1
  DISPATCH_LISTEN_HOST=127.0.0.1
  DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=250ms
  DISPATCH_TEST_HOOKS=1
  DISPATCH_TEST_RECONCILE_AT_START=1
  DISPATCH_WEB_DIST="$work/web-dist"
  ENVOY_ACCOUNT_TOKEN_FILE="$root/packages/dispatch/e2e/fake-listener-account-token"
  ENVOY_URL="http://127.0.0.1:$envoy_port"
  NATS_URLS="$nats_url"
  ENVOY_MACHINE_ID=dispatch-local
)
if [ -z "$dispatch_port" ]; then
  setting_flags "${verification_settings[@]}"
  start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- \
    env "${dispatch_broker_dispatch_env[@]}" "$dispatch_bin"
else
  start_with_settings dispatch "${verification_settings[@]}" \
    DISPATCH_PORT="$dispatch_port" DISPATCH_SERVER_URL="http://127.0.0.1:$dispatch_port" -- \
    env "${dispatch_broker_dispatch_env[@]}" "$dispatch_bin"
fi
dispatch_url=http://127.0.0.1:$dispatch_port
await_start dispatch "$dispatch_pid" 60 "envoy-dispatch to answer /healthz" \
  curl -fsS --max-time 2 "$dispatch_url/healthz"
note "envoy-dispatch on $dispatch_url, NATS on, delivery intake reading $nats_url, delivery reconcile every 250ms"
pass

check=cases
status=0
VERIFICATION_RESULTS_E2E_AGENT_TOKEN=$agent_token \
  VERIFICATION_RESULTS_E2E_CASES=$cases \
  VERIFICATION_RESULTS_E2E_DATABASE_URL=$database_url \
  VERIFICATION_RESULTS_E2E_DISPATCH_CLI=$dispatch_cli \
  env "${dispatch_broker_daemon_env[@]}" \
    bun "$driver" "$dispatch_url" "$nats_url" "$github_url" ||
  status=$?
kill -0 "$dispatch_pid" 2>/dev/null || fail "envoy-dispatch exited during the run; see $work/logs/dispatch.log"
case "$status" in
  0) ;;
  1) fail "a case failed, or VERIFICATION_RESULTS_E2E_CASES named no case of the driver (above)" ;;
  *) fail "the driver stopped before its cases (status $status)" ;;
esac
run_end
