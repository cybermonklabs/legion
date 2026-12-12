#!/usr/bin/env bash
# Exercise source selection, migration input, COPY filtering, the vector set catalog's tables, the
# rewrite's statements and the settings each server start carries, without starting PostgreSQL or
# contacting the network. The seeded round trip exercises the catalog SQL on PostgreSQL, and
# copy_run_job_test.py runs the current set's statements (corpus-copy-current-set.sql) on a server
# where one is set.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
fixture="$here/testdata/corpus-copy"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/bin" "$work/migrations" "$work/nights"
real_gunzip=$(command -v gunzip)
export COPY_TEST_WORK="$work" COPY_TEST_FIXTURE="$fixture" COPY_TEST_GUNZIP="$real_gunzip"

cat > "$work/bin/tool" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
work=$COPY_TEST_WORK
name=${0##*/}
printf '%s' "$name" >> "$work/calls"
printf ' %s' "$@" >> "$work/calls"
printf '\n' >> "$work/calls"
case $name in
  pg_config)
    case $1 in
      --version) printf 'PostgreSQL 18.7\n' ;;
      --pkglibdir) printf '%s/lib\n' "$work" ;;
      *) exit 2 ;;
    esac ;;
  initdb|pg_ctl|createdb) ;;
  gunzip) exec "$COPY_TEST_GUNZIP" "$@" ;;
  dispatch-migrate)
    [[ $# == 6 && $1 == --database-url && $3 == --versions-file && $5 == --migrations-dir ]]
    cp -- "$4" "$work/requested"
    missing=()
    while IFS= read -r version; do
      if [[ ! -f $6/$version.up.sql ]]; then missing+=("$version"); fi
    done < "$4"
    if ((${#missing[@]})); then
      printf 'dispatch-migrate: no migration in the supplied set carries these versions: [%s] (none applied)\n' "${missing[*]}" >&2
      exit 1
    fi
    cat "$4" ;;
  psql)
    [[ ${*: -2:1} != -c ]] || exit 0
    sql=$(cat)
    if [[ $sql == 'BEGIN; SET LOCAL session_replication_role = replica;'* ]]; then
      printf '%s\n' "$sql" >> "$work/loads"
    elif [[ $sql == 'SELECT name FROM unnest('* && -n ${COPY_TEST_MISSING:-} ]]; then
      printf '%s\n' "$COPY_TEST_MISSING"
    elif [[ $sql == *'UPDATE public.embedder_active SET identity'* ]]; then
      printf '%s\n' "$@" > "$work/rewrite-args"
      printf '%s\n' "$sql" > "$work/rewrite"
    fi ;;
  curl)
    url= out= page= prefix=
    while (($#)); do
      case $1 in
        http*) url=$1 ;;
        --output) out=$2; shift ;;
        pageToken@*) page=$(<"${1#*@}") ;;
        prefix=*) prefix=${1#*=} ;;
      esac
      shift
    done
    case $url in
      http://metadata.google.internal/*/email) printf '%s\n' "$COPY_TEST_EMAIL" ;;
      # The answer is built with jq, so no line of this file holds a token literal in JSON form.
      http://metadata.google.internal/*/token) jq -cn --arg token fixture-token '{access_token: $token}' ;;
      https://storage.googleapis.com/storage/v1/b/example-bucket/o*)
        IFS= read -r auth <&3
        [[ $auth == 'Authorization: Bearer fixture-token' ]]
        if [[ $url == */o ]]; then
          [[ $prefix == 'dump/' || $prefix == 'dump/2026-01-01/' ]]
          case $page in
            '') index=0 ;;
            'second+=page') index=1 ;;
            *) exit 2 ;;
          esac
          jq --arg prefix "$prefix" --argjson index "$index" \
            '.[$index] | .items |= map(select(.name | startswith($prefix)))' "$COPY_TEST_FIXTURE/gcs-list.json"
        else
          [[ $url == *'/o/dump%2F2026-01-01%2F'*.sql.gz\?alt=media\&generation=1729000000000017 ]]
          file=${url##*%2F}
          file=${file%%\?*}
          cp -- "$COPY_TEST_FIXTURE/pgdump/$file" "$out"
        fi ;;
      *) printf 'Unexpected curl URL: %s\n' "$url" >&2; exit 2 ;;
    esac ;;
  *) exit 2 ;;
esac
FAKE
chmod +x "$work/bin/tool"
for tool in curl gunzip psql initdb pg_ctl createdb pg_config dispatch-migrate; do
  ln -s tool "$work/bin/$tool"
done

