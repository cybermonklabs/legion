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
notes_dir=${ARCHITECTURE_KINDS_E2E_NOTES:-}
database_url=${DATABASE_URL:-}
dispatch_port=${ARCHITECTURE_KINDS_E2E_DISPATCH_PORT:-19091}
envoy_port=${ARCHITECTURE_KINDS_E2E_ENVOY_PORT:-19093}
github_port=${ARCHITECTURE_KINDS_E2E_GITHUB_PORT:-19095}

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | FAKE_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

work=''
nats_pid=''
fake_envoy_pid=''
fake_github_pid=''
dispatch_pid=''

cleanup() {
  local rc=$1 facts=''
  trap - EXIT INT TERM
  set +e
  stop_pid "$dispatch_pid"
  stop_pid "$fake_github_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
  if [ -n "$work" ]; then
    [ ! -s "$work/facts" ] || facts=" ($(<"$work/facts"))"
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin" "${work:?}/nats-store"
    fi
  fi
  run_verdict "$rc" \
    "architecture kinds e2e: PASS in $((SECONDS - started))s$facts" \
    "architecture kinds e2e: FAIL at $check after $((SECONDS - started))s$facts${work:+ (logs: $work)}"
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
db_host=''
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" || fail "$db_host"
if [ -n "$dispatch_bin" ]; then
  [ -x "$dispatch_bin" ] || fail "DISPATCH_BIN=$dispatch_bin is not an executable file"
fi
if [ -n "$notes_dir" ]; then
  [ -d "$notes_dir" ] || fail "ARCHITECTURE_KINDS_E2E_NOTES=$notes_dir is not a directory"
  notes_dir=$(cd "$notes_dir" && pwd)
fi
for port in "$dispatch_port" "$envoy_port" "$github_port"; do
  if ! [[ "$port" =~ ^[1-9][0-9]{0,4}$ ]] || [ "$port" -gt 65535 ]; then
    fail "'$port' is not a port"
  fi
  port_answers "$port" && fail "something already answers on 127.0.0.1:$port"
done
[ "$(printf '%s\n' "$dispatch_port" "$envoy_port" "$github_port" | sort -u | wc -l)" -eq 3 ] ||
  fail "the Dispatch, fake Envoy and fake GitHub ports are not three different ports"
note "database host $db_host (URL not printed)"
note "notes served: ${notes_dir:-$root/.dispatch/architecture}"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/architecture-kinds.XXXXXXXX")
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
pass

begin reset-database
empty_public_schema "$database_url" || fail "could not empty the database's public schema"
pass

begin nats
start_process nats "$work/bin/natsd" -envoy-stream -p -1 -store_dir "$work/nats-store"
await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
  grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$work/logs/nats.log"
nats_address=$(report_address "$work/logs/nats.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address; see $work/logs/nats.log"
nats_url=nats://$nats_address
note "JetStream on $nats_url"
pass

begin fake-envoy
FAKE_ENVOY_PORT=$envoy_port start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$envoy_port/healthz"
note "fake Envoy listener on http://127.0.0.1:$envoy_port"
pass

begin fake-github
FAKE_GITHUB_PORT=$github_port start_process fake_github bun "$root/packages/dispatch/e2e/fake-github.ts"
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$github_port/healthz"
github_url=http://127.0.0.1:$github_port
note "fake GitHub on $github_url"
pass

begin dispatch
agent_token=$(openssl rand -hex 24)
app_pem=$(openssl genrsa 2048 2>/dev/null) || fail "could not generate the throwaway App key"
dispatch_url=http://127.0.0.1:$dispatch_port
start_with_settings dispatch \
  PATH="$PATH" \
  TMPDIR="$work" \
  HOME=/nonexistent \
  XDG_CACHE_HOME=/nonexistent \
  XDG_CONFIG_HOME=/nonexistent \
  XDG_DATA_HOME=/nonexistent \
  DATABASE_URL="$database_url" \
  DISPATCH_AGENT_TOKEN="$agent_token" \
  DISPATCH_APP_CLIENT_ID=Iv1.e2efake \
  DISPATCH_APP_PEM_B64="$app_pem" \
  DISPATCH_DEV_SIGNIN=1 \
  DISPATCH_GITHUB_API_BASE="$github_url" \
  DISPATCH_IDENTITY=cookie \
  DISPATCH_INSECURE_COOKIE=1 \
  DISPATCH_LISTEN_HOST=127.0.0.1 \
  DISPATCH_PORT="$dispatch_port" \
  DISPATCH_SERVER_URL="$dispatch_url" \
  DISPATCH_WEB_DIST="$work/web-dist" \
  ENVOY_URL="http://127.0.0.1:$envoy_port" \
  ENVOY_MACHINE_ID=dispatch-local \
  NATS_URLS="$nats_url" \
  -- "$root/packages/envoy/scripts/serve-dispatch.sh" "$dispatch_bin"
await_start dispatch "$dispatch_pid" 60 "envoy-dispatch to answer /healthz" \
  curl -fsS --max-time 2 "$dispatch_url/healthz"
await_start dispatch "$dispatch_pid" 60 "envoy-dispatch to connect to its NATS server" \
  bun -e '
    const [url, evidence] = process.argv.slice(-2);
    const response = await fetch(url, { signal: AbortSignal.timeout(2000) });
    const health = await response.json();
    await Bun.write(evidence, JSON.stringify({ status: response.status, ok: health.ok, nats: health.nats }) + "\n");
    if (!response.ok || health.nats !== true) process.exit(1);
  ' "$dispatch_url/healthz" "$work/nats-health.json"
note "publisher health $(<"$work/nats-health.json")"
note "envoy-dispatch on $dispatch_url, publisher connected to NATS on $nats_url"
pass

check=cases
status=0
ARCHITECTURE_KINDS_E2E_FACTS=$work/facts \
  ARCHITECTURE_KINDS_E2E_NOTES=$notes_dir \
  bun "$root/scripts/e2e/architecture-kinds.ts" "$dispatch_url" "$github_url" ||
  status=$?
kill -0 "$dispatch_pid" 2>/dev/null || fail "envoy-dispatch exited during the run; see $work/logs/dispatch.log"
case "$status" in
  0) ;;
  1) fail "a case failed (above)" ;;
  *) fail "the driver stopped before its cases (status $status)" ;;
esac
run_end
