#!/usr/bin/env bash
# c-write-recipients scenario (INFRA-6331): one arm = an isolated database on the Job's PostgreSQL
# sidecar, natsd, the fake Envoy and envoy-dispatch, then driver.ts. Modeled on
# scripts/e2e/dispatch-claimant-delivery.sh at 91ff3ea5.
# Environment: ROOT (checkout at H), DISPATCH_BIN, NATSD_BIN, HEAD_CLI_DIR, OLD_CLI, ARM, OUT,
# WR_PHASES, WR_NATS_MODULE, LEGION_TEST_PG_DSN (the Job's), WR_HELP_CLI_DIR (optional).
set -euo pipefail

root=${ROOT:?}
started=$SECONDS
check=setup
begin() { check=$1; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
evidence=${OUT:?}
timeout_hook=''
# shellcheck source=/dev/null
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source=/dev/null
. "$root/scripts/e2e/lib/run-verdict.sh"

dispatch_bin=${DISPATCH_BIN:?}
natsd_bin=${NATSD_BIN:?}
head_cli_dir=${HEAD_CLI_DIR:-$root/packages/envoy-client}
help_cli_dir=${WR_HELP_CLI_DIR:-$head_cli_dir}
old_cli=${OLD_CLI:?}
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11
here=$(cd "$(dirname "$0")" && pwd)

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | AGENT_SECRETS_* | OMP_AUTH_BROKER_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE | DATABASE_URL) unset "$name" ;;
  esac
done

work=''
pg=''
nats_pid=''
fake_envoy_pid=''
dispatch_pid=''

cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  stop_pid "$dispatch_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
  if [ -n "$pg" ]; then
    docker logs "$pg" >"$evidence/logs/postgres.log" 2>&1
    docker rm -f "$pg" >/dev/null 2>&1
    note "removed container $pg"
  fi
  [ -z "$work" ] || rm -rf "$work"
  run_verdict "$rc" \
    "c-write-recipients arm $ARM: PASS in $((SECONDS - started))s" \
    "c-write-recipients arm $ARM: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
mkdir -p "$evidence/logs"
for tool in bun curl psql openssl python3; do command -v "$tool" >/dev/null || fail "$tool is not on PATH"; done
for bin in "$dispatch_bin" "$natsd_bin" "$old_cli"; do [ -x "$bin" ] || fail "$bin is not executable"; done
note "arm $ARM; envoy-dispatch sha256 $(sha256sum "$dispatch_bin" | cut -c1-16)…; head CLI $head_cli_dir/bin/dispatch.ts; old CLI $old_cli"
pass

begin postgres
work=$(mktemp -d "${TMPDIR:-/tmp}/wr-arm.XXXXXXXX")
db_name=wr6331_$(printf '%s' "$ARM" | tr '-' '_')_$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
psql "${LEGION_TEST_PG_DSN:?}" -Xq -v ON_ERROR_STOP=1 -c "create database $db_name" || fail "could not create isolated database $db_name"
database_url=$(python3 - "$db_name" <<'PY_DSN'
from urllib.parse import urlsplit, urlunsplit
import os, sys
p=urlsplit(os.environ['LEGION_TEST_PG_DSN'])
print(urlunsplit((p.scheme,p.netloc,'/'+sys.argv[1],p.query,p.fragment)))
PY_DSN
)
note "PostgreSQL sidecar with isolated database $db_name"
pass

begin nats
start_process nats "$natsd_bin" -envoy-stream -p -1 -store_dir "$work/nats-store"
await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
  grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$evidence/logs/nats.log"
nats_address=$(report_address "$evidence/logs/nats.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address"
nats_url=nats://$nats_address
note "JetStream on $nats_url"
pass

begin fake-envoy
envoy_port=''
DISPATCH_E2E_NATS_URLS=$nats_url start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to report its port" \
  reported_port "$evidence/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:' envoy_port
reported_port "$evidence/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:' envoy_port
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$envoy_port/healthz"
note "fake Envoy listener on http://127.0.0.1:$envoy_port"
pass

begin dispatch
mkdir -p "$work/web-dist"
agent_token=$(openssl rand -hex 24)
dispatch_port=''
settings=(
  PATH="$PATH"
  TMPDIR="$work"
  HOME=/nonexistent
  XDG_CACHE_HOME=/nonexistent
  XDG_CONFIG_HOME=/nonexistent
  XDG_DATA_HOME=/nonexistent
  DATABASE_URL="$database_url"
  DISPATCH_AGENT_TOKEN="$agent_token"
  DISPATCH_DEV_SIGNIN=1
  DISPATCH_IDENTITY=cookie
  DISPATCH_INSECURE_COOKIE=1
  DISPATCH_LISTEN_HOST=127.0.0.1
  DISPATCH_WEB_DIST="$work/web-dist"
  ENVOY_ACCOUNT_TOKEN_FILE="$root/packages/dispatch/e2e/fake-listener-account-token"
  ENVOY_URL="http://127.0.0.1:$envoy_port"
  NATS_URLS="$nats_url"
)
setting_flags "${settings[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" \
  --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- "$dispatch_bin"
dispatch_url=http://127.0.0.1:$dispatch_port
await_start dispatch "$dispatch_pid" 180 "envoy-dispatch to answer /healthz" \
  curl -fsS --max-time 2 "$dispatch_url/healthz"
note "envoy-dispatch on $dispatch_url"
pass

check=driver
status=0
WR_AGENT_TOKEN=$agent_token WR_HEAD_CLI_DIR=$head_cli_dir WR_HELP_CLI_DIR=$help_cli_dir WR_OLD_CLI=$old_cli WR_ARM=$ARM \
  WR_NATS_MODULE="${WR_NATS_MODULE:?the job names the entry file of the checkout @nats-io/transport-node}" \
  bun "$here/driver.ts" "$dispatch_url" "$nats_url" "http://127.0.0.1:$envoy_port" "$database_url" "$evidence" ||
  status=$?
kill -0 "$dispatch_pid" 2>/dev/null || fail "envoy-dispatch exited during the run; see $evidence/logs/dispatch.log"
case "$status" in
  0) ;;
  1) fail "the driver reported findings (above)" ;;
  *) fail "the driver stopped (status $status)" ;;
esac
run_end