# The real fixture has all its versions. The fake migrations know a middle version that
# this test night lacks, so applying through the highest would apply one version too many.
make_versions() {
  local directory=$1
  shift
  { printf 'COPY public.schema_migrations (version) FROM stdin;\n'; printf '%s\n' "$@"; printf '\\.\n'; } |
    gzip -n > "$directory/schema_migrations.sql.gz"
}
for version in 1 2 3; do touch "$work/migrations/$version.up.sql"; done
whole="$work/nights/2026-01-01"
partial="$work/nights/2026-01-02"
cp -R -- "$fixture/pgdump" "$whole"
make_versions "$whole" 1 3
cp -R -- "$whole" "$partial"
rm -- "$partial/comments.sql.gz"
foreign="$work/foreign"
cp -R -- "$whole" "$foreign"
printf 'COPY public.embedding_rate_limits (identity) FROM stdin;\nforbidden-row\n\\.\n' | gzip -n > "$foreign/embedding_rate_limits.sql.gz"
# A night that holds the vector set catalog, as vector-set-night.sh writes one from a Postgres on
# which the head's build moved search to a set of the new store, and a night holding part of it.
sets="$work/sets"
cp -R -- "$whole" "$sets"
printf '%s\n' 'COPY public.embedding_sets (id, store, identity, text_version, dimension, dropped_at) FROM stdin;' \
  $'1\tembeddings\t\\N\t1\t1536\t2026-01-01 00:00:00+00' $'2\tembedding_set_rows\tazure:example.invalid/embed-next\t2\t1024\t\\N' \
  '\.' "SELECT pg_catalog.setval('public.embedding_sets_id_seq', 2, true);" | gzip -n > "$sets/embedding_sets.sql.gz"
printf '%s\n' 'COPY public.embedding_set_rows (set_id, kind, id, text_snapshot, content_hash) FROM stdin;' \
  $'2\tissue\tACME-1\tExample issue\tabc' '\.' | gzip -n > "$sets/embedding_set_rows.sql.gz"
printf '%s\n' 'COPY public.embedding_set_moves (from_set_id, to_set_id, moved_at, to_lacking, to_failed, from_failed) FROM stdin;' \
  $'1\t2\t2026-01-01 00:00:00+00\t0\t0\t0' '\.' | gzip -n > "$sets/embedding_set_moves.sql.gz"
part_sets="$work/part_sets"
cp -R -- "$whole" "$part_sets"
cp -- "$sets/embedding_sets.sql.gz" "$part_sets/"
unknown="$work/unknown"
cp -R -- "$whole" "$unknown"
make_versions "$unknown" 1 3 998 999
wrong_copy="$work/wrong_copy"
cp -R -- "$whole" "$wrong_copy"
cp -- "$whole/issues.sql.gz" "$wrong_copy/comments.sql.gz"
bad_row="$work/bad_row"
cp -R -- "$whole" "$bad_row"
printf 'COPY public.projects (key) FROM stdin;\nACME\r\n\\.\n' | gzip -n > "$bad_row/projects.sql.gz"
bad_setval="$work/bad_setval"
cp -R -- "$whole" "$bad_setval"
printf 'COPY public.projects (key) FROM stdin;\nACME\n\\.\nSELECT pg_catalog.setval(NULL);\n' |
  gzip -n > "$bad_setval/projects.sql.gz"
incomplete_copy="$work/incomplete_copy"
cp -R -- "$whole" "$incomplete_copy"
printf 'COPY public.projects (key) FROM stdin;\nACME\n' | gzip -n > "$incomplete_copy/projects.sql.gz"
bad_version="$work/bad_version"
cp -R -- "$whole" "$bad_version"
make_versions "$bad_version" 1 not-a-version

