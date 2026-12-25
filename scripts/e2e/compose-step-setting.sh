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

usage() {
  cat <<'EOF'
Usage: bash scripts/e2e/compose-step-setting.sh
Proves that every launcher of Dispatch's server in this checkout passes DISPATCH_NATIVE_REMOVAL_STEP:
the list read over the launchers, the render of dispatch.compose.yml, and a start of the server from
dev-stack.sh, from the load tests' stack.sh and from single-node-acceptance.sh's start function.
Needs docker with compose, go, git, jq, curl, python3, sudo and apt (for PostgreSQL 18 from PGDG),
and LEGION_TEST_PG_DSN or DATABASE_URL naming a loopback PostgreSQL server for dev-stack.sh.
COMPOSE_STEP_SETTING_EVIDENCE_DIR names the directory the run writes its evidence to.
EOF
}
case ${1:-} in
  -h | --help)
    usage
    exit 0
    ;;
  '') ;;
  *)
    usage >&2
    exit 2
    ;;
esac

for name in $(compgen -e); do
  case $name in DISPATCH_* | ENVOY_* | NATS_*) unset "$name" ;; esac
done

step=DISPATCH_NATIVE_REMOVAL_STEP
table=$root/scripts/e2e/testdata/compose-step-setting/launchers.tsv
work=$(mktemp -d "${TMPDIR:-/tmp}/compose-step-setting.XXXXXX")
evidence=${COMPOSE_STEP_SETTING_EVIDENCE_DIR:-$work/evidence}
mkdir -p "$evidence/logs"
timeout_hook=''
loadtest_root=''
pg_container=compose-step-setting-$$
rig_postgres_id=''
rig_postgres_creating=''
dev_stack_pid=''
dispatch_pid=''

# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/rig-services.sh
. "$root/scripts/e2e/lib/rig-services.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-broker.sh
. "$root/scripts/e2e/lib/dispatch-broker.sh"
app_key_unsets=()

