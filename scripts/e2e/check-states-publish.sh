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

dispatch_bin=${DISPATCH_BIN:-}
database_url=${DATABASE_URL:-}
cases=${CHECK_STATES_PUBLISH_E2E_CASES:-}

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
    "check states publish e2e: PASS in $((SECONDS - started))s" \
    "check states publish e2e: FAIL at $check after $((SECONDS - started))s${work:+ (logs: $work)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "$database_url" ] ||
  fail "DATABASE_URL is required: it names a loopback PostgreSQL database this run resets (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
for tool in go bun curl psql openssl python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
case "$database_url" in
  postgres://* | postgresql://*) ;;
  *) fail "DATABASE_URL must be a postgres:// or postgresql:// URL" ;;
esac
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" || fail "$db_host"
if [ -n "$dispatch_bin" ]; then
  [ -x "$dispatch_bin" ] || fail "DISPATCH_BIN=$dispatch_bin is not an executable file"
fi
note "database host $db_host (URL not printed); cases ${cases:-all}"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/check-states-publish.XXXXXXXX")
evidence=$work
note "work directory $work"
mkdir -p "$work/bin" "$work/web-dist" "$work/logs"
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/envoy-dispatch
  go -C "$root/packages/envoy" build -tags testhooks -o "$dispatch_bin" ./cmd/dispatch || fail "./cmd/dispatch did not build"
  note "built envoy-dispatch from $root/packages/envoy"
else
  note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
fi
go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
  fail "./internal/testnats/cmd/natsd did not build"
go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "./internal/testnats/cmd/fixturebuckets did not build"
pass

begin reset-database
empty_public_schema "$database_url" || fail "could not empty the database's public schema"
pass

begin broker
bun_bin=$(pinned_bun "the run starts this checkout's fake secrets broker, packages/dispatch/e2e/fake-broker.ts, on it") || exit 1
dispatch_broker_start
pass

begin nats
start_process nats "$work/bin/natsd" -envoy-stream -p -1 -store_dir "$work/nats-store"
await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
  grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$work/logs/nats.log"
nats_address=$(report_address "$work/logs/nats.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address; see $work/logs/nats.log"
nats_url=nats://$nats_address
provision_fixture_buckets "$work/bin/fixturebuckets" "$nats_url" "$work/logs/fixturebuckets.log"
note "JetStream on $nats_url"
pass

begin fake-envoy
start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to report its port" \
  report_port "$work/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:'
envoy_port=$(report_port "$work/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:') ||
  fail "the fake Envoy listener logged no port; see $work/logs/fake_envoy.log"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$envoy_port/healthz"
note "fake Envoy listener on http://127.0.0.1:$envoy_port"
pass

begin fake-github
start_process fake_github bun "$root/packages/dispatch/e2e/fake-github.ts"
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to report its port" \
  report_port "$work/logs/fake_github.log" 'fake github listener on 127\.0\.0\.1:'
github_port=$(report_port "$work/logs/fake_github.log" 'fake github listener on 127\.0\.0\.1:') ||
  fail "the fake GitHub logged no port; see $work/logs/fake_github.log"
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$github_port/healthz"
github_url=http://127.0.0.1:$github_port
note "fake GitHub on $github_url"
pass

begin dispatch
agent_token=$(openssl rand -hex 24)
app_pem=$(openssl genrsa 2048 2>/dev/null) || fail "could not generate the throwaway App key"
setting_flags "${dispatch_broker_dispatch_env[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD \
  "${setting_flags[@]}" \
  --setting PATH="$PATH" \
  --setting TMPDIR="$work" \
  --setting HOME=/nonexistent \
  --setting XDG_CACHE_HOME=/nonexistent \
  --setting XDG_CONFIG_HOME=/nonexistent \
  --setting XDG_DATA_HOME=/nonexistent \
  --setting DATABASE_URL="$database_url" \
  --setting DISPATCH_AGENT_TOKEN="$agent_token" \
  --setting DISPATCH_APP_CLIENT_ID=Iv1.e2efake \
  --setting DISPATCH_APP_PEM_B64="$app_pem" \
  --setting DISPATCH_DEV_SIGNIN=1 \
  --setting DISPATCH_GITHUB_API_BASE="$github_url" \
  --setting DISPATCH_IDENTITY=cookie \
  --setting DISPATCH_INSECURE_COOKIE=1 \
  --setting DISPATCH_LISTEN_HOST=127.0.0.1 \
  --setting DISPATCH_WEB_DIST="$work/web-dist" \
  --setting ENVOY_URL="http://127.0.0.1:$envoy_port" \
  --setting NATS_URLS="$nats_url" \
  --setting ENVOY_MACHINE_ID=dispatch-local \
  --env 'DISPATCH_PORT={port}' \
  --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
  -- "$dispatch_bin"
dispatch_url=http://127.0.0.1:$dispatch_port
await_start dispatch "$dispatch_pid" 60 "envoy-dispatch to answer /healthz" \
  curl -fsS --max-time 2 "$dispatch_url/healthz"
note "envoy-dispatch on $dispatch_url, NATS on, delivery intake reading $nats_url"
pass

check=cases
status=0
CHECK_STATES_PUBLISH_E2E_AGENT_TOKEN=$agent_token \
  CHECK_STATES_PUBLISH_E2E_DATABASE_URL=$database_url \
  CHECK_STATES_PUBLISH_E2E_CASES=$cases \
  env "${dispatch_broker_daemon_env[@]}" \
    bun "$root/scripts/e2e/check-states-publish.ts" "$dispatch_url" "$nats_url" "$github_url" ||
  status=$?
kill -0 "$dispatch_pid" 2>/dev/null || fail "envoy-dispatch exited during the run; see $work/logs/dispatch.log"
case "$status" in
  0) ;;
  1) fail "a case, or the check of the run's envelopes, failed (above)" ;;
  *) fail "the driver stopped before its cases (status $status)" ;;
esac
run_end
