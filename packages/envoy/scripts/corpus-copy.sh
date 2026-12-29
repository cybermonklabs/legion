#!/usr/bin/env bash
set -euo pipefail
set +x
umask 077

reporting=false
fail() {
  printf 'corpus-copy: %s\n' "$*" >&2
  if $reporting; then jq -cn --arg message "$*" '{kind: "refused", $message}' >> "$report" || true; fi
  exit 1
}
usage_error() { printf 'corpus-copy: %s\nSee the usage in corpus-copy.sh.\n' "$*" >&2; exit 2; }

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
table_list="$here/corpus-copy-tables.txt"
[[ -f $table_list && -r $table_list ]] && mapfile -t lines < "$table_list" &&
  ((${#lines[@]})) || fail 'cannot read a nonempty corpus-copy-tables.txt'
tables=() data_tables=()
declare -A listed=()
for line in "${lines[@]}"; do
  [[ $line =~ ^([a-z_]+)( optional)?$ ]] || fail 'invalid line in corpus-copy-tables.txt'
  table=${BASH_REMATCH[1]} kind=required
  [[ -z ${BASH_REMATCH[2]} ]] || kind=optional
  tables+=("$table")
  listed["$table"]=$kind
done
# These come in embeddings.sql.gz, because one dump run reads one snapshot. Between two runs, a
# waiting text can get its vector and lose its queue row: the copy would then hold the vector of the
# text before, with nothing to show that it is old.
waiting_tables=(embedding_queue search_upkeep_switched)
waiting_found=() waiting_needed=f
declare -A created_at=()

source_path= account= night= pg_data= port= migrate= migrations_dir= rewrite= report= omit=
pg_bin=${PG_BIN:-}
no_textsearch=false
while (($#)); do
  case $1 in
    --source|--account|--night|--pg-data|--port|--pg-bin|--dispatch-migrate|--migrations-dir|--rewrite-identity|--report|--omit-table)
      [[ -n ${2:-} && $2 != --* ]] || usage_error "missing value for $1" ;;
    --no-textsearch) ;;
    *) usage_error "unknown argument: $1" ;;
  esac
  case $1 in
    --source) source_path=$2 ;;
    --account) account=$2 ;;
    --night) night=$2 ;;
    --pg-data) pg_data=$2 ;;
    --port) port=$2 ;;
    --pg-bin) pg_bin=$2 ;;
    --dispatch-migrate) migrate=$2 ;;
    --migrations-dir) migrations_dir=$2 ;;
    --rewrite-identity) rewrite=$2 ;;
    --report) report=$2 ;;
    --omit-table) omit=$2 ;;
    --no-textsearch) no_textsearch=true; shift; continue ;;
  esac
  shift 2