status=0
run_copy() {
  : > "$work/calls"
  : > "$work/loads"
  rm -f -- "$work/requested" "$work/rewrite" "$work/rewrite-args"
  status=0
  COPY_TEST_EMAIL=${COPY_TEST_EMAIL:-eval@example.invalid} PATH="$work/bin:$PATH" \
    bash "${COPY_TEST_SCRIPT:-$here/corpus-copy.sh}" --pg-bin "$work/bin" --pg-data "$work" --port 55483 \
    --dispatch-migrate "$work/bin/dispatch-migrate" --migrations-dir "$work/migrations" \
    --report "$work/report" "$@" > "$work/out" 2> "$work/err" || status=$?
}
fail() {
  printf 'FAIL: %s (exit %s)\n' "$case_name" "$status" >&2
  cat "$work/err" "$work/out" >&2
  exit 1
}
pass() { printf 'PASS: %s\n' "$case_name"; }
report_has() { jq -es "any(.[]; $1)" "$work/report" > /dev/null; }
# loaded TABLE... succeeds when each TABLE's COPY block was loaded into its truncated table.
loaded() {
  local table
  for table in "$@"; do
    [[ $(<"$work/loads") == *$'TRUNCATE public.'"$table"$' CASCADE;\nCOPY public.'"$table"' ('* ]] || return 1
  done
}
# restored_tables LIST succeeds when the restore's tables, whose keys, indexes and sequences it
# sets after the load, are LIST (comma-separated): every psql call that names them names LIST.
restored_tables() {
  local line named=false
  while IFS= read -r line; do
    [[ $line == *' --set=tables='* ]] || continue
    [[ $line == *" --set=tables=$1" ]] || return 1
    named=true
  done < "$work/calls"
  $named
}
# reported_files NIGHT TABLE... succeeds when the report names each TABLE's file of NIGHT.
reported_files() {
  local night=$1 table
  shift
  for table in "$@"; do
    report_has ".kind == \"file\" and .name == \"$night/$table.sql.gz\"" || return 1
  done
}
mapfile -t inventory < "$here/corpus-copy-tables.txt"
export_tables=$(IFS=,; printf '%s' "${inventory[*]:1}")
set_tables=(embedding_sets embedding_set_rows embedding_set_moves)

case_name='the newest whole night is chosen and a newer partial one is named'
run_copy --source "$work/nights" --no-textsearch
[[ $status == 0 ]] &&
  report_has '.kind == "night" and .night == "2026-01-02" and .missing == ["comments"]' &&
  report_has '.kind == "night" and .night == "2026-01-01" and .status == "selected"' || fail
pass

case_name='a named partial night is refused naming its table'
run_copy --source "$work/nights" --night 2026-01-02 --no-textsearch
[[ $status == 1 && ! -s $work/loads ]] && grep -Fq 'missing: comments' "$work/err" || fail
pass

case_name='omit_table hides a file of the chosen night'
run_copy --source "$work/nights" --omit-table issues --no-textsearch
[[ $status == 1 && ! -s $work/loads ]] && grep -Fq 'missing issues.sql.gz in night 2026-01-01' "$work/err" || fail
pass

case_name='a COPY block and its setval lines are kept, and nothing else, from the pg_dump fixture'
run_copy --source "$whole" --no-textsearch
[[ $status == 0 ]] && grep -q '^COPY public.issues ' "$work/loads" &&
  grep -q $'^ACME-1\tACME\t1\tExample issue\t' "$work/loads" &&
  grep -Eq '^SELECT pg_catalog\.setval\(.*search_term_queue.*\);$' "$work/loads" &&
  [[ $(<"$work/loads") == *$'BEGIN; SET LOCAL session_replication_role = replica;\nTRUNCATE public.issues CASCADE;\nCOPY public.issues ('* ]] &&
  ! grep -Eq '^((CREATE|ALTER|COMMENT|COPY public.schema_migrations) |\\(un)?restrict|SET statement_timeout)' "$work/loads" || fail
pass

case_name='a COPY of another table is refused'
run_copy --source "$wrong_copy" --no-textsearch
[[ $status == 1 ]] && grep -Fq 'comments.sql.gz: COPY targets another table: public.issues' "$work/err" &&
  report_has '.kind == "refused" and .message == "comments.sql.gz: COPY targets another table: public.issues"' || fail
pass

case_name='a malformed COPY row never reaches psql and the file is not committed'
run_copy --source "$bad_row" --no-textsearch
[[ $status == 1 ]] && grep -Fq 'projects.sql.gz: unexpected byte in COPY data' "$work/err" &&
  report_has '.kind == "refused" and .message == "projects.sql.gz: unexpected byte in COPY data"' &&
  ! grep -Eq '^ACME|^COMMIT;' "$work/loads" || fail
pass

case_name='a malformed setval is refused and the file is not committed'
run_copy --source "$bad_setval" --no-textsearch
[[ $status == 1 ]] &&
  report_has '.kind == "refused" and .message == "projects.sql.gz: unexpected setval statement"' &&
  ! grep -Eq '^SELECT pg_catalog.setval|^COMMIT;' "$work/loads" || fail
pass

case_name='an incomplete COPY block is refused and the file is not committed'
run_copy --source "$incomplete_copy" --no-textsearch
[[ $status == 1 ]] &&
  report_has '.kind == "refused" and .message == "projects.sql.gz: missing or incomplete COPY block"' &&
  ! grep -q '^COMMIT;' "$work/loads" || fail
pass

