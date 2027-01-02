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
evidence_dir=${TYPED_BLOCK_PARITY_EVIDENCE_DIR:-}
if [ -n "${TEST_SRCDIR:-}" ]; then
  database_url=${LEGION_TEST_PG_DSN:?the Bazel proof needs its PostgreSQL service}
  dispatch_bin=$TEST_SRCDIR/${TYPED_BLOCK_PARITY_DISPATCH_RUNFILE:?}
  evidence_dir=${TEST_UNDECLARED_OUTPUTS_DIR:?the Bazel proof needs its evidence directory}
fi

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

work=''
dispatch_pid=''
dispatch_port=''

cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  stop_pid "$dispatch_pid"
  if [ -n "$work" ]; then
    if run_passed "$rc" || [ "$evidence" != "$work" ]; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin"
    fi
  fi
  run_verdict "$rc" \
    "typed block parity e2e: PASS in $((SECONDS - started))s" \
    "typed block parity e2e: FAIL at $check after $((SECONDS - started))s${evidence:+ (logs: $evidence)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "$database_url" ] ||
  fail "DATABASE_URL is required: it names a loopback PostgreSQL database this run resets (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
for tool in bun curl psql python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
case "$database_url" in
  postgres://* | postgresql://*) ;;
  *) fail "DATABASE_URL must be a postgres:// or postgresql:// URL" ;;
esac
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" || fail "$db_host"
if [ -n "$dispatch_bin" ]; then
  [ -x "$dispatch_bin" ] || fail "DISPATCH_BIN=$dispatch_bin is not an executable file"
else
  command -v go >/dev/null || fail "go is not on PATH, and DISPATCH_BIN names no prebuilt envoy-dispatch"
fi
note "database host $db_host (URL not printed)"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/typed-block-parity.XXXXXXXX")
evidence=${evidence_dir:-$work}
note "work directory $work, evidence directory $evidence"
mkdir -p "$work/bin" "$work/web-dist" "$evidence/logs"
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/envoy-dispatch
  go -C "$root/packages/envoy" build -tags testhooks -o "$dispatch_bin" ./cmd/dispatch || fail "./cmd/dispatch did not build"
  note "built envoy-dispatch from $root/packages/envoy"
else
  note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
fi
pass

begin reset-database
empty_public_schema "$database_url" || fail "could not empty the database's public schema"
pass

begin dispatch
start_held dispatch dispatch_port DISPATCH_LISTEN_FD \
  --setting PATH="$PATH" \
  --setting TMPDIR="$work" \
  --setting HOME=/nonexistent \
  --setting XDG_CACHE_HOME=/nonexistent \
  --setting XDG_CONFIG_HOME=/nonexistent \
  --setting XDG_DATA_HOME=/nonexistent \
  --setting DATABASE_URL="$database_url" \
  --setting DISPATCH_DEV_SIGNIN=1 \
  --setting DISPATCH_IDENTITY=cookie \
  --setting DISPATCH_INSECURE_COOKIE=1 \
  --setting DISPATCH_LISTEN_HOST=127.0.0.1 \
  --setting DISPATCH_NATS_DISABLED=1 \
  --setting DISPATCH_WEB_DIST="$work/web-dist" \
  --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
  -- "$root/packages/envoy/scripts/serve-dispatch.sh" "$dispatch_bin"
dispatch_url=http://127.0.0.1:$dispatch_port
await_start dispatch "$dispatch_pid" 300 "envoy-dispatch to answer /healthz" \
  curl -fsS --max-time 2 "$dispatch_url/healthz"
note "envoy-dispatch on $dispatch_url, dev sign-in, NATS off"
pass

begin rows
record=$evidence/record.json
rm -f "$record"
status=0
bun "$root/scripts/e2e/typed-block-parity.ts" "$dispatch_url" --out "$record" || status=$?
kill -0 "$dispatch_pid" 2>/dev/null || fail "envoy-dispatch exited during the run; see $evidence/logs/dispatch.log"
case "$status" in
  0) ;;
  1)
    [ -f "$record" ] || fail "the driver stopped with status 1 before it read every row"
    fail "a row disagrees (above, and in $record)"
    ;;
  *) fail "the driver stopped before it read every row (status $status)" ;;
esac
pass
run_end