done
[[ -n $source_path ]] || usage_error '--source is required'
[[ -n $pg_data ]] || usage_error '--pg-data is required'
[[ -n $port ]] || usage_error '--port is required'
[[ -n $migrate ]] || usage_error '--dispatch-migrate is required'
[[ -n $migrations_dir ]] || usage_error '--migrations-dir is required'
[[ -n $report ]] || usage_error '--report is required'
[[ $port =~ ^[0-9]{1,5}$ ]] && ((10#$port > 0 && 10#$port <= 65535)) || usage_error 'invalid --port'
port=$((10#$port))
night_pattern='^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
[[ -z $night || $night =~ $night_pattern ]] || usage_error 'expected --night YYYY-MM-DD'
[[ -z $omit || ( $omit =~ ^[a-z_]+$ && ${listed[$omit]:-} == required ) ]] || usage_error 'unknown or optional --omit-table'
[[ -d $migrations_dir ]] || usage_error '--migrations-dir is not a directory'
command -v "$migrate" >/dev/null || usage_error '--dispatch-migrate is not executable'
if [[ $source_path == gs://* ]]; then
  [[ $source_path =~ ^gs://([a-z0-9._-]+)/(.+)$ ]] || usage_error 'expected --source gs://BUCKET/PREFIX'
  bucket=${BASH_REMATCH[1]} prefix=${BASH_REMATCH[2]%/}/
  [[ -n $account ]] || usage_error '--account is required for a bucket source'
else
  [[ -d $source_path ]] || usage_error '--source must be a directory or gs://BUCKET/PREFIX'
fi

if [[ -z $pg_bin ]]; then pg_bin=$(pg_config --bindir); fi
for tool in initdb pg_ctl psql createdb pg_config; do
  [[ -x $pg_bin/$tool ]] || fail "$pg_bin/$tool is required"
done
[[ $("$pg_bin/pg_config" --version) =~ ^PostgreSQL\ 18([.[:space:]]|$) ]] || fail 'PostgreSQL 18 is required'

unset PGHOSTADDR PGSERVICE PGSERVICEFILE PGOPTIONS
admin_url="postgresql://postgres@127.0.0.1:$port/postgres?sslmode=disable"
database_url="postgresql://postgres@127.0.0.1:$port/dispatch_corpus?sslmode=disable"
psql_copy() {
  PGOPTIONS='-c statement_timeout=0' "$pg_bin/psql" -XqAt --no-password --set=ON_ERROR_STOP=1 --set=VERBOSITY=terse \
    "$database_url" "$@"
}
json() { jq -cn "$@" >> "$report"; }
: > "$report"
reporting=true
work=$(mktemp -d)
started=false
stage= start=$EPOCHREALTIME stage_start=
elapsed() { jq -n --arg start "$1" --arg end "$EPOCHREALTIME" '($end|tonumber) - ($start|tonumber)'; }
end_stage() {
  json --arg part "$stage" --argjson seconds "$(elapsed "$stage_start")" --argjson status "$1" \
    '{kind:"timing",$part,$seconds,$status}'
  stage=
}
cleanup() {
  local status=$?
  if [[ -n $stage ]]; then end_stage "$status" || true; fi
  if ((status != 0)) && $started; then
    "$pg_bin/pg_ctl" -D "$pg_data" -m fast -w stop >&2 || true
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
run_stage() {
  stage=$1 stage_start=$EPOCHREALTIME
  shift
  "$@"
  end_stage 0
}

start_postgres() {
  local preload=
  if ! $no_textsearch; then
    [[ -r $("$pg_bin/pg_config" --pkglibdir)/pg_textsearch.so ]] || fail 'missing PostgreSQL library pg_textsearch'
    preload=' -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off'
  fi
  pg_options="-h 127.0.0.1 -p $port -c unix_socket_directories= -c dynamic_shared_memory_type=mmap$preload"
  "$pg_bin/initdb" -D "$pg_data" -U postgres --auth=trust --encoding=UTF8 --no-locale >&2
  "$pg_bin/pg_ctl" -D "$pg_data" -l "$pg_data/postgres.log" -o \
    "$pg_options -c fsync=off -c full_page_writes=off -c wal_level=minimal -c max_wal_senders=0" -w start >&2
  started=true
}

metadata_url=http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default
metadata() { curl -q -fsS --noproxy '*' -H 'Metadata-Flavor: Google' "$metadata_url/$1"; }
storage_get() {
  local token
  token=$(metadata token | jq -er '.access_token | strings | select(test("^[A-Za-z0-9._~+/-]+=*$"))')
  curl -q -fsS -H @/dev/fd/3 "$@" 3<<EOF
Authorization: Bearer $token
EOF
}
uri() { jq -nr --arg value "$1" '$value|@uri'; }

remember() {
  local day=$1 name=$2
  days["$day"]=1
  objects["$day/$name"]=$3
}
list_bucket() {
  local found page= object generation created tail day name list_prefix=$prefix
  found=$(metadata email)
  json --arg email "$found" '{kind:"account",$email}'
  [[ $found == "$account" ]] || fail "metadata account '$found'; evaluation account '$account' required"
  printf 'Evaluation account: %s\n' "$found" >&2
  storage_url="https://storage.googleapis.com/storage/v1/b/$bucket/o"
  if [[ -n $night ]]; then list_prefix+="$night/"; fi
  while :; do
    printf '%s' "$page" > "$work/page-cursor"
    storage_get "$storage_url" --get --data-urlencode "prefix=$list_prefix" --data-urlencode "pageToken@$work/page-cursor" \
      --data-urlencode 'fields=items(name,generation,timeCreated),nextPageToken' > "$work/page.json"
    jq -j '.items[]? |
      (if .name == null or .name == false then "" | halt_error(1) else .name end), "\u0000",
      (.generation | strings // ""), "\u0000", (.timeCreated | strings // ""), "\u0000"' \
      "$work/page.json" > "$work/items"
    while IFS= read -r -d '' object && IFS= read -r -d '' generation && IFS= read -r -d '' created; do
      [[ $object == "$list_prefix"* ]] || continue
      tail=${object#"$prefix"}
      day=${tail%%/*} name=${tail#*/}
      [[ $day =~ $night_pattern && $name != */* && $name == ?*.sql.gz ]] || continue
      remember "$day" "${name%.sql.gz}" "$generation"$'\n'"$created"
    done < "$work/items"
    page=$(jq -r '.nextPageToken // empty' "$work/page.json")
    [[ -n $page ]] || break
  done
}
list_local() {
  local folder day file name
  for folder in "$source_path" "${source_path%/}"/*/; do
    day=${folder%/} day=${day##*/}
    if [[ $folder == "$source_path" && ! $day =~ $night_pattern ]]; then
      day=local
    elif [[ ! $day =~ $night_pattern ]]; then
      continue
    fi
    for file in "${folder%/}"/*.sql.gz; do
      [[ -f $file ]] || continue
      name=${file##*/}
      [[ $name == ?*.sql.gz ]] || continue
      remember "$day" "${name%.sql.gz}" "$file"
    done
  done
}
fetch_dump() {
  local day=$1 table=$2 item object generation
  item=${objects[$day/$table]}
  if [[ $source_path == gs://* ]]; then
    object=$prefix$day/$table.sql.gz
    generation=${item%%$'\n'*}
    [[ $generation =~ ^[0-9]+$ && -n ${item#*$'\n'} ]] || return 4
    dumps[$table]=$work/$day-$table.sql.gz
    if [[ ! -f ${dumps[$table]} ]]; then
      storage_get "$storage_url/$(uri "$object")?alt=media&generation=$generation" --output "${dumps[$table]}"
    fi
    created_at[$table]=${item#*$'\n'}
  else
    dumps[$table]=$item
  fi
}

removal_dump_shape() (
  waiting_found=("${waiting_tables[@]}")
  waiting_needed=t
  filter_dump embeddings removal
)

missing_files() {
  local table
  missing=()
  for table in "${tables[@]}"; do
    [[ ${listed[$table]} == optional || ${objects[$1/$table]+yes} ]] || missing+=("$table")
  done
  if ((${#missing[@]} == 1)) && [[ ${missing[0]} == embedding_issue_sources ]]; then
    fetch_dump "$1" embeddings
    if removal_dump_shape; then
      missing=()
    else
      printf 'Night %s cannot omit embedding_issue_sources: %s\n' "$1" "$(<"$work/copy-refusal")" >&2
    fi
  fi
}
choose_files() {
  local day chosen= entry table item object generation created
  local -a missing order
  local -A days=() objects=()
  if [[ $source_path == gs://* ]]; then
    list_bucket
  else
    list_local
  fi
  if [[ -n $night ]]; then
    order=("$night")
  else
    mapfile -t order < <(printf '%s\n' "${!days[@]}" | LC_ALL=C sort -r)
    if ((${#order[@]} > 1)) && [[ ${order[0]} == local ]]; then
      order=("${order[@]:1}")
    fi
  fi
  for day in "${order[@]}"; do
    [[ -n $day ]] || continue
    missing_files "$day"
    if ((${#missing[@]})); then
      printf 'Night %s is partial; missing: %s\n' "$day" "${missing[*]}" >&2
      json --arg night "$day" --args '{kind:"night",$night,status:"partial",missing:$ARGS.positional}' "${missing[@]}"
      continue
    fi
    chosen=$day
    break
  done
  [[ -n $chosen ]] || fail 'no whole night in the source'
  if [[ -n $omit ]]; then
    printf 'Night %s is partial; missing: %s\n' "$chosen" "$omit" >&2
    json --arg night "$chosen" --arg table "$omit" '{kind:"night",$night,status:"partial",missing:[$table]}'
    fail "missing $omit.sql.gz in night $chosen"
  fi
  json --arg night "$chosen" '{kind:"night",$night,status:"selected"}'
  for entry in "${!objects[@]}"; do
    [[ $entry == "$chosen/"* ]] || continue
    table=${entry#*/}
    if [[ ! ${listed[$table]+yes} ]]; then
      object=${prefix:-}$entry.sql.gz
      json --arg name "$object" '{kind:"ignored",$name}'
      printf 'Ignoring file outside the export inventory: %s\n' "$object" >&2
    fi
  done
  for table in "${tables[@]}"; do
    [[ ${objects[$chosen/$table]+yes} ]] || continue
    [[ $table == schema_migrations ]] || data_tables+=("$table")
    fetch_dump "$chosen" "$table"
    if [[ $source_path == gs://* ]]; then
      object=$prefix$chosen/$table.sql.gz
      item=${objects[$chosen/$table]}
      generation=${item%%$'\n'*} created=${created_at[$table]}
      json --arg name "$object" --arg generation "$generation" --arg timeCreated "$created" \
        '{kind:"file",$name,$generation,$timeCreated}'
    else
      json --arg name "$chosen/$table.sql.gz" '{kind:"file",$name,generation:null,timeCreated:null}'
    fi
  done
}

filter_dump() {
  local table=$1 mode=$2 known=$1 needed=
  if [[ $table == embeddings ]]; then
    known+=" ${waiting_found[*]}"
    [[ $waiting_needed != t ]] || needed=${waiting_found[*]}
  fi
  gunzip -c -- "${dumps[$table]}" | LC_ALL=C awk -v table="$table" -v mode="$mode" -v known="$known" -v needed="$needed" '
    BEGIN {
      ident = "([a-z_][a-z_0-9]*|\"[a-z_][a-z_0-9]*\")"
      nul = sprintf("%c", 0)
      for (i = split(known, names, " "); i > 0; i--) header[names[i]] = "^COPY public\\." names[i] " \\(" ident "(, " ident ")*\\) FROM stdin;$"
    }
    function refuse(reason) {
      print table ".sql.gz: " reason > "/dev/fd/3"
      bad = 1
      exit 1
    }
    copying {
      # pg_dump escapes CR and cannot store NUL. Keep the COPY boundary identical for awk and psql.
      if (index($0, "\r") || index($0, nul)) refuse("unexpected byte in COPY data")
      if ($0 == "\\.") copying = 0
      else if (mode == "versions") {
        split($0, fields, "\t")
        if (fields[1] !~ /^[0-9]+$/) refuse("invalid migration version")
        print fields[1]
      }
      if (mode == "removal" && name == "search_upkeep_switched" && $0 != "\\.") {
        if ($0 != "t" || switched++) refuse("removal shape needs one permanent switch record")
      }
      if (mode == "rows") print
      next
    }
    /^[[:space:]]*COPY([[:space:]]|$)/ {
      name = $2
      if (!sub(/^public\./, "", name) || !(name in header)) {
        if ($2 ~ ("^" ident "\\." ident "$")) refuse("COPY targets another table: " $2)
        refuse("COPY targets another table")
      }
      if (seen[name]++ || $0 !~ header[name]) refuse("unexpected COPY statement")
      if (mode == "removal") {
        columns = $0
        sub(/^[^(]*\(/, "", columns)
        sub(/\) FROM stdin;$/, "", columns)
        gsub(/"/, "", columns)
        if (name == "search_upkeep_switched" && columns != "id")
          refuse("removal shape needs the permanent switch record")
        count = split(columns, names, ", ")
        for (i = 1; i <= count; i++)
          if (name == "embeddings" && names[i] ~ /^(next_attempt_at|attempt_count|confirmed_failures|dead|dead_model)$/)
            refuse("removal shape still has legacy embeddings retry columns")
      }
      if (mode == "versions" && $0 !~ /\(version(,|\))/) refuse("COPY does not list version first")
      if (mode == "rows") print
      copying = 1
      next
    }
    /^SELECT pg_catalog\.setval\(/ {
      if ($0 !~ /^SELECT pg_catalog\.setval\('\''public\.[a-z_][a-z_0-9]*'\'', -?[0-9]+, (true|false)\);$/)
        refuse("unexpected setval statement")
      if (mode == "rows") print
    }
    END {
      if (bad) exit 1
      if (copying || !seen[table]) refuse("missing or incomplete COPY block")
      count = split(needed, names, " ")
      for (i = 1; i <= count; i++) if (!seen[names[i]]) lacking = lacking " " names[i]
      if (mode == "removal" && !switched) refuse("removal shape needs one permanent switch record")
      if (lacking) refuse("lacks" lacking ": without them from the same dump run, text that waits for its vector can be lost; use a night whose embeddings.sql.gz holds them")
    }' 3> "$work/copy-refusal"
}

report_copy_refusal() {
  if [[ -s $work/copy-refusal ]]; then fail "$(<"$work/copy-refusal")"; fi
}

read_versions() {
  local version
  local -a lacking=()
  if ! filter_dump schema_migrations versions > "$work/versions"; then
    report_copy_refusal
    return 1
  fi
  for version in 20261101182501 20261109120100 20261117100016 20261124011834 20261201082431 \
    20261203101734 20261204124952 20261205103102 20261206010102 20261206095644; do
    grep -qx "$version" "$work/versions" || lacking+=("$version")
  done
  ((${#lacking[@]} == 0)) ||
    fail "schema_migrations.sql.gz lacks ${lacking[*]}: a server would create their tables after the copy and fill none of them; use a later night"
}

apply_migrations() {
  "$pg_bin/createdb" --no-password --maintenance-db="$admin_url" dispatch_corpus >&2
  local status=0 line
  local unknown='^dispatch-migrate: (no migration in the supplied set carries these versions: \[[0-9]+( [0-9]+)*\] \(none applied\))$'
  "$migrate" --database-url "$database_url" --versions-file "$work/versions" \
    --migrations-dir "$migrations_dir" > "$work/applied" 2> "$work/migrate-error" || status=$?
  cat "$work/migrate-error" >&2
  if ((status != 0)); then
    while IFS= read -r line; do
      if [[ $line =~ $unknown ]]; then
        fail "schema_migrations.sql.gz: ${BASH_REMATCH[1]}"
      fi
    done < "$work/migrate-error"
    return "$status"
  fi
  jq -ncR '[inputs|tonumber] | {kind:"versions",versions:.}' < "$work/applied" >> "$report"
}

read_waiting_tables() {
  # Until a schema has the switch record, its triggers write each waiting text to embeddings too.
  waiting_needed=$(psql_copy <<'SQL'
SELECT to_regclass('public.search_upkeep_switched') IS NOT NULL OR NOT EXISTS (
  SELECT FROM pg_trigger WHERE tgrelid = 'public.issues'::regclass AND tgname = 'issues_embeddings_enqueue');
SQL
  )
  psql_copy --set=tables="$(IFS=,; printf '%s' "${waiting_tables[*]}")" > "$work/waiting" <<'SQL'
SELECT name FROM unnest(string_to_array(:'tables', ',')) AS name
WHERE to_regclass(format('public.%I', name)) IS NOT NULL;
SQL
  mapfile -t waiting_found < "$work/waiting"
  if [[ $waiting_needed == t || -z ${created_at[embeddings]:-} ]]; then return 0; fi
  # An export dumps its tables one after another, so the schema can move on after an early ledger.
  [[ ! ${created_at[schema_migrations]} < ${created_at[embeddings]} ]] ||
    fail 'schema_migrations.sql.gz is older than embeddings.sql.gz, so it cannot show that search upkeep had not switched when embeddings was dumped; use a later night'
}

prepare_tables() {
  local table missing joined
  read_waiting_tables
  local -a restored=("${data_tables[@]}" "${waiting_found[@]}")
  joined=$(IFS=,; printf '%s' "${restored[*]}")
  missing=$(psql_copy --set=tables="$joined" <<'SQL'
SELECT name FROM unnest(string_to_array(:'tables', ',')) AS name
WHERE NOT EXISTS (
  SELECT FROM pg_class WHERE oid = to_regclass(format('public.%I', name)) AND relkind = 'r'
);
SQL
  )
  [[ -z $missing ]] || fail "migrated schema lacks listed table(s): $missing"
  psql_copy --set=tables="$joined" >> "$report" <<'SQL'
BEGIN;
CREATE SCHEMA corpus_restore;
CREATE TABLE corpus_restore.tables AS
  SELECT to_regclass(format('public.%I', name)) AS rel, name, 0::bigint AS loaded
  FROM unnest(string_to_array(:'tables', ',')) AS name;
CREATE TABLE corpus_restore.keys AS
  SELECT c.conrelid::regclass AS child, c.confrelid::regclass AS parent, c.conname AS name,
         regexp_replace(pg_get_constraintdef(c.oid), ' NOT VALID$', '') AS definition,
         c.confrelid IN (SELECT rel FROM corpus_restore.tables) AS keep,
         cols.present, cols.match
  FROM pg_constraint c
  CROSS JOIN LATERAL (
    SELECT string_agg(format('d.%I IS NOT NULL', d.attname), ' AND ') AS present,
           string_agg(format('p.%I = d.%I', p.attname, d.attname), ' AND ') AS match
    FROM unnest(c.conkey, c.confkey) AS k(child_col, parent_col)
    JOIN pg_attribute d ON d.attrelid = c.conrelid AND d.attnum = k.child_col
    JOIN pg_attribute p ON p.attrelid = c.confrelid AND p.attnum = k.parent_col
  ) AS cols
  WHERE c.contype = 'f' AND c.conrelid IN (SELECT rel FROM corpus_restore.tables);
SELECT jsonb_build_object('kind', 'key', 'table', child::text, 'key', name,
  'parent', parent::text, 'action', CASE WHEN keep THEN 'validate' ELSE 'drop' END)
FROM corpus_restore.keys ORDER BY child::text, name;
SELECT format('ALTER TABLE %s DROP CONSTRAINT %I', child, name) FROM corpus_restore.keys
\gexec

-- Indexes owned by an identity constraint (primary, UNIQUE or EXCLUDE) are not secondary.
CREATE TABLE corpus_restore.indexes AS
  SELECT i.indexrelid::regclass AS idx, pg_get_indexdef(i.indexrelid) AS definition
  FROM pg_index i JOIN corpus_restore.tables t ON t.rel = i.indrelid
  WHERE NOT EXISTS (SELECT FROM pg_constraint c WHERE c.conindid = i.indexrelid);
SELECT format('DROP INDEX %s', idx) FROM corpus_restore.indexes
\gexec

-- Follow the remaining inbound keys, exactly as TRUNCATE CASCADE does after the drop.
WITH RECURSIVE reached(rel) AS (
  SELECT rel::oid FROM corpus_restore.tables
  UNION
  SELECT c.conrelid FROM pg_constraint c JOIN reached r ON c.confrelid = r.rel WHERE c.contype = 'f'
)
SELECT format($cmd$SELECT jsonb_build_object('kind','cascade','table',%L,'rows',count(*)) FROM %s$cmd$,
              rel::regclass::text, rel::regclass)
FROM reached ORDER BY rel::regclass::text
\gexec
SET LOCAL session_replication_role = replica;
SELECT format('TRUNCATE %s CASCADE', string_agg(rel::text, ', ')) FROM corpus_restore.tables
\gexec
COMMIT;
SQL
}

load_rows() {
  local table
  for table in "${data_tables[@]}"; do
    if ! { printf 'BEGIN; SET LOCAL session_replication_role = replica;\nTRUNCATE public.%s CASCADE;\n' "$table";
       filter_dump "$table" rows && printf 'COMMIT;\n'; } |
       psql_copy > /dev/null 2> "$pg_data/corpus-copy-psql.log"; then
      report_copy_refusal
      fail "could not load $table.sql.gz (psql diagnostics are in the data directory)"
    fi
  done
  rm -f -- "$pg_data/corpus-copy-psql.log"
}

reset_sequences() {
  psql_copy >/dev/null <<'SQL'
SELECT format(
  'SELECT setval(%L, coalesce(max(%I), %s), max(%I) IS NOT NULL) FROM %s',
  s.seqrelid::regclass::text, a.attname, s.seqstart, a.attname, t.rel)
FROM corpus_restore.tables t
JOIN pg_depend d ON d.refclassid = 'pg_class'::regclass AND d.refobjid = t.rel
  AND d.classid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')
JOIN pg_sequence s ON s.seqrelid = d.objid
JOIN pg_attribute a ON a.attrelid = t.rel AND a.attnum = d.refobjsubid
\gexec
SQL
}

prune_and_validate() {
  local over_limit
  psql_copy >> "$report" <<'SQL'
BEGIN;
SET LOCAL session_replication_role = replica;
CREATE TABLE corpus_restore.deleted (child regclass, name text, row_key jsonb);
DO $$
DECLARE
  t record;
  k record;
  remaining bigint;
  pass_deleted bigint;
  removed bigint;
  key_fields text;
BEGIN
  FOR t IN SELECT rel FROM corpus_restore.tables LOOP
    EXECUTE format('SELECT count(*) FROM %s', t.rel) INTO remaining;
    UPDATE corpus_restore.tables SET loaded = remaining WHERE rel = t.rel;
  END LOOP;
  LOOP
    pass_deleted := 0;
    FOR k IN SELECT * FROM corpus_restore.keys WHERE keep ORDER BY child::text, name LOOP
      SELECT string_agg(format('%L, d.%I', a.attname, a.attname), ', ') INTO key_fields
      FROM pg_index i CROSS JOIN LATERAL unnest(i.indkey) AS p(num)
      JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = p.num
      WHERE i.indrelid = k.child AND i.indisprimary;
      IF key_fields IS NULL THEN
        RAISE EXCEPTION 'foreign key % on % has no primary key for the deletion report', k.name, k.child;
      END IF;
      EXECUTE format(
        'WITH gone AS (DELETE FROM %s d WHERE %s AND NOT EXISTS (SELECT FROM %s p WHERE %s)
           RETURNING jsonb_build_object(%s) AS row_key)
         INSERT INTO corpus_restore.deleted SELECT $1, $2, row_key FROM gone',
         k.child, k.present, k.parent, k.match, key_fields)
      USING k.child, k.name;
      GET DIAGNOSTICS removed = ROW_COUNT;
      pass_deleted := pass_deleted + removed;
    END LOOP;
    EXIT WHEN pass_deleted = 0;
  END LOOP;
END $$;
SELECT jsonb_build_object('kind','deleted','table',t.name,'rows',t.loaded,'deleted',count(d.child))
FROM corpus_restore.tables t LEFT JOIN corpus_restore.deleted d ON d.child = t.rel
GROUP BY t.name, t.loaded ORDER BY t.name;
SELECT jsonb_build_object('kind','deleted','table',child::text,'key',name,'row_key',row_key)
FROM corpus_restore.deleted ORDER BY child::text, name, row_key;
COMMIT;
SQL
  over_limit=$(psql_copy <<'SQL'
SELECT t.name FROM corpus_restore.tables t JOIN corpus_restore.deleted d ON d.child = t.rel
GROUP BY t.name, t.loaded HAVING count(*)::numeric * 100 > t.loaded ORDER BY t.name;
SQL
  )
  [[ -z $over_limit ]] || fail "pruning deleted more than 1% of rows in: $over_limit"
  psql_copy >> "$report" <<'SQL'
BEGIN;
SELECT format('ALTER TABLE %s ADD CONSTRAINT %I %s NOT VALID', child, name, definition)
FROM corpus_restore.keys WHERE keep
\gexec
SELECT format('ALTER TABLE %s VALIDATE CONSTRAINT %I', child, name)
FROM corpus_restore.keys WHERE keep
\gexec
DO $$
DECLARE missing record;
BEGIN
  SELECT k.child, k.name INTO missing FROM corpus_restore.keys k
  WHERE k.keep AND NOT EXISTS (
    SELECT FROM pg_constraint c WHERE c.conrelid = k.child AND c.conname = k.name
      AND c.contype = 'f' AND c.confrelid = k.parent AND c.convalidated AND c.conenforced
  );
  IF FOUND THEN
    RAISE EXCEPTION 'foreign key % on % is not in force', missing.name, missing.child;
  END IF;
END $$;
SELECT jsonb_build_object('kind','in_force','table',child::text,'key',name,'parent',parent::text)
FROM corpus_restore.keys WHERE keep ORDER BY child::text, name;
COMMIT;
SQL
}

refuse_unlabelled_vectors() {
  local unlabelled
  unlabelled=$(psql_copy <<'SQL'
SELECT count(*) FROM public.embeddings
WHERE project_key IS NULL AND public.embeddings_owner_project_key(kind, id) IS NOT NULL;
SQL
  )
  ((unlabelled == 0)) ||
    fail "$unlabelled row(s) of embeddings lack their owner's project_key: this night is from before the labels were complete"
}

rebuild_projections() {
  psql_copy >/dev/null <<'SQL'
BEGIN;
SELECT public.priority_members_recompute(array_agg(key), NULL, false) FROM public.issues;
SELECT public.issue_resolved_recompute(array_agg(key), false) FROM public.issues;
COMMIT;
SQL
}

reset_state() {
  psql_copy >/dev/null <<'SQL'
TRUNCATE public.search_term_queue, public.embedding_window_states, public.block_index_event_cursors;
SQL
}

rewrite_vectors() {
  [[ -n $rewrite ]] || return 0
  psql_copy --set=identity="$rewrite" >/dev/null <<'SQL'
BEGIN;
SET LOCAL session_replication_role = replica;
DO $$ BEGIN
  IF NOT EXISTS (SELECT FROM public.embedder_active) THEN
    RAISE EXCEPTION 'cannot rewrite vectors: the export has no active embedder';
  END IF;
END $$;
UPDATE public.embeddings SET model = :'identity'
WHERE model = (SELECT identity FROM public.embedder_active) AND model <> :'identity';
UPDATE public.embedder_active SET identity = :'identity';
SELECT format('TRUNCATE %s', string_agg(rel::text, ', '))
FROM (
  SELECT to_regclass('public.' || name) AS rel FROM unnest(ARRAY[
    'search_coverage_counts', 'search_coverage_deltas', 'search_coverage_issues'
  ]) AS name
) AS legacy WHERE rel IS NOT NULL HAVING count(*) > 0
\gexec
COMMIT;
VACUUM public.embeddings;
SQL
}

rebuild_indexes() {
  psql_copy >/dev/null <<'SQL'
SET maintenance_work_mem = '20GB';
SET max_parallel_maintenance_workers = 7;
SELECT definition FROM corpus_restore.indexes ORDER BY idx::text
\gexec
DROP SCHEMA corpus_restore CASCADE;
SQL
}

restart_postgres() {
  "$pg_bin/pg_ctl" -D "$pg_data" -m fast -w stop
  started=false
  "$pg_bin/initdb" -D "$pg_data" --sync-only
  "$pg_bin/pg_ctl" -D "$pg_data" -l "$pg_data/postgres.log" -o "$pg_options" -w start
  started=true
}

probe_textsearch() {
  psql_copy >> "$report" <<'SQL'
BEGIN;
CREATE EXTENSION IF NOT EXISTS pg_textsearch;
CREATE INDEX copy_run_probe_bm25 ON public.issues USING bm25 (title) WITH (text_config = 'english');
SELECT jsonb_build_object('kind','textsearch','extension',extname,'version',extversion,
  'index','copy_run_probe_bm25') FROM pg_extension WHERE extname = 'pg_textsearch';
ROLLBACK;
SQL
}

declare -A dumps=()
run_stage start start_postgres
run_stage download choose_files
run_stage read_versions read_versions
run_stage migrate apply_migrations
run_stage prepare prepare_tables
run_stage load load_rows
run_stage sequences reset_sequences
run_stage keys prune_and_validate
run_stage labels refuse_unlabelled_vectors
run_stage projections rebuild_projections
run_stage state reset_state
run_stage rewrite rewrite_vectors
run_stage indexes rebuild_indexes
run_stage analyze psql_copy -c 'VACUUM ANALYZE'
run_stage restart restart_postgres >&2
run_stage textsearch probe_textsearch
json --argjson seconds "$(elapsed "$start")" '{kind:"restore_seconds",$seconds}'
printf 'DATABASE_URL=%s\n' "$database_url"
