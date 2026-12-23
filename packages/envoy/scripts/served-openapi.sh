#!/usr/bin/env bash
# Capture the live /api/v2/openapi body. DATABASE_URL must name a PostgreSQL administrator connection.
set +x
set -euo pipefail
umask 077

fail() {
  printf 'served-openapi: %s\n' "$1" >&2
  exit 1
}

if [[ $# != 3 || ( $2 != 0 && $2 != 1 ) || -z $3 ]]; then
  printf 'usage: %s <dispatch binary> <0|1> <out file>\n' "${0##*/}" >&2
  exit 2
fi
case ${DATABASE_URL:-} in
  postgres://* | postgresql://*) ;;
  *) fail 'set DATABASE_URL to a PostgreSQL administrator URL (postgres:// or postgresql://)' ;;
esac
binary=$1
[[ $binary == /* ]] || binary=$PWD/$binary
[[ -f $binary && -x $binary ]] || fail 'the Dispatch binary is not an executable file'
for tool in curl psql python3 timeout; do
  command -v "$tool" >/dev/null || fail "find $tool on PATH"
done

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." >/dev/null && pwd -P) || fail 'locate the checkout'
helpers=$root/scripts/e2e/lib
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$root/packages/envoy/scripts/lib/pg-url.sh"
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/port-file.sh
. "$helpers/port-file.sh"

workdir=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-openapi.XXXXXXXXXXXX") || fail 'create a scratch directory'
database=dispatch_openapi_${workdir##*.}
server_pid=
database_created=0

run_psql() (
  local setting
  for setting in "${!PG@}"; do
    [[ $setting == PGPASSWORD ]] || unset "$setting"
  done
  HOME="$workdir" timeout --kill-after=5s 30s \
    psql -X -w -q -v ON_ERROR_STOP=1 --dbname "$1" -c "$2"
)
admin_sql() {
  local PGPASSWORD=
  pg_url_run "$DATABASE_URL" run_psql "$1" >/dev/null 2>&1
}

cleanup() {
  local status=$? stop_by=$((SECONDS + 15))
  if [[ -n $server_pid ]]; then
    kill -TERM "$server_pid" 2>/dev/null || true
    while kill -0 "$server_pid" 2>/dev/null; do
      if ((SECONDS >= stop_by)); then
        if kill -KILL "$server_pid" 2>/dev/null; then
          printf 'served-openapi: Dispatch did not stop on SIGTERM\n' >&2
          status=1
        fi
        break
      fi
      sleep 0.1
    done
    wait "$server_pid" 2>/dev/null || true
  fi
  if ((database_created)) && ! admin_sql "DROP DATABASE \"$database\" WITH (FORCE)"; then
    printf 'served-openapi: drop scratch database %s failed\n' "$database" >&2
    status=1
  fi
  if ! rm -rf -- "$workdir" 2>/dev/null; then
    printf 'served-openapi: remove the scratch directory failed\n' >&2
    status=1
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'fail "interrupted"' INT TERM

# The database in a URL query can override the path. Replace the database libpq actually reads.
server_database_url=$(python3 - "$helpers/loopback-dsn.py" "$database" 2>/dev/null <<'PY'
import os
import runpy
import sys

helper = runpy.run_path(sys.argv[1])
options = helper["parsed"](helper["libpq"](), os.environb[b"DATABASE_URL"])
options["dbname"] = sys.argv[2]
print(helper["connection_string"](options))
PY
) || fail 'read DATABASE_URL and set the scratch database name'
admin_sql "CREATE DATABASE \"$database\"" || fail 'create the scratch database'
database_created=1

# Match startOpenAPILive and startDispatchProcessWith: loopback dev sign-in, cookie identity,
# no NATS or caller settings. The public document does not need the live test's stub broker.
# Leaving DISPATCH_MIGRATE_STEP unset makes Dispatch migrate the scratch database before serving.
server_url=http://127.0.0.1:8799
hook_settings=()
if [[ $2 == 1 ]]; then
  hook_settings=(
    --env DISPATCH_TEST_HOOKS=1
    --env DISPATCH_TEST_HORIZON_STALL_AFTER=250ms
    --env DISPATCH_TEST_HORIZON_WARN_EVERY=250ms
  )
fi
(
  cd -- "$workdir"
  DATABASE_URL=$server_database_url exec python3 "$helpers/held-port.py" exec \
    --port-file port --fd-env DISPATCH_LISTEN_FD --pass DATABASE_URL \
    --env "HOME=$PWD" --env "XDG_CONFIG_HOME=$PWD" --env "XDG_DATA_HOME=$PWD" \
    --env "DISPATCH_WEB_DIST=$PWD" --env DISPATCH_LISTEN_HOST=127.0.0.1 \
    --env 'DISPATCH_PORT={port}' --env "DISPATCH_SERVER_URL=$server_url" \
    --env DISPATCH_NATS_DISABLED=1 --env DISPATCH_AGENT_TOKEN=shutdown-test-token \
    --env DISPATCH_IDENTITY=cookie --env DISPATCH_DEV_SIGNIN=1 \
    --env DISPATCH_TRUSTED_PROXY_RANGES=127.0.0.2/32 \
    "${hook_settings[@]}" -- "$binary"
) </dev/null >/dev/null 2>&1 &
server_pid=$!
port=
read_port_file "$workdir/port" "$server_pid" port || fail 'start Dispatch on a held loopback port'

http() {
  curl -q --silent --noproxy '*' --interface 127.0.0.1 \
    --header "Host: ${server_url#http://}" --header 'Accept-Encoding: identity' \
    --write-out '%{http_code}' "$@" 2>/dev/null
}
base=http://127.0.0.1:$port
ready_by=$((SECONDS + 120))
until status=$(http --max-time 2 --output /dev/null "$base/healthz") && [[ $status == 200 ]]; do
  kill -0 "$server_pid" 2>/dev/null || fail 'wait for /healthz: Dispatch exited before returning HTTP 200'
  ((SECONDS < ready_by)) || fail 'wait for /healthz: timed out before HTTP 200'
  sleep 0.1
done

status=$(http --max-time 30 --output "$workdir/body" "$base/api/v2/openapi") || fail 'read GET /api/v2/openapi'
[[ $status == 200 ]] || fail "GET /api/v2/openapi returned HTTP $status, want 200"
[[ -s $workdir/body ]] || fail 'GET /api/v2/openapi returned an empty body'
kill -0 "$server_pid" 2>/dev/null || fail 'Dispatch exited before the OpenAPI capture finished'
{ cat -- "$workdir/body"; } 2>/dev/null >"$3" || fail 'write the requested output file'
