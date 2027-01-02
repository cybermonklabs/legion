#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2329 # cleanup runs in a trap
set -euo pipefail
umask 077

# The browser and dev stack both own the process that runs this script and wait for its exit.
[[ $# == 5 ]] || {
  echo 'Usage: standalone-harness.sh <work-dir> <legion-harness> <together|split> <loopback-model-url> <loopback-dispatch-origin>' >&2
  exit 2
}
work=$1
harness=$2
mode=$3
model=$4
origin=$5
[[ "$harness" == /* && -x "$harness" ]] || {
  echo 'standalone harness: name an absolute executable legion-harness' >&2
  exit 2
}
[[ "$mode" == together || "$mode" == split ]] || {
  echo 'standalone harness: use together or split' >&2
  exit 2
}
[[ "$model" =~ ^http://127\.0\.0\.1:[0-9]+$ && "$origin" =~ ^http://127\.0\.0\.1:[0-9]+$ ]] || {
  echo 'standalone harness: model and Dispatch must be numeric loopback HTTP origins' >&2
  exit 2
}
: "${HARNESS_ADMIN_DSN:?HARNESS_ADMIN_DSN must name the local fixture PostgreSQL server}"
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
source "$script_dir/lib/pg-url.sh"
# Never use inherited libpq settings to alter the server or credentials in the input URL.
for key in $(compgen -v PG); do unset "$key"; done
mkdir "$work"
work=$(cd "$work" && pwd)
mkdir "$work/home" "$work/logs" "$work/agents" "$work/workspace"
random_hex() { od -An -N"$1" -tx1 /dev/urandom | tr -d ' \n'; }
name="rig_harness_$(random_hex 8)"
reader="${name}_reader"
secret=$(random_hex 24)
db_created=false
reader_created=false
pids=()
psql_at() { PGCONNECT_TIMEOUT=5 pg_url_run "$1" psql -X -w -v ON_ERROR_STOP=1 "${@:2}"; }
admin() { psql_at "$HARNESS_ADMIN_DSN" "$@"; }
cleanup() {
  local rc=$1 i pid deadline
  trap - EXIT
  trap '' INT TERM HUP PIPE
  for ((i = ${#pids[@]} - 1; i >= 0; i--)); do
    pid=${pids[i]}
    if jobs -pr | grep -Fxq -- "$pid"; then kill -TERM "$pid" 2>/dev/null || true; fi
  done
  deadline=$((SECONDS + 5))
  for pid in "${pids[@]}"; do
    while jobs -pr | grep -Fxq -- "$pid"; do
      if ((SECONDS >= deadline)); then
        kill -KILL "$pid" 2>/dev/null || true
        break
      fi
      sleep 0.05
    done
    wait "$pid" || true
  done
  if "$db_created" && ! admin -q -c "DROP DATABASE $name WITH (FORCE)"; then rc=1; fi
  if "$reader_created" && ! admin -q -c "DROP ROLE $reader"; then rc=1; fi
  rm -f -- "$work/owner.dsn" "$work/reader.dsn" "$work/dispatch.token" "$work/other.token" \
    "$work/model.token" "$work/executor.token" "$work/models.yaml" "$work/settings.json" "$work/settings.new"
  exit "$rc"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM HUP

# Do not carry database, host, or role overrides through URL query parameters.
HARNESS_DB_NAME=$name HARNESS_READER=$reader HARNESS_READER_PASSWORD=$secret python3 - "$work" <<'PY'
from pathlib import Path
from urllib.parse import parse_qsl, quote, urlsplit, urlunsplit
import os, sys

try:
    admin = urlsplit(os.environ["HARNESS_ADMIN_DSN"])
    params = parse_qsl(admin.query, keep_blank_values=True, strict_parsing=True)
    if admin.scheme not in ("postgres", "postgresql") or admin.fragment or not admin.username:
        raise ValueError()
    if len(dict(params)) != len(params) or any(k not in ("sslmode", "host", "port") for k, _ in params):
        raise ValueError()
    socket = dict(params).get("host")
    if socket is not None:
        if admin.hostname is not None or not Path(socket).is_absolute() or not Path(socket).is_dir():
            raise ValueError()
    elif admin.hostname not in ("127.0.0.1", "::1"):
        raise ValueError()
    files = Path(sys.argv[1])
    db = "/" + os.environ["HARNESS_DB_NAME"]
    owner = urlunsplit((admin.scheme, admin.netloc, db, admin.query, ""))
    host = admin.netloc.rsplit("@", 1)[1]
    login = quote(os.environ["HARNESS_READER"], safe="")
    password = quote(os.environ["HARNESS_READER_PASSWORD"], safe="")
    reader = urlunsplit((admin.scheme, f"{login}:{password}@{host}", db, admin.query, ""))
    (files / "owner.dsn").write_text(owner + "\n")
    (files / "reader.dsn").write_text(reader + "\n")
except (ValueError, IndexError):
    sys.exit("standalone harness: PostgreSQL must be a named local login on loopback or a local socket, without query overrides")
PY
admin -q -c "CREATE DATABASE $name"
db_created=true
owner_dsn=$(<"$work/owner.dsn")
psql_at "$owner_dsn" -Atqc "SELECT current_database()" | grep -Fxq -- "$name"
# The real schema defines the reader group's column grants. Do not grant it to Dispatch's API database login.
env -i PATH="$PATH" HOME="$work/home" "$harness" migrate --postgres-dsn-file "$work/owner.dsn" >&2
admin -q <<SQL
CREATE ROLE $reader LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD '$secret';
SQL
reader_created=true
unset secret
admin -q -c "GRANT agentsession_reader TO $reader; REVOKE CONNECT ON DATABASE $name FROM PUBLIC; GRANT CONNECT ON DATABASE $name TO $reader"
psql_at "$(<"$work/reader.dsn")" -Atqc 'SELECT current_user' | grep -Fxq -- "$reader"

random_hex 32 >"$work/dispatch.token"
random_hex 32 >"$work/model.token"
cat >"$work/models.yaml" <<YAML
providers:
  fixture:
    api: anthropic-messages
    base_url: "$model"
    token_file: $(jq -Rn --arg value "$work/model.token" '$value')
    account: fixture
    api_version: "2023-06-01"
    models:
      dispatch-rig: {context_window: 32768}
  anthropic:
    api: anthropic-messages
    base_url: "$model"
    token_file: $(jq -Rn --arg value "$work/model.token" '$value')
    account: fixture
    api_version: "2023-06-01"
    models:
      claude-opus-5-5: {context_window: 200000}
roles:
  default: [fixture/dispatch-rig]
YAML
cp "$script_dir/../../dispatch/e2e/harness-agents/dispatch-rig.md" "$work/agents/"

start() {
  local kind=$1
  shift
  env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work" "$harness" "$kind" --postgres-dsn-file "$work/owner.dsn" "$@" >"$work/logs/$kind.log" 2>&1 &
  pids+=("$!")
}
await_address() {
  local kind=$1 line=$2 deadline=$((SECONDS + 25)) addr
  while ((SECONDS < deadline)); do
    addr=$(sed -n "/$line/s/.*\(127\.0\.0\.1:[0-9][0-9]*\).*/\1/p" "$work/logs/$kind.log" | head -n 1)
    if [[ "$addr" =~ ^127\.0\.0\.1:[1-9][0-9]*$ ]]; then
      printf '%s\n' "$addr"
      return
    fi
    kill -0 "${pids[-1]}" 2>/dev/null || break
    sleep 0.1
  done
  echo "standalone harness: $kind did not become ready; see $work/logs/$kind.log" >&2
  return 1
}
models=(--agents-dir "$work/agents" --models-file "$work/models.yaml")
caller="service:dispatch=$work/dispatch.token"
if [[ "${HARNESS_REFUSE_DISPATCH:-}" == 1 ]]; then
  random_hex 32 >"$work/other.token"
  caller="service:fixture=$work/other.token"
fi
gateway=(--listen 127.0.0.1:0 --agent dispatch-rig --caller "$caller" --executor-id "$name")
if [[ $mode == together ]]; then
  start run "${models[@]}" "${gateway[@]}" --workdir "$work/workspace" --record-dir "$work/records" --output-dir "$work/output" --toolwrap "${harness%/*}/legion-toolwrap"
  addr=$(await_address run 'serving ACP')
else
  random_hex 32 >"$work/executor.token"
  start executor --executor-id "$name" --executor-listen 127.0.0.1:0 --executor-token-file "$work/executor.token" --workdir "$work/workspace" --record-dir "$work/records" --output-dir "$work/output" --toolwrap "${harness%/*}/legion-toolwrap"
  await_address executor 'executor: serving' >/dev/null
  start driver "${models[@]}"
  start gateway "${models[@]}" "${gateway[@]}"
  addr=$(await_address gateway 'serving ACP')
fi
jq -n --arg url "tcp://$addr" --arg dir "$work" --arg mcp "$origin/api/v2/mcp" '{DISPATCH_HARNESS_URL:$url, DISPATCH_HARNESS_TOKEN_FILE:($dir+"/dispatch.token"), DISPATCH_HARNESS_READER_DSN_FILE:($dir+"/reader.dsn"), DISPATCH_MCP_URL:$mcp}' >"$work/settings.new"
mv "$work/settings.new" "$work/settings.json"
# A disappearing child invalidates the fixture even when it exits with zero.
wait -n "${pids[@]}" || true
echo "standalone harness: a harness process exited; see $work/logs" >&2
exit 1
