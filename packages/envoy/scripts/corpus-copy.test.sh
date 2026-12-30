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

"$pg_bin/psql" -XqAt --no-password --set=ON_ERROR_STOP=1 "$admin_url" \
  --set=database="$database" --set=template="${CORPUS_COPY_TEST_TEMPLATE:-}" <<'SQL'
CREATE TEMP TABLE corpus_copy_test_template AS
SELECT :'template' AS requested, count(*) AS matches, min(datname::text) AS name
FROM pg_database
WHERE NOT datallowconn AND datconnlimit <> -2
  AND ((:'template' <> '' AND datname = :'template')
    OR (:'template' = '' AND datname ~ '^dispatch_shared_v1_[0-9a-f]{16}_[0-9a-f]{12}$'));
DO $$
DECLARE t record;
BEGIN
  SELECT * INTO t FROM corpus_copy_test_template;
  IF t.matches <> 1 THEN
    IF t.requested <> '' THEN
      RAISE EXCEPTION 'CORPUS_COPY_TEST_TEMPLATE % is not an existing valid sealed database', t.requested;
    END IF;
    RAISE EXCEPTION 'expected exactly one valid sealed shared template, found %; set CORPUS_COPY_TEST_TEMPLATE', t.matches;
  END IF;
END $$;
SELECT format('CREATE DATABASE %I TEMPLATE %I STRATEGY FILE_COPY', :'database', name)
FROM corpus_copy_test_template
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
: > "$report"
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
check 'loading the exported rows succeeds' "$(is "$status" 0)"
status=0
out=$(restore_version_texts 2>&1) || status=$?
printf '%s\n' "$out"
check 'scoped validation succeeds despite the unaffected wrong-digest control' "$(is "$status" 0)"
check 'orphan forms are accepted and counted' \
  "$(is "$(jq -cs '[.[] | select(.kind == "ignored" and .name == "artifact_version_forms") | .rows]' "$report")" '[1]')"
status=0
texts=$(psql_copy -c "SELECT jsonb_agg(artifact_version_text(artifact_id, number) ORDER BY number) FROM artifact_versions WHERE artifact_id = '00000000-0000-4000-8000-000000000001'" 2>&1) || status=$?
printf '%s\n' "$texts"
check 'versions 1 to 3 read as written after an equal-text save' "$(is "$status:$texts" '0:["beta\n", "alpha\nbeta\n", "alpha\nbeta\n"]')"
bases=$(psql_copy -c "SELECT string_agg(v.number::text || chr(58) || f.delta_base::text, chr(44) ORDER BY v.number) FROM artifact_versions v JOIN artifact_version_forms f ON f.version_id = v.id WHERE v.artifact_id = '00000000-0000-4000-8000-000000000001'")
check 'only a copied delta base beyond the newest whole version changes' "$(is "$bases" '1:2,2:3,3:4')"
metadata=$(psql_copy -c "SELECT schema_version::text || ':' || task_run_starts::text FROM artifact_version_forms WHERE version_id = '10000000-0000-4000-8000-000000000012'")
check 'repairing a base preserves its schema version and task runs' "$(is "$metadata" '20:{"check": 2}')"
texts=$(psql_copy -c "SELECT jsonb_agg(artifact_version_text(artifact_id, number) ORDER BY number) FROM artifact_versions WHERE artifact_id = '00000000-0000-4000-8000-000000000006'")
check 'copied whole text wins over its delta form on an absent newer version' \
  "$(is "$texts" '["alpha\n", "alpha\n"]')"
file_text=$(psql_copy -c "SELECT artifact_version_text('00000000-0000-4000-8000-000000000004', 1) IS NULL")
check 'a true file version is accepted and still reads no text' "$(is "$file_text" t)"
repaired_texts=$(psql_copy -c "SELECT jsonb_agg(artifact_version_text(artifact_id, number) ORDER BY number) FROM artifact_versions WHERE artifact_id = '00000000-0000-4000-8000-000000000007'")
check 'a repaired document without a whole-row delta form reads unchanged' \
  "$(is "$repaired_texts" '["alpha\n", "alpha\n", "alpha\n"]')"
bounded_text=$(psql_copy -c "SELECT artifact_version_text('00000000-0000-4000-8000-000000000009', 2) = E'alpha\n'")
check 'a structurally valid chain of exactly 15 steps is accepted' "$(is "$bounded_text" t)"
status=0
out=$(psql_copy 2>&1 <<'SQL'
SELECT octet_length(artifact_version_text('00000000-0000-4000-8000-000000000005', 1));
SQL
) || status=$?
check 'the unaffected wrong-digest control would fail an accessor reconstruction' "$(is "$status" 3)"
check 'the control fails on its digest, not a structural defect' "$(contains "$out" 'sha256 mismatch')"

