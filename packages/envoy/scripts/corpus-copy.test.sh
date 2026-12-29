#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd -- "$here/../../.." && pwd -P)
# shellcheck source=bazel/sh/test-lib.sh
source "$root/bazel/sh/test-lib.sh"
# shellcheck source=bazel/sh/load-function.sh
source "$root/bazel/sh/load-function.sh"

work=$(mktemp -d "${TMPDIR:-/tmp}/corpus-copy-test.XXXXXX")
database=corpus_copy_test_${work##*.}
database=${database,,}
admin_url=${DISPATCH_TEST_DATABASE_URL:?the postgres_dispatch service supplies its URL}
database_url="${admin_url%/*}/$database?sslmode=disable"
pg_bin=${PGBIN:?the postgresql tool supplies psql}
cleanup() {
  "$pg_bin/psql" -XqAt --no-password --set=ON_ERROR_STOP=1 "$admin_url" --set=database="$database" <<'SQL'
SELECT format('DROP DATABASE IF EXISTS %I WITH (FORCE)', :'database')
\gexec
SQL
  rm -rf -- "$work"
}
trap cleanup EXIT

"$pg_bin/psql" -XqAt --no-password --set=ON_ERROR_STOP=1 "$admin_url" --set=database="$database" <<'SQL'
SELECT format('CREATE DATABASE %I TEMPLATE %I STRATEGY FILE_COPY', :'database', datname)
FROM pg_database WHERE datname LIKE 'dispatch_shared_v1_%' AND NOT datallowconn
\gexec
SQL

for function in fail psql_copy filter_dump report_copy_refusal load_rows restore_version_texts \
  remember list_local missing_files choose_files; do
  load_function "$here/corpus-copy.sh" "$function"
done
json() { jq -cn "$@" >> "$report"; }
reporting=false
report=$work/report.jsonl
pg_data=$work
psql_copy --file="$here/testdata/corpus-copy/versions.sql"

make_dumps() {
  local table columns key
  for table in "${data_tables[@]}"; do
    columns=$(psql_copy --set=table="$table" <<'SQL'
SELECT string_agg(format('%I', attname), ', ' ORDER BY attnum)
FROM pg_attribute WHERE attrelid = format('public.%I', :'table')::regclass
  AND attnum > 0 AND NOT attisdropped;
SQL
    )
    key=id
    [[ $table != artifact_version_forms ]] || key=version_id
    {
      printf 'COPY public.%s (%s) FROM stdin;\n' "$table" "$columns"
      psql_copy -c "COPY (SELECT $columns FROM corpus_copy_$table ORDER BY $key DESC) TO STDOUT"
      printf '\\.\n'
    } | gzip -n > "$work/$table.sql.gz"
  done
}

data_tables=(artifact_versions artifact_version_forms)
declare -A dumps=()
for table in "${data_tables[@]}"; do dumps[$table]=$work/$table.sql.gz; done
make_dumps

echo 'case: a later equal-text save repoints forms past the copied newest version'
status=0
out=$(load_rows 2>&1) || status=$?
printf '%s\n' "$out"
check 'the load and repair succeed' "$(is "$status" 0)"
status=0
texts=$(psql_copy -c "SELECT jsonb_agg(artifact_version_text(artifact_id, number) ORDER BY number) FROM artifact_versions WHERE artifact_id = '00000000-0000-4000-8000-000000000001'" 2>&1) || status=$?
printf '%s\n' "$texts"
check 'versions 1 to 3 read as written' "$(is "$status:$texts" '0:["beta\n", "alpha\nbeta\n", "alpha\nbeta\n"]')"
bases=$(psql_copy -c 'SELECT string_agg(v.number::text || chr(58) || f.delta_base::text, chr(44) ORDER BY v.number) FROM artifact_versions v JOIN artifact_version_forms f ON f.version_id = v.id')
check 'only a copied delta base beyond the newest whole version changes' "$(is "$bases" '1:2,2:3,3:4')"
metadata=$(psql_copy -c "SELECT schema_version::text || ':' || task_run_starts::text FROM artifact_version_forms WHERE version_id = '10000000-0000-4000-8000-000000000012'")
check 'repairing a base preserves its schema version and task runs' "$(is "$metadata" '20:{"check": 2}')"

psql_copy <<'SQL'
INSERT INTO corpus_copy_artifact_versions (id, artifact_id, number, markdown) VALUES
  ('10000000-0000-4000-8000-000000000031', '00000000-0000-4000-8000-000000000003', 1, NULL),
  ('10000000-0000-4000-8000-000000000032', '00000000-0000-4000-8000-000000000003', 2, E'alpha\n'),
  ('10000000-0000-4000-8000-000000000021', '00000000-0000-4000-8000-000000000002', 1, E'before\n'),
  ('10000000-0000-4000-8000-000000000022', '00000000-0000-4000-8000-000000000002', 2, NULL),
  ('10000000-0000-4000-8000-000000000023', '00000000-0000-4000-8000-000000000002', 3, E'alpha\n');
INSERT INTO corpus_copy_artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length)
VALUES
  ('10000000-0000-4000-8000-000000000031', 2, 2, '[[0,6]]', sha256(convert_to(E'other\n', 'UTF8')), 6),
  ('10000000-0000-4000-8000-000000000022', 2, 3, '[[0,6]]', sha256(convert_to(E'other\n', 'UTF8')), 6);
SQL
make_dumps

echo 'case: the first unreadable version refuses the copy without returning its text'
status=0
out=$(load_rows 2>&1) || status=$?
printf '%s\n' "$out"
check 'an unreadable version makes the load fail' "$(is "$status" 3)"
check 'the failure names the first document and its unreadable version' \
  "$(contains "$out" 'cannot read document 00000000-0000-4000-8000-000000000002 version 2')"
check 'the accessor reports the corrupt text' "$(contains "$out" 'sha256 mismatch')"
check 'the failure returns no stored text' "$(is "$(contains "$out" 'alpha')" false)"

mapfile -t tables < "$here/corpus-copy-tables.txt"
declare -A listed=()
source_path=$work/night
mkdir -p "$source_path"
for table in "${tables[@]}"; do
  listed[$table]=1
  [[ $table == artifact_version_forms ]] || touch "$source_path/$table.sql.gz"
done
night= omit=
night_pattern='^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
echo 'case: a night exported before artifact_version_forms is refused'
status=0
out=$(choose_files 2>&1) || status=$?
printf '%s\n' "$out"
check 'a night without forms is refused' "$(is "$status" 1)"
check 'the refusal names the missing table' "$(contains "$out" 'missing: artifact_version_forms')"
check 'the refusal reports no whole night' "$(contains "$out" 'no whole night in the source')"

summary 'corpus-copy version repair, read-all check and required forms export'
