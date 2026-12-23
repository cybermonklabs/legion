# shellcheck shell=bash

require_loopback_dsn() {
  local -
  set +x
  _loopback_dsn "$1" "$2" "$3" "$4"
}

require_loopback_env() {
  local -
  set +x
  require_loopback_dsn "$1" "$2" "${!2-}" "$3"
}

run_database_url() {
  local -
  set +x
  _loopback_dsn "$1" "$2" "$3" "$5" --dbname "$4"
}

run_database_url_env() {
  local -
  set +x
  run_database_url "$1" "$2" "${!2-}" "$3" "$4"
}

# run_database_postgres_url_env VAR NAME DATABASE WHAT is run_database_url_env, but assigns VAR the
# connection as a postgres:// URL (lib/loopback-dsn.py --url), for a client that takes no
# keyword/value string: Bun's SQL client, which Oh My Pi opens its SQL session storage with. It
# refuses what run_database_url_env refuses, and a DSN the URL cannot carry, which the helper names.
run_database_postgres_url_env() {
  local -
  set +x
  _loopback_dsn "$1" "$2" "${!2-}" "$4" --url "$3"
}

psql_env() {
  local -
  set +x
  local psql_env_dir pg_url_lib
  psql_env_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
  pg_url_lib=$psql_env_dir/../../../packages/envoy/scripts/lib/pg-url.sh
  # shellcheck source-path=SCRIPTDIR/../../../packages/envoy/scripts/lib source=../../../packages/envoy/scripts/lib/pg-url.sh
  . "$pg_url_lib"
  pg_url_run "${!1}" psql "${@:2}"
}

empty_public_schema() {
  local -
  set +x
  local reset_sql="do \$\$
declare object record;
begin
  for object in select table_name, table_type from information_schema.tables where table_schema = 'public' loop
    if object.table_type = 'VIEW' then
      execute format('drop view if exists public.%I cascade', object.table_name);
    else
      execute format('drop table if exists public.%I cascade', object.table_name);
    end if;
  end loop;
  for object in
    select c.oid::regclass as name from pg_class c join pg_namespace n on n.oid = c.relnamespace
    where n.nspname = 'public' and c.relkind = 'S'
      and not exists (select 1 from pg_depend d where d.objid = c.oid and d.deptype = 'e')
  loop
    execute format('drop sequence if exists %s cascade', object.name);
  end loop;
  for object in
    select p.oid::regprocedure as signature from pg_proc p join pg_namespace n on n.oid = p.pronamespace
    where n.nspname = 'public' and not exists (select 1 from pg_depend d where d.objid = p.oid and d.deptype = 'e')
  loop
    execute format('drop routine if exists %s cascade', object.signature);
  end loop;
  for object in
    select t.oid::regtype as name from pg_type t join pg_namespace n on n.oid = t.typnamespace
    where n.nspname = 'public' and t.typtype in ('e', 'c', 'd')
      and not exists (select 1 from pg_depend d where d.objid = t.oid and d.deptype = 'e')
      and not exists (select 1 from pg_class c where c.oid = t.typrelid and c.relkind <> 'c')
  loop
    execute format('drop type if exists %s cascade', object.name);
  end loop;
end
\$\$;"
  psql "$1" -X -q -v ON_ERROR_STOP=1 -c 'set client_min_messages = warning' \
    -c "$reset_sql" >/dev/null
}

_loopback_dsn() {
  local -
  set +x
  local _answer_var=$1 _name=$2 _dsn=$3 _answer _status=0
  shift 3
  _answer=$(export "$_name=$_dsn"; python3 "${BASH_SOURCE[0]%/*}/loopback-dsn.py" \
    "$_name" "$@" 2>&1) || _status=1
  printf -v "$_answer_var" '%s' "$_answer"
  return "$_status"
}