case_name='an invalid migration version is refused before migrating'
run_copy --source "$bad_version" --no-textsearch
[[ $status == 1 && ! -s $work/loads && ! -e $work/requested ]] &&
  report_has '.kind == "refused" and .message == "schema_migrations.sql.gz: invalid migration version"' || fail
pass

case_name='a file outside the list is ignored and named'
run_copy --source "$foreign" --no-textsearch
[[ $status == 0 ]] && report_has '.kind == "ignored" and (.name | endswith("/embedding_rate_limits.sql.gz"))' &&
  ! grep -Eq 'embedding_rate_limits|forbidden-row' "$work/calls" "$work/loads" || fail
pass

case_name='a night without the vector set catalog restores the export'"'"'s tables alone'
run_copy --source "$whole" --no-textsearch
[[ $status == 0 ]] && restored_tables "$export_tables" && loaded "${inventory[@]:1}" &&
  ! grep -q 'embedding_set' "$work/loads" && ! report_has '.kind == "file" and (.name | contains("embedding_set"))' || fail
pass

case_name='a night with the vector set catalog loads its three tables and moves the sequence past their ids'
run_copy --source "$sets" --no-textsearch
# The dump's own setval reaches psql, and the three tables are among the restore's tables, whose
# sequences the restore sets past the loaded ids once every table is loaded.
[[ $status == 0 ]] && loaded "${set_tables[@]}" &&
  restored_tables "$export_tables,embedding_sets,embedding_set_rows,embedding_set_moves" &&
  grep -Fxq "SELECT pg_catalog.setval('public.embedding_sets_id_seq', 2, true);" "$work/loads" &&
  report_has '.kind == "timing" and .part == "sequences" and .status == 0' &&
  reported_files local "${set_tables[@]}" && ! report_has '.kind == "ignored"' || fail
pass

case_name='a night holding part of the vector set catalog is partial and names the rest'
run_copy --source "$part_sets" --no-textsearch
[[ $status == 1 && ! -s $work/loads ]] &&
  report_has '.kind == "night" and .night == "local" and .missing == ["embedding_set_rows","embedding_set_moves"]' || fail
pass

case_name='the rewrite names the current set by the identity, and a forced whole embedding deletes it'
current_set_sql=$(<"$here/corpus-copy-current-set.sql")
run_copy --source "$sets" --no-textsearch --rewrite-identity azure:example.invalid/embed-copy
[[ $status == 0 ]] && grep -Fxq -- '--set=identity=azure:example.invalid/embed-copy' "$work/rewrite-args" &&
  grep -Fxq -- '--set=forced=false' "$work/rewrite-args" &&
  [[ $(<"$work/rewrite") == *$'public.search_coverage_filled;\n'"$current_set_sql"$'\nCOMMIT;\n'* ]] || fail
run_copy --source "$sets" --no-textsearch --rewrite-identity copy-run:forced:1 --force-embedding
[[ $status == 0 ]] && grep -Fxq -- '--set=identity=copy-run:forced:1' "$work/rewrite-args" &&
  grep -Fxq -- '--set=forced=true' "$work/rewrite-args" &&
  [[ $(<"$work/rewrite") == *"$current_set_sql"* ]] || fail
pass

case_name='a forced whole embedding needs an identity to rewrite to'
run_copy --source "$sets" --no-textsearch --force-embedding
[[ $status == 2 && ! -e $work/rewrite ]] && grep -Fq -- '--force-embedding needs --rewrite-identity' "$work/err" || fail
pass

case_name='a night missing an earlier migration restores with exactly its versions'
run_copy --source "$whole" --no-textsearch
[[ $status == 0 && $(<"$work/requested") == $'1\n3' ]] &&
  report_has '.kind == "versions" and .versions == [1,3]' &&
  ! grep -q -- '--through' "$work/calls" || fail
pass

case_name='an export version the tree lacks is refused'
run_copy --source "$unknown" --no-textsearch
[[ $status == 1 && ! -s $work/loads ]] &&
  grep -Fq 'dispatch-migrate: no migration in the supplied set carries these versions: [998 999] (none applied)' "$work/err" &&
  report_has '.kind == "refused" and .message == "schema_migrations.sql.gz: no migration in the supplied set carries these versions: [998 999] (none applied)"' ||
  fail
pass

case_name='a listed table the schema lacks is refused'
COPY_TEST_MISSING=asks run_copy --source "$whole" --no-textsearch
[[ $status == 1 && ! -s $work/loads ]] && grep -Fq 'migrated schema lacks listed table(s): asks' "$work/err" &&
  report_has '.kind == "refused" and .message == "migrated schema lacks listed table(s): asks"' || fail
pass

