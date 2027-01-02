#!/usr/bin/env bash
set -euo pipefail
restore_proof_help() {
  cat <<'EOF'
restore-proof.sh: whether a dump of one release, restored as a run's preparation restores it,
takes every migration of the head.

  restore-proof.sh <release> <head>
  restore-proof.sh -h | --help

Run it for the release that wrote the dump and the head of the run before the first paid
preparation, and again when either commit is another. It needs no cloud instance.

<release> and <head> are commits; one that this clone lacks is fetched from origin. It needs git,
go, jq, tar and a native PostgreSQL 18 with vector, btree_gin and pg_textsearch: LOADTEST_PG_BINDIR
names its bin directory (by default PATH's initdb, else /usr/lib/postgresql/18/bin).
From the repository's root on a machine for heavy runs, or as the manual target
loadtest_restore_proof_run, which reads "<release> <head>" from restore-proof.request there:

  packages/envoy/loadtest/restore-proof.sh <release> <head>

  1. The release's own envoy-dispatch migrate makes its schema, with its rows of schema_migrations,
     on a new server.
  2. pg_dump writes that database, and the head's loadgen restore loads it into a second new server,
     which has none of Dispatch's roles.
  3. The head's envoy-dispatch migrate runs there.
  4. The login reads each view of schema public, as itself and as each role it can take.

On both servers the login of steps 1 to 4 is no superuser and may create roles and databases, as a
Cloud SQL instance's login. That login may create the three extensions too, which PostgreSQL gives
a superuser alone, so a superuser makes them before each step's login needs one.

It prints the last migration that is recorded, who owns the tables, views and functions of schema
public, and the views read. It exits 1 where a step fails, after that step's own message, which
names the migration that stopped. The script names no role of Dispatch, so a role that a later
migration needs and no restore makes is such a stop.

The release's tables hold the rows of its migrations alone, so a migration that stops at a row of
production passes here.
EOF
}

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
. "$here/common.sh"

case ${1:-} in -h | --help)
  restore_proof_help
  exit 0
  ;;
esac
(($# == 2)) || {
  restore_proof_help >&2
  exit 2
}

root=$(git -C "$here" rev-parse --show-toplevel)
if [ -n "${LOADTEST_PG_BINDIR:-}" ] || ! command -v initdb >/dev/null; then
  PATH=${LOADTEST_PG_BINDIR:-/usr/lib/postgresql/18/bin}:$PATH
fi
for tool in go jq tar initdb pg_ctl psql pg_dump pg_restore; do
  command -v "$tool" >/dev/null || die "no $tool on PATH"
done
is_pg18_version "$(initdb --version)" || die "initdb is '$(initdb --version)', not PostgreSQL 18"

login=restorer
declare -A server_port=([release]=5432 [head]=5433)
work=$(mktemp -d "${TMPDIR:-/tmp}/restore-proof.XXXXXX")
sockets=$(mktemp -d /tmp/restore-proof.XXXXXX)

cleanup() {
  local server
  for server in "${!server_port[@]}"; do
    [ ! -f "$work/$server.data/postmaster.pid" ] || pg_ctl -D "$work/$server.data" -m immediate -w stop >/dev/null || true
  done
  rm -rf -- "$work" "$sockets"
}
trap cleanup EXIT

commit_of() {
  local depth=()
  if ! git -C "$root" cat-file -e "$1^{commit}" 2>/dev/null; then
    [ "$(git -C "$root" rev-parse --is-shallow-repository)" = false ] || depth=(--depth=1)
    git -C "$root" fetch -q --no-tags "${depth[@]}" origin "$1" || die "'$1' names no commit here, and origin gives none"
  fi
  git -C "$root" rev-parse --verify --quiet "$1^{commit}" || die "'$1' names no commit"
}

build() {
  local name=$1 commit=$2 paths
  shift 2
  note "building $* of $commit"
  mkdir -- "$work/$name.src" "$work/$name.bin"
  mapfile -t paths < <(git -C "$root" ls-tree --name-only "$commit" -- go.mod go.sum packages/envoy)
  git -C "$root" archive "$commit" "${paths[@]}" | tar -x -C "$work/$name.src"
  (cd -- "$work/$name.src/packages/envoy" &&
    GOWORK=off CGO_ENABLED=0 GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= \
      go build -buildvcs=false -o "$work/$name.bin/" "$@") || die "go build of $* at $commit failed"
}

dsn() { printf "host='%s' port=%s user=%s dbname=dispatch sslmode=disable" "$sockets" "${server_port[$1]}" "$login"; }

sql() {
  local server=$1 user=$2 database=$3
  shift 3
  psql -X -q -At -v ON_ERROR_STOP=1 -h "$sockets" -p "${server_port[$server]}" -U "$user" -d "$database" "$@"
}

start_server() {
  local extension
  initdb -D "$work/$1.data" -U postgres --auth=trust -E UTF8 --locale=C >"$work/$1.log" || die "initdb failed: $(cat -- "$work/$1.log")"
  pg_ctl -D "$work/$1.data" -l "$work/$1.log" -w -o "-c listen_addresses='' -c unix_socket_directories='$sockets' -c port=${server_port[$1]} -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off" start >/dev/null ||
    die "the server of the $1 did not start: $(tail -n 5 -- "$work/$1.log")"
  sql "$1" postgres postgres -c "create role $login login createrole createdb"
  sql "$1" "$login" postgres -c 'create database dispatch'
  for extension in vector btree_gin pg_textsearch; do
    sql "$1" postgres dispatch -c "create extension $extension"
  done
}

last_migration() { sql "$1" "$login" dispatch -c 'select max(version) from schema_migrations'; }

migrate() {
  mkdir -p -- "$work/webdist"
  env -i PATH="$PATH" HOME="$work" DATABASE_URL="$(dsn "$1")" DISPATCH_WEB_DIST="$work/webdist" \
    "$work/$1.bin/dispatch" migrate >"$work/$1.migrate" 2>&1 || {
    cat -- "$work/$1.migrate"
    die "envoy-dispatch migrate of the $1 $2 stopped (its message is above) after migration $(last_migration "$1")"
  }
}

release=$(commit_of "$1")
head=$(commit_of "$2")
build release "$release" ./cmd/dispatch
build head "$head" ./cmd/dispatch ./loadtest

start_server release
migrate release "$release"
last=$(last_migration release)
printf 'the release %s: %s migrations, the last %s\n' "$release" "$(sql release "$login" dispatch -c 'select count(*) from schema_migrations')" "$last"

mkdir -- "$work/dump"
now=$(date -u +%FT%TZ)
pg_dump -h "$sockets" -p "${server_port[release]}" -U postgres -d dispatch --format=custom --file="$work/dump/dispatch.pgdump"
sql release "$login" dispatch -c "select json_agg(table_name || '.' || column_name) from information_schema.columns where table_schema = 'public'" |
  jq --arg now "$now" --arg release "$release" --arg last "$last" --arg sha "$(sha256_of "$work/dump/dispatch.pgdump")" \
    --argjson bytes "$(stat -c %s -- "$work/dump/dispatch.pgdump")" '{
      format: 1, snapshot_time: $now, started_at: $now, finished_at: $now,
      source: {instance: "restore-proof", database: "dispatch", server_version: "18"},
      release: {image: $release, last_migration: $last}, masked_columns: .,
      parts: [{name: "dispatch.pgdump", sha256: $sha, bytes: $bytes}],
      load: [("pre-data", "data", "post-data") | {part: "dispatch.pgdump", section: .}]}' >"$work/dump/manifest.json"