echo 'case: an unaffected document has a missing middle-of-chain base'
psql_copy -c "SET session_replication_role = replica; DELETE FROM public.artifact_versions WHERE id = '10000000-0000-4000-8000-000000000083'"
status=0
out=$(restore_version_texts 2>&1) || status=$?
printf '%s\n' "$out"
check 'a missing base makes structural validation fail' "$(is "$status" 3)"
check 'the structural failure names the first affected document version' \
  "$(contains "$out" 'cannot read document 00000000-0000-4000-8000-000000000008 version 1')"
check 'the structural failure surfaces XX001' "$(contains "$out" 'XX001')"
load_rows

echo 'case: an unaffected delta names a file version as its base'
psql_copy -c "SET session_replication_role = replica; UPDATE public.artifact_versions SET markdown = NULL WHERE id = '10000000-0000-4000-8000-000000000084'"
status=0
out=$(restore_version_texts 2>&1) || status=$?
printf '%s\n' "$out"
check 'a file base makes structural validation fail' "$(is "$status" 3)"
check 'the file-base failure names its document and version' \
  "$(contains "$out" 'cannot read document 00000000-0000-4000-8000-000000000008 version 1')"
load_rows

echo 'case: an unaffected delta base does not increase'
psql_copy -c "SET session_replication_role = replica; UPDATE public.artifact_version_forms SET delta_base = 2 WHERE version_id = '10000000-0000-4000-8000-000000000082'"
status=0
out=$(restore_version_texts 2>&1) || status=$?
printf '%s\n' "$out"
check 'a nonincreasing base makes structural validation fail' "$(is "$status" 3)"
check 'the nonincreasing-base failure names its document and version' \
  "$(contains "$out" 'cannot read document 00000000-0000-4000-8000-000000000008 version 1')"
load_rows

echo 'case: an unaffected delta chain takes 16 steps'
psql_copy <<'SQL'
SET session_replication_role = replica;
INSERT INTO public.artifact_versions (id, artifact_id, number, markdown)
VALUES ('10000000-0000-4000-8000-000000000901', '00000000-0000-4000-8000-000000000009', 1, NULL);
INSERT INTO public.artifact_version_forms
  (version_id, text_form, delta_base, delta, text_sha256, text_length)
VALUES ('10000000-0000-4000-8000-000000000901', 2, 2, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6);
SQL
status=0
out=$(restore_version_texts 2>&1) || status=$?
printf '%s\n' "$out"
check 'a 16-step chain makes structural validation fail' "$(is "$status" 3)"
check 'the overlong-chain failure names its document and version' \
  "$(contains "$out" 'cannot read document 00000000-0000-4000-8000-000000000009 version 1')"
load_rows

echo 'case: a document selected only by base repair has a wrong digest'
psql_copy -c "SET session_replication_role = replica; UPDATE public.artifact_version_forms SET text_sha256 = sha256(convert_to(E'other\n', 'UTF8')) WHERE version_id = '10000000-0000-4000-8000-000000000072'"
status=0
out=$(restore_version_texts 2>&1) || status=$?
printf '%s\n' "$out"
check 'a repaired document gets full accessor validation' "$(is "$status" 3)"
check 'the repair-selected failure names its document and first unreadable version' \
  "$(contains "$out" 'cannot read document 00000000-0000-4000-8000-000000000007 version 1')"
check 'the repair-selected failure reports its digest mismatch' "$(contains "$out" 'sha256 mismatch')"
check 'the repair-selected failure returns no stored text' "$(is "$(contains "$out" 'alpha')" false)"
load_rows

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
  ('10000000-0000-4000-8000-000000000032', 2, 3, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6),
  ('10000000-0000-4000-8000-000000000022', 2, 3, '[[0,6]]', sha256(convert_to(E'other\n', 'UTF8')), 6),
  ('10000000-0000-4000-8000-000000000023', 2, 4, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6);
SQL
make_dumps

echo 'case: the first selected unreadable version refuses the copy without returning its text'
status=0
out=$(load_rows 2>&1) || status=$?
check 'row loading does not hide version validation' "$(is "$status" 0)"
status=0
out=$(restore_version_texts 2>&1) || status=$?
printf '%s\n' "$out"
check 'an unreadable selected version makes validation fail' "$(is "$status" 3)"
check 'the failure names the first selected document and its unreadable version' \
  "$(contains "$out" 'cannot read document 00000000-0000-4000-8000-000000000002 version 2')"
check 'the accessor reports the corrupt text' "$(contains "$out" 'sha256 mismatch')"
check 'the accessor failure surfaces XX001' "$(contains "$out" 'XX001')"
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

summary 'corpus-copy structural validation, selected reads, version repair and required forms export'
