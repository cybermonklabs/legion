#!/usr/bin/env bash
set -euo pipefail

here="$PWD/packages/envoy/scripts"
fixture="$here/testdata/corpus-copy"
work=$(mktemp -d)
mkdir "$work/bin" "$work/migrations" "$work/nights"
real_gunzip=$(command -v gunzip)
export COPY_TEST_WORK="$work" COPY_TEST_FIXTURE="$work/fake" COPY_TEST_GUNZIP="$real_gunzip"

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
          file=${url##*%2F}
          file=${file%%\?*}
          generation=1729000000000017
          if [[ $file == search_items_fill.sql.gz ]]; then generation=1729000000000018; fi
          [[ $url == *"/o/dump%2F2026-01-01%2F$file?alt=media&generation=$generation" ]]
          if [[ $file == "${COPY_TEST_STALE:-}" ]]; then exit 22; fi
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

make_versions() {
  local directory=$1
  shift
  { printf 'COPY public.schema_migrations (version) FROM stdin;\n'; printf '%s\n' "$@"; printf '\\.\n'; } |
    gzip -n > "$directory/schema_migrations.sql.gz"
}
status=0
run_copy() {
  : > "$work/calls"
  : > "$work/loads"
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

whole="$work/fake/pgdump"
mkdir -p "$work/fake"
cp -RL -- "$fixture/pgdump" "$whole"
chmod -R u+w -- "$whole"
versions=(1 3 20261101182501 20261109120100 20261117100016 20261124011834 20261201082431 20261203101734 20261204124952 20261205103102 20261206010102 20261206095644)
for version in 2 "${versions[@]}"; do touch "$work/migrations/$version.up.sql"; done
case_name='an older directory lacking the keyword data stops before migration'
run_copy --source "$whole" --no-textsearch
[[ $status == 1 && ! -s $work/loads && ! -e $work/requested ]] && report_has '.kind=="night" and .missing==["search_items"]' || fail
pass
printf 'COPY public.search_items (kind, id) FROM stdin;\nissue\tACME-1\n\\.\n' | gzip -n > "$whole/search_items.sql.gz"
case_name='a keyword file alone does not certify the ten creator versions'
run_copy --source "$whole" --no-textsearch
[[ $status == 1 && ! -s $work/loads && ! -e $work/requested ]] && report_has '.kind=="refused" and (.message|contains("20261201082431"))' || fail
pass
make_versions "$whole" "${versions[@]}"
printf 'COPY public.embedding_sets (id) FROM stdin;\nforbidden-row\n\\.\n' | gzip -n > "$whole/embedding_sets.sql.gz"
case_name='local selection loads the keyword row, ignores the extra file, and preserves the exact ledger gap without networking'
run_copy --source "$whole" --no-textsearch
[[ $status == 0 ]] && report_has '.kind == "ignored" and (.name | endswith("/embedding_sets.sql.gz"))' &&
   grep -Fq $'issue\tACME-1' "$work/loads" && grep -Fq 'COPY public.issues (' "$work/loads" &&
   ! grep -Eq '^curl |embedding_sets|forbidden-row|--through' "$work/calls" "$work/loads" &&
   diff -u <(printf '%s\n' "${versions[@]}") "$work/requested" || fail
pass
case_name='historical builds reject a missing marker even though migration would seed done'
run_copy --source "$whole" --require-search-fill --no-textsearch
[[ $status == 1 && ! -s $work/loads && ! -e $work/requested ]] && report_has '.kind=="night" and .missing==["search_items_fill"]' || fail
pass
historical="$work/historical"
cp -R -- "$whole" "$historical"
printf 'COPY public.search_items_fill (singleton, done) FROM stdin;\nt\tt\n\\.\n' | gzip -n > "$historical/search_items_fill.sql.gz"
case_name='an incompatible schema with a stray marker is refused before migration'
make_versions "$historical" "${versions[@]}" 20261228100954
run_copy --source "$historical" --require-search-fill --no-textsearch
[[ $status == 1 && ! -s $work/loads && ! -e $work/requested ]] && report_has '.kind=="refused" and (.message|contains("20261228100954"))' || fail
pass
make_versions "$historical" "${versions[@]}"
case_name='the omitted marker names the missing file before migration'
run_copy --source "$historical" --require-search-fill --omit-table search_items_fill --no-textsearch
[[ $status == 1 && ! -s $work/loads && ! -e $work/requested ]] &&
  report_has '.kind=="night" and .missing==["search_items_fill"]' &&
  report_has '.kind=="refused" and (.message|contains("search_items_fill.sql.gz"))' || fail
pass
case_name='a marker in another night cannot complete the requested night'
cp -R -- "$whole" "$work/nights/2026-01-02"
cp -R -- "$historical" "$work/nights/2026-01-01"
run_copy --source "$work/nights" --night 2026-01-02 --require-search-fill --no-textsearch
[[ $status == 1 && ! -s $work/loads && ! -e $work/requested ]] &&
  report_has '.kind=="night" and .night=="2026-01-02" and .missing==["search_items_fill"]' || fail
pass
case_name='historical placement loads keyword data and progress from the same local source'
run_copy --source "$historical" --require-search-fill --no-textsearch
[[ $status == 0 ]] && grep -Fq 'COPY public.search_items_fill (' "$work/loads" && grep -Fq $'issue\tACME-1' "$work/loads" && diff -u <(printf '%s\n' "${versions[@]}") "$work/requested" || fail
pass
unknown="$work/unknown"
cp -R -- "$whole" "$unknown"
make_versions "$unknown" "${versions[@]}" 998 999
case_name='an export version the tree lacks is refused'
run_copy --source "$unknown" --no-textsearch
[[ $status == 1 && ! -s $work/loads ]] &&
  grep -Fq 'dispatch-migrate: no migration in the supplied set carries these versions: [998 999] (none applied)' "$work/err" &&
  report_has '.kind == "refused" and .message == "schema_migrations.sql.gz: no migration in the supplied set carries these versions: [998 999] (none applied)"' ||
  fail
pass
case_name='a bucket source under another account is refused before contacting Cloud Storage'
COPY_TEST_EMAIL=other@example.invalid run_copy --source gs://example-bucket/dump --account eval@example.invalid --no-textsearch
[[ $status == 1 && ! -s $work/loads ]] &&
  grep -Fq "metadata account 'other@example.invalid'; evaluation account 'eval@example.invalid' required" "$work/err" &&
  report_has '.kind == "refused" and (.message | startswith("metadata account"))' &&
  ! grep -Eq 'storage.googleapis.com|/default/token' "$work/calls" || fail
pass

jq '.[1].items += [(.[1].items[0] | .name="dump/2026-01-01/search_items.sql.gz")]' "$fixture/gcs-list.json" > "$work/fake/gcs-list.json"
case_name='the paged listing selects one older complete night and downloads the keyword data by generation'
run_copy --source gs://example-bucket/dump --account eval@example.invalid --no-textsearch
[[ $status == 0 ]] && report_has '.kind=="night" and .status=="partial" and .night=="2026-01-02"' &&
   report_has '.kind=="night" and .status=="selected" and .night=="2026-01-01"' &&
   report_has '.kind=="file" and .name=="dump/2026-01-01/search_items.sql.gz" and .generation=="1729000000000017"' &&
   grep -Fq $'issue\tACME-1' "$work/loads" && ! grep -Eq 'embedding_sets.sql.gz\?|fixture-token' "$work/calls" || fail
pass

case_name='bucket selection refuses a missing keyword marker before any download'
run_copy --source gs://example-bucket/dump --night 2026-01-01 --account eval@example.invalid --require-search-fill --no-textsearch
[[ $status == 1 && ! -s $work/loads && ! -e $work/requested ]] &&
  report_has '.kind=="night" and .missing==["search_items_fill"]' && ! grep -q 'alt=media' "$work/calls" || fail
pass
cp -- "$historical/search_items_fill.sql.gz" "$whole/"
jq '.[1].items += [(.[1].items[0] | .name="dump/2026-01-01/search_items_fill.sql.gz" | .generation="1729000000000018")]' \
  "$work/fake/gcs-list.json" > "$work/pages"
mv -- "$work/pages" "$work/fake/gcs-list.json"
case_name='an unavailable marker generation stops the restore before migration'
COPY_TEST_STALE=search_items_fill.sql.gz run_copy --source gs://example-bucket/dump --night 2026-01-01 --account eval@example.invalid --require-search-fill --no-textsearch
[[ $status != 0 && ! -s $work/loads && ! -e $work/requested ]] &&
  grep -Fq 'search_items_fill.sql.gz?alt=media&generation=1729000000000018' "$work/calls" &&
  ! report_has '.kind=="file" and (.name|endswith("/search_items_fill.sql.gz"))' || fail
pass
case_name='a measured bucket restore uses both listed generations from the selected night'
run_copy --source gs://example-bucket/dump --night 2026-01-01 --account eval@example.invalid --require-search-fill --no-textsearch
[[ $status == 0 ]] && report_has '.kind=="night" and .status=="selected" and .night=="2026-01-01"' &&
  report_has '.kind=="file" and .name=="dump/2026-01-01/search_items.sql.gz" and .generation=="1729000000000017"' &&
  report_has '.kind=="file" and .name=="dump/2026-01-01/search_items_fill.sql.gz" and .generation=="1729000000000018"' &&
  grep -Fq 'COPY public.search_items_fill (' "$work/loads" && grep -Fq $'issue\tACME-1' "$work/loads" || fail
pass
