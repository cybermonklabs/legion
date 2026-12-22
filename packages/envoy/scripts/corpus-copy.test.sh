#!/usr/bin/env bash
# Exercise source selection, migration input, COPY filtering and the backlink count's mark after
# the load without starting PostgreSQL or contacting the network. The seeded round trip exercises
# the catalog SQL on PostgreSQL.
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
    elif [[ $sql == *issue_backlink_mark_every_issue* ]]; then
      printf '%s\n' "$sql" >> "$work/marks"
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
# A remote executor hands the fixture in read-only (#11353), and every night below is a copy of
# this one whose files the test then writes, so the copy is made writable first.
cp -R -- "$fixture/pgdump" "$whole" && chmod -R u+w -- "$whole" || exit 1
make_versions "$whole" 1 3
cp -R -- "$whole" "$partial"
rm -- "$partial/comments.sql.gz"
foreign="$work/foreign"
cp -R -- "$whole" "$foreign"
printf 'COPY public.embedding_sets (id) FROM stdin;\nforbidden-row\n\\.\n' | gzip -n > "$foreign/embedding_sets.sql.gz"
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
forms="$work/forms"
cp -R -- "$whole" "$forms"
printf 'COPY public.artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length, schema_version) FROM stdin;\n%s\t\\N\t\\N\t\\N\t\\N\t\\N\t20\n\\.\n' \
  00000000-0000-4000-8000-000000000001 | gzip -n > "$forms/artifact_version_forms.sql.gz"
forms_partial="$work/forms_partial"
cp -R -- "$forms" "$forms_partial"
rm -- "$forms_partial/artifact_versions.sql.gz"

status=0
run_copy() {
  : > "$work/calls"
  : > "$work/loads"
  : > "$work/marks"
  rm -f -- "$work/requested"
  status=0
  COPY_TEST_EMAIL=${COPY_TEST_EMAIL:-eval@example.invalid} PATH="$work/bin:$PATH" \
    bash "$here/corpus-copy.sh" --pg-bin "$work/bin" --pg-data "$work" --port 55483 \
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

case_name='the newest whole night is chosen and a newer partial one is named'
run_copy --source "$work/nights" --no-textsearch
[[ $status == 0 ]] &&
  report_has '.kind == "night" and .night == "2026-01-02" and .missing == ["comments"]' &&
  report_has '.kind == "night" and .night == "2026-01-01" and .status == "selected"' || fail
pass

case_name='both restore server starts disable textsearch segment compression'
mkdir -p "$work/lib"
touch "$work/lib/pg_textsearch.so"
run_copy --source "$whole"
[[ $status == 0 && $(grep -c '^pg_ctl .*pg_textsearch.compress_segments=off' "$work/calls") == 2 ]] || fail
rm -- "$work/lib/pg_textsearch.so"
pass

case_name='a named partial night is refused naming its table'
run_copy --source "$work/nights" --night 2026-01-02 --no-textsearch
[[ $status == 1 && ! -s $work/loads ]] && grep -Fq 'missing: comments' "$work/err" || fail
pass

case_name='omit_table hides a file of the chosen night'
run_copy --source "$work/nights" --omit-table issues --no-textsearch
[[ $status == 1 && ! -s $work/loads ]] && grep -Fq 'missing issues.sql.gz in night 2026-01-01' "$work/err" || fail
pass

case_name='an optional table is restored beside its listed neighbour where the night holds its file'
run_copy --source "$forms" --no-textsearch
[[ $status == 0 ]] && report_has '.kind == "file" and .name == "local/artifact_version_forms.sql.gz"' &&
  grep -q '^COPY public.artifact_version_forms (version_id, ' "$work/loads" &&
  grep -q $'^00000000-0000-4000-8000-000000000001\t' "$work/loads" &&
  grep -q -- '--set=tables=projects,issues,artifacts,artifact_versions,artifact_version_forms,comments,' "$work/calls" || fail
pass

case_name='a night without an optional table is whole and restores every other table without it'
run_copy --source "$whole" --no-textsearch
[[ $status == 0 ]] && report_has '.kind == "night" and .night == "2026-01-01" and .status == "selected"' &&
  grep -q -- '--set=tables=projects,issues,artifacts,artifact_versions,comments,' "$work/calls" &&
  ! grep -q artifact_version_forms "$work/calls" "$work/loads" "$work/report" || fail
pass

case_name='a night that holds an optional table is still partial without a required one'
run_copy --source "$forms_partial" --no-textsearch
[[ $status == 1 && ! -s $work/loads ]] &&
  report_has '.kind == "night" and .night == "local" and .status == "partial" and .missing == ["artifact_versions"]' || fail
pass

case_name='omit_table names only a required table'
run_copy --source "$forms" --omit-table artifact_version_forms --no-textsearch
[[ $status == 2 && ! -s $work/loads ]] && grep -Fq 'optional --omit-table' "$work/err" || fail
pass

case_name='a COPY block and its setval lines are kept, and nothing else, from the pg_dump fixture'
run_copy --source "$whole" --no-textsearch
[[ $status == 0 ]] && grep -q '^COPY public.issues ' "$work/loads" &&
  grep -q $'^ACME-1\tACME\t1\tExample issue\t' "$work/loads" &&
  grep -Eq '^SELECT pg_catalog\.setval\(.*search_term_queue.*\);$' "$work/loads" &&
  [[ $(<"$work/loads") == *$'BEGIN; SET LOCAL session_replication_role = replica;\nTRUNCATE public.issues CASCADE;\nCOPY public.issues ('* ]] &&
  ! grep -Eq '^((CREATE|ALTER|COMMENT|COPY public.schema_migrations) |\\(un)?restrict|SET statement_timeout)' "$work/loads" || fail
pass

case_name='the rows loaded and pruned under replica end with a mark of every issue, before the restart'
run_copy --source "$whole" --no-textsearch
[[ $status == 0 ]] &&
  jq -es '[.[] | select(.kind == "timing") | .part] as $parts | ($parts | index("mark")) as $mark
    | $mark != null and $mark > ($parts | index("load")) and $mark > ($parts | index("keys"))
      and $mark < ($parts | index("restart"))' "$work/report" > /dev/null &&
  grep -Fq "IF to_regprocedure('public.issue_backlink_mark_every_issue(text)') IS NOT NULL THEN" "$work/marks" &&
  grep -Fxq "    PERFORM public.issue_backlink_mark_every_issue('restore');" "$work/marks" || fail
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
[[ $status == 0 ]] && report_has '.kind == "ignored" and (.name | endswith("/embedding_sets.sql.gz"))' &&
  ! grep -Eq 'embedding_sets|forbidden-row' "$work/calls" "$work/loads" || fail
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
  report_has '.kind == "ignored" and (.name | endswith("/embedding_sets.sql.gz"))' &&
  [[ $(jq -s '[.[] | select(.kind == "file")] | length' "$work/report") == 27 ]] &&
  ! grep -Eq 'fixture-token|embedding_sets.sql.gz\?' "$work/calls" || fail
pass

case_name='a bucket with a named night lists only that prefix'
run_copy --source gs://example-bucket/dump --account eval@example.invalid --night 2026-01-01 --no-textsearch
[[ $status == 0 ]] &&
  [[ $(grep -c 'prefix=dump/2026-01-01/' "$work/calls") == 2 ]] &&
  ! grep -Fq 'prefix=dump/ ' "$work/calls" &&
  report_has '.kind == "night" and .night == "2026-01-01" and .status == "selected"' &&
  [[ $(jq -s '[.[] | select(.kind == "file")] | length' "$work/report") == 27 ]] || fail
pass