cleanup() {
  local rc=$1 log
  trap - EXIT INT TERM
  set +e
  stop_pid "$dispatch_pid"
  stop_pid "$dev_stack_pid"
  if [ -n "$loadtest_root" ] && [ -f "$loadtest_root/stack.json" ]; then
    LOADTEST_ROOT=$loadtest_root bash "$root/packages/envoy/loadtest/stack.sh" stop >>"$evidence/logs/loadtest-stop.log" 2>&1
  fi
  if [ -n "$rig_postgres_id" ] || [ -n "$rig_postgres_creating" ]; then
    docker rm -f "$pg_container" >/dev/null 2>&1
  fi
  if run_passed "$rc"; then
    rm -rf "$work"
  else
    for log in "$evidence"/logs/*.log; do
      [ -s "$log" ] || continue
      echo "--- the last 40 lines of $log" >&2
      tail -n 40 "$log" >&2
    done
  fi
  run_verdict "$rc" \
    "compose step setting e2e: PASS in $((SECONDS - started))s" \
    "compose step setting e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap 'cleanup $?' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# A comment that names the step sets nothing, so its lines are left out.
step_lines() {
  grep -n -F "$step" "$root/$1" 2>/dev/null | grep -v -E '^[0-9]+:[[:space:]]*(#|//|\*)' || true
}

require_setting_off() {
  local base=$1 name=$2 answer
  answer=$(curl -fsS --max-time 10 "$base/healthz") || fail "$name: GET $base/healthz failed"
  printf '%s\n' "$answer" >"$evidence/healthz-$name.json"
  jq -e '.native_removal.setting == false' >/dev/null <<<"$answer" ||
    fail "$name: /healthz reports native_removal $(jq -c '.native_removal' <<<"$answer"), want its setting off (false)"
  note "$name: /healthz native_removal $(jq -c '.native_removal | {setting, record, step}' <<<"$answer")"
}

begin compose-render
compose_dir=$root/packages/envoy/deploy/compose
: >"$work/no-settings.env"
compose_config() {
  env -i PATH="$PATH" HOME="$HOME" \
    ENVOY_IMAGE_TAG=placeholder DATABASE_URL=postgres://placeholder@127.0.0.1:5432/dispatch \
    DISPATCH_AGENT_TOKEN=placeholder DISPATCH_SERVER_URL=https://dispatch.example NATS_URLS=nats://127.0.0.1:4222 \
    docker compose --env-file "$work/no-settings.env" --project-directory "$compose_dir" \
    -f "$compose_dir/dispatch.compose.yml" config "$@"
}
compose_config >"$evidence/compose-config.yml" || fail "docker compose config refused dispatch.compose.yml (above)"
compose_config --format json >"$work/compose-config.json" || fail "docker compose config --format json refused dispatch.compose.yml (above)"
grep -n -F "$step" "$evidence/compose-config.yml" | sed 's/^/   compose-config.yml:/'
rendered=$(jq -r --arg step "$step" '.services.dispatch.environment[$step] // "unset"' "$work/compose-config.json")
[ "$rendered" = off ] || fail "the render gives $step=$rendered, want off"
if grep -q -F NATS_SERVICE_TOKEN_FILE "$compose_dir/dispatch.compose.yml"; then
  note "the NATS credential setting renders NATS_SERVICE_TOKEN_FILE=$(jq -r '.services.dispatch.environment.NATS_SERVICE_TOKEN_FILE // "unset"' "$work/compose-config.json")"
else
  note "dispatch.compose.yml holds no NATS credential setting at this checkout"
fi
pass

begin dev-stack
pg_dsn=${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}
[ -n "$pg_dsn" ] || fail "neither LEGION_TEST_PG_DSN nor DATABASE_URL names the PostgreSQL server dev-stack.sh makes its databases on"
dev_stack_log=$evidence/logs/dev-stack.log
# The exports dev-stack.sh prints carry its scratch tokens, so they stay out of the evidence.
set -m
LEGION_TEST_PG_DSN=$pg_dsn bash "$root/packages/envoy/scripts/dev-stack.sh" </dev/null >"$work/dev-stack.exports" 2>"$dev_stack_log" &
dev_stack_pid=$!
set +m
record_start "$dev_stack_pid" || started_at[$dev_stack_pid]=gone
deadline=$((SECONDS + 1200))
until grep -q -E '^[[:space:]]*export DISPATCH_URL=' "$work/dev-stack.exports"; do
  if ! kill -0 "$dev_stack_pid" 2>/dev/null; then
    grep -F "$step" "$dev_stack_log" | sed 's/^/   /' >&2 || true
    fail "dev-stack.sh exited before its Dispatch served; the lines of its log that name $step are above"
  fi
  ((SECONDS < deadline)) || fail "dev-stack.sh printed no exports within 1200s"
  sleep 2
done
require_setting_off "$(sed -n -E 's/^[[:space:]]*export DISPATCH_URL=//p' "$work/dev-stack.exports" | tail -n 1)" dev-stack
stop_pid "$dev_stack_pid"
dev_stack_pid=''
pass

begin acceptance-rig
(umask 077 && for name in dispatch-token envoy-token postgres-password; do
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/$name"
done)
start_docker_postgres
note "Postgres on 127.0.0.1:$port_pg (container $rig_postgres_id)"
mkdir -p "$work/kit"
(cd "$root/packages/envoy" && go build -tags testhooks -o "$work/kit/envoy-dispatch" ./cmd/dispatch) >"$evidence/logs/kit-build.log" 2>&1 ||
  fail "go build of envoy-dispatch failed; see $evidence/logs/kit-build.log"
# No NATS and no Envoy listener run here: the server starts with its publisher off, and the
# step's setting is the rig's own.
nats_host=127.0.0.1
port_nats=4222
listener_host=127.0.0.1
port_listener=9020
rig_path=$PATH
start_scratch_dispatch "$work/kit/envoy-dispatch" DISPATCH_NATS_DISABLED=1
require_setting_off "$dispatch_base" acceptance-rig
stop_pid "$dispatch_pid"
dispatch_pid=''
pass

begin loadtest-stack
install_postgres_18() {
  local ext=/usr/share/postgresql/18/extension bzl=$root/bazel/postgres/extensions.bzl key_sha name field url sha
  if [ -x /usr/lib/postgresql/18/bin/postgres ] && [ -f "$ext/vector.control" ] && [ -f "$ext/pg_textsearch--1.5.1.sql" ]; then
    note "PostgreSQL 18 with vector and pg_textsearch 1.5.1 is installed"
    return
  fi
  [ "$(uname -m)" = x86_64 ] || fail "the extension packages this run installs are amd64's, and this machine is $(uname -m)"
  key_sha=$(sed -n 's/^ARG PGDG_KEY_SHA256=//p' "$root/packages/daemon/docker/worker.Dockerfile")
  curl --retry 1 --retry-all-errors -fsSL https://www.postgresql.org/media/keys/ACCC4CF8.asc -o "$work/pgdg.asc"
  printf '%s  %s\n' "$key_sha" "$work/pgdg.asc" | sha256sum --check --strict --quiet ||
    fail "PGDG's signing key is not the one packages/daemon/docker/worker.Dockerfile pins"
  sudo install -d /usr/share/postgresql-common/pgdg /etc/postgresql-common
  sudo install -m 0644 "$work/pgdg.asc" /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc
  echo 'create_main_cluster = false' | sudo tee /etc/postgresql-common/createcluster.conf >/dev/null
  if ! grep -rqs apt.postgresql.org /etc/apt/sources.list /etc/apt/sources.list.d; then
    echo "deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] https://apt.postgresql.org/pub/repos/apt $(. /etc/os-release && echo "$VERSION_CODENAME")-pgdg main" |
      sudo tee /etc/apt/sources.list.d/pgdg.list >/dev/null
  fi
  # The stack refuses any pg_textsearch but 1.5.1, so both extensions come from PGDG's archive at
  # the versions and sums bazel/postgres/extensions.bzl pins.
  for name in PGVECTOR PGTEXTSEARCH; do
    case $name in PGVECTOR) field=pgvector_sha256 ;; PGTEXTSEARCH) field=pg_textsearch_sha256 ;; esac
    url=$(sed -n "s/^_$name = \"\(.*\)\"$/\1/p" "$bzl")
    url=${url//\{arch\}/amd64}
    sha=$(awk -v field="$field" '/"x86_64": struct\(/ { inside = 1 } inside && $1 == field { gsub(/[",]/, "", $3); print $3; exit }' "$bzl")
    [ -n "$url" ] && [ -n "$sha" ] || fail "bazel/postgres/extensions.bzl gives no URL or sum for $name"
    curl --retry 1 --retry-all-errors -fsSL "$url" -o "$work/$name.deb"
    printf '%s  %s\n' "$sha" "$work/$name.deb" | sha256sum --check --strict --quiet || fail "$url is not the file extensions.bzl pins"
  done
  {
    sudo apt-get update -qq &&
      sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends \
        postgresql-18 postgresql-client-18 "$work/PGVECTOR.deb" "$work/PGTEXTSEARCH.deb"
  } >"$evidence/logs/postgres-install.log" 2>&1 || fail "the PostgreSQL 18 install failed; see $evidence/logs/postgres-install.log"
  note "installed PostgreSQL $(/usr/lib/postgresql/18/bin/postgres --version | awk '{print $3}') with pgvector and pg_textsearch from PGDG"
}
install_postgres_18
loadtest_root=$work/loadtest
stack() {
  LOADTEST_ROOT=$loadtest_root bash "$root/packages/envoy/loadtest/stack.sh" "$@" >>"$evidence/logs/loadtest-$1.log" 2>&1 ||
    fail "stack.sh $1 failed; see $evidence/logs/loadtest-$1.log"
}
stack setup
stack start
# reset starts Dispatch on a copy of the seed's template database, and first installs the commit
# trigger on that copy, which needs the migrated schema. An empty template that this build's
# envoy-dispatch migrates stands in for the seed, whose writes take tens of minutes and have no
# bearing on the server's start.
loadtest_postgres=$(jq -er .ports.postgres "$loadtest_root/stack.json")
/usr/lib/postgresql/18/bin/psql -X -q -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$loadtest_postgres" \
  -U postgres -d postgres -c 'create database dispatch_seed' || fail "the stack's Postgres refused the empty seed database"
env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$work" TMPDIR="$work" \
  DATABASE_URL="postgres://postgres@127.0.0.1:$loadtest_postgres/dispatch_seed?sslmode=disable" \
  "$loadtest_root/bin/envoy-dispatch" migrate >"$evidence/logs/loadtest-seed-migrate.log" 2>&1 ||
  fail "envoy-dispatch migrate on the empty seed database failed; see $evidence/logs/loadtest-seed-migrate.log"
stack reset "$evidence/logs/loadtest-dispatch.log"
require_setting_off "http://127.0.0.1:$(jq -er .ports.dispatch "$loadtest_root/stack.json")" loadtest-stack
stack stop
pass

begin list-read
declare -A kind=() detail=()
problems=()
while IFS=$'\t' read -r path row_kind row_detail; do
  [ -n "$path" ] || continue
  [ -z "${kind[$path]+set}" ] || problems+=("$path: the table holds two rows of it")
  kind[$path]=$row_kind
  detail[$path]=$row_detail
done <"$table"
mapfile -t listed < <(git -C "$root" grep -l -E 'envoy-dispatch|[.]/cmd/dispatch|dispatchd' -- '*.sh' '*.ts' '*.yml' '*.yaml' ':!**/.changes/**' | LC_ALL=C sort)
[ "${#listed[@]}" -gt 0 ] || fail "the list read names no file"
declare -A is_listed=()
for path in "${listed[@]}"; do
  is_listed[$path]=1
  target=$path
  case ${kind[$path]:-} in
    sets | via)
      [ "${kind[$path]}" = sets ] || target=${detail[$path]}
      setting_lines=$(step_lines "$target")
      if [ -z "$setting_lines" ]; then
        problems+=("$path starts the server, and $target holds no line that sets $step")
        continue
      fi
      while IFS= read -r line; do
        if [ "$target" = "$path" ]; then
          printf '%s:%s\n' "$path" "$line"
        else
          printf '%s via %s:%s\n' "$path" "$target" "$line"
        fi
      done <<<"$setting_lines"
      ;;
    none)
      if [ -z "${detail[$path]}" ]; then
        problems+=("$path: its none row gives no reason")
        continue
      fi
      printf '%s: starts no server: %s\n' "$path" "${detail[$path]}"
      ;;
    '') problems+=("$path: the list read names it and the table has no row; say which line sets $step for its start, or why it starts no server") ;;
    *) problems+=("$path: its row's kind ${kind[$path]} is none of sets, via and none") ;;
  esac
done >"$evidence/list-read.txt"
cat "$evidence/list-read.txt"
for path in "${!kind[@]}"; do
  [ -n "${is_listed[$path]:-}" ] || problems+=("$path: a row of the table names a file the list read does not")
done
if [ "${#problems[@]}" -gt 0 ]; then
  printf '   %s\n' "${problems[@]}" >&2
  fail "${#problems[@]} launcher problem(s) above"
fi
note "${#listed[@]} files listed, each classified"
pass

run_end