start_server head
dsn head >"$work/head.dsn"
"$work/head.bin/loadtest" restore -dump "$work/dump" -dump-prefix dumps/restore-proof/ -dsn-file "$work/head.dsn" >"$work/restore.log" 2>&1 || {
  cat -- "$work/restore.log"
  die "loadgen restore of the head $head failed; its message is above"
}
migrate head "$head"
printf 'the head %s: %s migrations, the last %s\n' "$head" "$(sql head "$login" dispatch -c 'select count(*) from schema_migrations')" "$(last_migration head)"

sql head "$login" dispatch <<'SQL'
select 'owner of ' || kind || ': ' || string_agg(owner || ' ' || owned, ', ' order by owner)
from (
  select kind, owner::regrole::text as owner, count(*) as owned
  from (
    select case when relkind in ('v', 'm') then 'views' else 'tables' end as kind, relowner as owner, 'pg_class'::regclass as catalog, oid
    from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p', 'v', 'm')
    union all
    select 'functions', proowner, 'pg_proc'::regclass, oid from pg_proc where pronamespace = 'public'::regnamespace
  ) object
  where not exists (select from pg_depend d where d.classid = object.catalog and d.objid = object.oid and d.deptype = 'e')
  group by kind, owner
) counted
group by kind order by kind desc;
SQL

roles=$(sql head "$login" dispatch -c "select rolname from pg_roles where pg_has_role(current_user, oid, 'SET') order by rolname <> current_user, rolname")
while IFS= read -r role; do
  views=$(sql head "$login" dispatch -c "select quote_ident(relname) from pg_class where relnamespace = 'public'::regnamespace and relkind = 'v' and has_table_privilege('$role', oid, 'select') order by relname")
  while IFS= read -r view; do
    [ -z "$view" ] || sql head "$login" dispatch -c "set role \"$role\"" -c "select from public.$view limit 1" >/dev/null ||
      die "a read of the view $view as $role failed"
  done <<<"$views"
  printf 'views read as %s: %s\n' "$role" "$(grep -c . <<<"$views" || true)"
done <<<"$roles"