case_name='the pg_textsearch library missing is refused by name'
run_copy --source "$whole"
[[ $status == 1 && ! -s $work/loads ]] && grep -Fq 'missing PostgreSQL library pg_textsearch' "$work/err" || fail
pass

# compression_off succeeds when the last run started a server twice, once to restore and once
# after the restore, and each start preloads pg_textsearch and sets its segment compression off.
compression_off() {
  local line starts=0
  while IFS= read -r line; do
    [[ $line == 'pg_ctl '*' -w start' ]] || continue
    starts=$((starts + 1))
    [[ $line == *' -c shared_preload_libraries=pg_textsearch '* &&
      $line == *' -c pg_textsearch.compress_segments=off '* ]] || return 1
  done < "$work/calls"
  ((starts == 2))
}
mkdir -p "$work/lib"
: > "$work/lib/pg_textsearch.so"

case_name='each server start, the restart among them, runs with pg_textsearch.compress_segments off'
run_copy --source "$whole"
[[ $status == 0 ]] && compression_off || fail
pass

case_name='control: a copy of the script without that setting starts both servers without it, which the check refuses'
mutant="$work/mutant"
mkdir "$mutant"
cp -- "$here/corpus-copy-tables.txt" "$here/corpus-copy-current-set.sql" "$mutant/"
script=$(<"$here/corpus-copy.sh")
setting=' -c pg_textsearch.compress_segments=off'
[[ $script == *"$setting"* ]] || fail
printf '%s\n' "${script//"$setting"/}" > "$mutant/corpus-copy.sh"
COPY_TEST_SCRIPT="$mutant/corpus-copy.sh" run_copy --source "$whole"
[[ $status == 0 && $(grep -c '^pg_ctl .* -w start$' "$work/calls") == 2 ]] &&
  ! grep -Fq -- "$setting" "$work/calls" && ! compression_off || fail
rm -- "$work/lib/pg_textsearch.so"
pass

case_name='a local directory restores without contacting metadata or Cloud Storage'
run_copy --source "$foreign" --no-textsearch
[[ $status == 0 && $(<"$work/out") == 'DATABASE_URL=postgresql://postgres@127.0.0.1:55483/dispatch_corpus?sslmode=disable' ]] &&
  ! grep -q '^curl ' "$work/calls" || fail
pass

case_name='a bucket source under another account is refused before contacting Cloud Storage'
COPY_TEST_EMAIL=other@example.invalid run_copy --source gs://example-bucket/dump --account eval@example.invalid --no-textsearch
[[ $status == 1 && ! -s $work/loads ]] &&
  grep -Fq "metadata account 'other@example.invalid'; evaluation account 'eval@example.invalid' required" "$work/err" &&
  report_has '.kind == "refused" and (.message | startswith("metadata account"))' &&
  ! grep -Eq 'storage.googleapis.com|/default/token' "$work/calls" || fail
pass

case_name='a bucket lists every page and downloads only the selected tables by generation'
# This case restores the unmodified pg_dump version list, without using the real catalog.
while IFS=$'\t' read -r version _; do
  [[ $version =~ ^[0-9]+$ ]] || continue
  touch "$work/migrations/$version.up.sql"
done < <("$real_gunzip" -c "$fixture/pgdump/schema_migrations.sql.gz")
run_copy --source gs://example-bucket/dump --account eval@example.invalid --no-textsearch
[[ $status == 0 ]] && report_has '.kind == "account" and .email == "eval@example.invalid"' &&
  report_has '.kind == "night" and .night == "2026-01-02" and .status == "partial"' &&
  report_has '.kind == "file" and .name == "dump/2026-01-01/projects.sql.gz" and .generation == "1729000000000017" and .timeCreated == "2026-01-01T02:00:00.000Z"' &&
  report_has '.kind == "ignored" and (.name | endswith("/embedding_rate_limits.sql.gz"))' &&
  [[ $(jq -s '[.[] | select(.kind == "file")] | length' "$work/report") == 27 ]] &&
  ! grep -Eq 'fixture-token|embedding_rate_limits.sql.gz\?' "$work/calls" || fail
pass

case_name='a bucket with a named night lists only that prefix'
run_copy --source gs://example-bucket/dump --account eval@example.invalid --night 2026-01-01 --no-textsearch
[[ $status == 0 ]] &&
  [[ $(grep -c 'prefix=dump/2026-01-01/' "$work/calls") == 2 ]] &&
  ! grep -Fq 'prefix=dump/ ' "$work/calls" &&
  report_has '.kind == "night" and .night == "2026-01-01" and .status == "selected"' &&
  [[ $(jq -s '[.[] | select(.kind == "file")] | length' "$work/report") == 27 ]] || fail
pass
