#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../../../.." && pwd)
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
# shellcheck source-path=SCRIPTDIR/../.. source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR/../.. source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

if [ "$#" != 0 ]; then
  echo "usage: engine-cases.sh dispatch/engine-contract (it takes no arguments)" >&2
  exit 2
fi
dispatch_bin=${DISPATCH_BIN:-}
database_url=${DATABASE_URL:-}
kept=${ENGINE_CONTRACT_EVIDENCE_DIR:-}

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
dispatch_port=''
db_host=''

cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  stop_pid "$dispatch_pid"
  stop_pid "$fake_github_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
  if [ -n "$work" ]; then
    if [ "$evidence" != "$work" ] || run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin" "${work:?}/nats-store"
    fi
  fi
  run_verdict "$rc" \
    "engine contract e2e: PASS in $((SECONDS - started))s${kept:+ (evidence: $kept)}" \
    "engine contract e2e: FAIL at $check after $((SECONDS - started))s${evidence:+ (evidence: $evidence)}"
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
if [ -n "$kept" ]; then
  mkdir -p "$kept/logs" || fail "could not make ENGINE_CONTRACT_EVIDENCE_DIR=$kept"
fi
note "database host $db_host (URL not printed)"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/engine-contract.XXXXXXXX")
evidence=${kept:-$work}
note "work directory $work, evidence $evidence"
mkdir -p "$work/bin" "$work/web-dist" "$evidence/logs"
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/envoy-dispatch
  go -C "$root/packages/envoy" build -tags testhooks,engineanswerloss -o "$dispatch_bin" ./cmd/dispatch ||
    fail "./cmd/dispatch did not build with -tags testhooks,engineanswerloss"
  note "built envoy-dispatch from $root/packages/envoy with -tags testhooks,engineanswerloss"
else
  note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
fi
go version -m "$dispatch_bin" >"$evidence/logs/dispatch-buildinfo.txt" ||
  fail "go could not read the build information of $dispatch_bin"
grep -Eq '^[[:space:]]+build[[:space:]]+-tags=([^[:space:]]*,)?engineanswerloss(,|[[:space:]]|$)' "$evidence/logs/dispatch-buildinfo.txt" ||
  fail "$dispatch_bin was not built with -tags engineanswerloss, so no answer can be lost (logs/dispatch-buildinfo.txt)"
go -C "$root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
  fail "./internal/testnats/cmd/natsd did not build"
go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "./internal/testnats/cmd/fixturebuckets did not build"
pass

begin reset-database
empty_public_schema "$database_url" || fail "could not empty the database's public schema"
pass

begin nats
start_process nats "$work/bin/natsd" -envoy-stream -p -1 -store_dir "$work/nats-store"
await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
  grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$evidence/logs/nats.log"
nats_address=$(report_address "$evidence/logs/nats.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address; see logs/nats.log"
nats_url=nats://$nats_address
provision_fixture_buckets "$work/bin/fixturebuckets" "$nats_url" "$evidence/logs/fixturebuckets.log"
note "JetStream on $nats_url"
pass

begin fake-envoy
start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to report its port" \
  report_port "$evidence/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:'
envoy_port=$(report_port "$evidence/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:') ||
  fail "the fake Envoy listener logged no port; see logs/fake_envoy.log"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy listener to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$envoy_port/healthz"
pass

begin fake-github
start_process fake_github bun "$root/packages/dispatch/e2e/fake-github.ts"
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to report its port" \
  report_port "$evidence/logs/fake_github.log" 'fake github listener on 127\.0\.0\.1:'
github_port=$(report_port "$evidence/logs/fake_github.log" 'fake github listener on 127\.0\.0\.1:') ||
  fail "the fake GitHub logged no port; see logs/fake_github.log"
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to answer /healthz" \
  curl -fsS --max-time 2 "http://127.0.0.1:$github_port/healthz"
pass

begin dispatch
agent_token=$(openssl rand -hex 24)
app_pem=$(openssl genrsa 2048 2>/dev/null) || fail "could not generate the throwaway App key"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD \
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
  --setting DISPATCH_ENGINE_ANSWER_LOSS=work_decision \
  --setting DISPATCH_GITHUB_API_BASE="http://127.0.0.1:$github_port" \
  --setting DISPATCH_IDENTITY=cookie \
  --setting DISPATCH_INSECURE_COOKIE=1 \
  --setting DISPATCH_LISTEN_HOST=127.0.0.1 \
  --setting DISPATCH_WEB_DIST="$work/web-dist" \
  --setting ENVOY_URL="http://127.0.0.1:$envoy_port" \
  --setting NATS_URLS="$nats_url" \
  --env 'DISPATCH_PORT={port}' \
  --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
  -- "$dispatch_bin"
dispatch_url=http://127.0.0.1:$dispatch_port
await_start dispatch "$dispatch_pid" 60 "envoy-dispatch to answer /healthz" \
  curl -fsS --max-time 2 "$dispatch_url/healthz"
note "envoy-dispatch on $dispatch_url, losing the first committed work_decision answer, NATS on $nats_url"
pass

check=cases
status=0
ENGINE_CONTRACT_AGENT_TOKEN=$agent_token bun "$root/scripts/e2e/lib/engine-contract.ts" "$dispatch_url" "$nats_url" |
  tee "$evidence/logs/cases.log" || status=$?
kill -0 "$dispatch_pid" 2>/dev/null || fail "envoy-dispatch exited during the run; see logs/dispatch.log"
case "$status" in
  0) ;;
  1) fail "a case failed (above)" ;;
  *) fail "the driver stopped before its cases (status $status)" ;;
esac
run_end
