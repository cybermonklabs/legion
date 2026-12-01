#!/usr/bin/env bash
# Restore the evaluation export in a builds Job as the evaluation account. Only synthetic
# dumps may be restored from a local directory. The caller owns the data directory and the
# running server on success; on failure the script stops the server and leaves its data on disk.
#
# Usage: corpus-copy.sh --source gs://BUCKET/PREFIX|DIR --pg-data DIR --port PORT
#        --dispatch-migrate BIN --migrations-dir DIR --report JSONL [options]
# --source: DIR holds the dump files directly or in YYYY-MM-DD subdirectories.
# --account EMAIL: required for a bucket; must match the metadata server's account.
# --night YYYY-MM-DD: require this dated folder instead of choosing the newest whole night.
# A bucket source with --night lists only that night's prefix.
# --pg-data DIR: an empty directory (or a path initdb can create).
# --pg-bin DIR: PostgreSQL 18 binaries (otherwise use PG_BIN, or find pg_config on PATH).
# --migrations-dir DIR: internal/dispatch/store/migrations from the run's main tree.
# --rewrite-identity ID: rename the active embedder's vectors before rebuilding indexes.
# --omit-table TABLE: test only; hide TABLE of corpus-copy-tables.txt from the chosen night's listing and refuse it.
# --no-textsearch: test only; skip preload so the final extension probe fails without the library.
# The report is replaced on each run. COPY and unknown migration version refusals name the
# file and the reason. The last stdout line on success is DATABASE_URL=… .
set -euo pipefail
set +x
umask 077

reporting=false
# A refusal names a table, a file, a version or an account, never a row's text, so it also goes
# to the report, which a caller frames: a copy Job's stderr reaches no reader.
fail() {
  printf 'corpus-copy: %s\n' "$*" >&2
  if $reporting; then jq -cn --arg message "$*" '{kind: "refused", $message}' >> "$report" || true; fi
  exit 1
}
usage_error() { printf 'corpus-copy: %s\nSee the usage in corpus-copy.sh.\n' "$*" >&2; exit 2; }

# schema_migrations supplies versions, not data. Both callers read the same inventory: a night that
# lacks a table of corpus-copy-tables.txt is partial, and a night may lack a table of
# corpus-copy-optional-tables.txt (INFRA-7142's search table and its fill record) and still be whole.
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
table_list="$here/corpus-copy-tables.txt"
optional_list="$here/corpus-copy-optional-tables.txt"
[[ -f $table_list && -r $table_list ]] && mapfile -t tables < "$table_list" &&
  ((${#tables[@]})) || fail 'cannot read a nonempty corpus-copy-tables.txt'
[[ -f $optional_list && -r $optional_list ]] && mapfile -t optional_tables < "$optional_list" ||
  fail 'cannot read corpus-copy-optional-tables.txt'
data_tables=("${tables[@]:1}")
declare -A listed=() optional=()
for table in "${tables[@]}"; do
  [[ $table =~ ^[a-z_]+$ ]] || fail 'invalid table name in corpus-copy-tables.txt'
  listed["$table"]=1
done
for table in "${optional_tables[@]}"; do
  [[ $table =~ ^[a-z_]+$ && ! ${listed[$table]+yes} ]] || fail 'invalid table name in corpus-copy-optional-tables.txt'
  optional["$table"]=1
done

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
[[ -z $omit || ( $omit =~ ^[a-z_]+$ && ${listed[$omit]:-} ) ]] || usage_error 'unknown --omit-table'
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

# No URL has a password: this disposable cluster listens only on the Job's loopback.
unset PGHOSTADDR PGSERVICE PGSERVICEFILE PGOPTIONS
admin_url="postgresql://postgres@127.0.0.1:$port/postgres?sslmode=disable"
database_url="postgresql://postgres@127.0.0.1:$port/dispatch_corpus?sslmode=disable"
probe_database=corpus_textsearch_probe
probe_url="postgresql://postgres@127.0.0.1:$port/$probe_database?sslmode=disable"
psql_at() { local url=$1; shift; "$pg_bin/psql" -XqAt --no-password --set=ON_ERROR_STOP=1 --set=VERBOSITY=terse "$url" "$@"; }
psql_copy() { psql_at "$database_url" "$@"; }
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
    preload=' -c shared_preload_libraries=pg_textsearch'
  fi
  # Keep the server's own log on disk: even an error during COPY can quote item text.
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
  # A fresh token per request also works when a large download outlasts the previous token.
  curl -q -fsS -H @/dev/fd/3 "$@" 3<<EOF
Authorization: Bearer $token
EOF
}
uri() { jq -nr --arg value "$1" '$value|@uri'; }

# A day's inventory maps the filename without .sql.gz to a Cloud Storage object or local path.
# Store names separately from their metadata so that ignored entries are never downloaded.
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
    # The listing's page cursor is no credential, but curl reads it from a file all the same,
    # so no command line of the pod carries a token-shaped field.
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
missing_files() {
  local table
  missing=()
  for table in "${tables[@]}"; do
    [[ ${objects[$1/$table]+yes} ]] || missing+=("$table")
  done
}
choose_files() {
  local day chosen= entry table item object generation created
  local -a missing order held=()
  local -A days=() objects=()
  if [[ $source_path == gs://* ]]; then
    list_bucket
  else
    list_local
  fi
  if [[ -n $night ]]; then
    order=("$night")
  else
    # Prefer dated folders; use the files directly in DIR when there are no dated folders.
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
    if [[ ! ${listed[$table]+yes} && ! ${optional[$table]+yes} ]]; then
      object=${prefix:-}$entry.sql.gz
      json --arg name "$object" '{kind:"ignored",$name}'
      printf 'Ignoring file outside the export inventory: %s\n' "$object" >&2
    fi
  done
  # An optional table the night holds loads as a listed one does; one it lacks stays as the
  # migrations left it (set_search_fill).
  for table in "${optional_tables[@]}"; do
    if [[ ${objects[$chosen/$table]+yes} ]]; then held+=("$table"); fi
  done
  data_tables+=("${held[@]}")
  for table in "${tables[@]}" "${held[@]}"; do
    item=${objects[$chosen/$table]}
    if [[ $source_path == gs://* ]]; then
      object=$prefix$chosen/$table.sql.gz
      generation=${item%%$'\n'*} created=${item#*$'\n'}
      [[ $generation =~ ^[0-9]+$ && -n $created ]] || return 4
      storage_get "$storage_url/$(uri "$object")?alt=media&generation=$generation" --output "$work/$table.sql.gz"
      dumps[$table]=$work/$table.sql.gz
      json --arg name "$object" --arg generation "$generation" --arg timeCreated "$created" \
        '{kind:"file",$name,$generation,$timeCreated}'
    else
      dumps[$table]=$item
      json --arg name "$chosen/$table.sql.gz" '{kind:"file",$name,generation:null,timeCreated:null}'
    fi
  done
}

# Read only pg_dump's COPY text and sequence settings, not DDL or psql commands. Only write
# a complete statement shape outside COPY, where psql would interpret arbitrary SQL or commands.
filter_dump() {
  local table=$1 mode=$2
  gunzip -c -- "${dumps[$table]}" | LC_ALL=C awk -v table="$table" -v mode="$mode" '
    BEGIN {
      ident = "([a-z_][a-z_0-9]*|\"[a-z_][a-z_0-9]*\")"
      header = "^COPY public\\." table " \\(" ident "(, " ident ")*\\) FROM stdin;$"
      nul = sprintf("%c", 0)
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
      if (mode == "rows") print
      next
    }
    /^[[:space:]]*COPY([[:space:]]|$)/ {
      if ($2 != "public." table) {
        if ($2 ~ ("^" ident "\\." ident "$")) refuse("COPY targets another table: " $2)
        refuse("COPY targets another table")
      }
      if (seen++ || $0 !~ header) refuse("unexpected COPY statement")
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
      if (!bad && (!seen || copying)) refuse("missing or incomplete COPY block")
    }' 3> "$work/copy-refusal"
}

report_copy_refusal() {
  # Only the filter's own refusal goes in the report, not raw tool diagnostics.
  if [[ -s $work/copy-refusal ]]; then fail "$(<"$work/copy-refusal")"; fi
}

read_versions() {
  if ! filter_dump schema_migrations versions > "$work/versions"; then
    report_copy_refusal
    return 1
  fi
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

prepare_tables() {
  local table missing joined
  joined=$(IFS=,; printf '%s' "${data_tables[*]}")
  missing=$(psql_copy --set=tables="$joined" <<'SQL'
SELECT name FROM unnest(string_to_array(:'tables', ',')) AS name
WHERE NOT EXISTS (
  SELECT FROM pg_class WHERE oid = to_regclass(format('public.%I', name)) AND relkind = 'r'
);
SQL
  )
  [[ -z $missing ]] || fail "migrated schema lacks listed table(s): $missing"
  # Keep catalog definitions across the separate load connections. None of this schema is used
  # by Dispatch; it is dropped once the indexes are rebuilt.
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
    # Commit only if the whole gzip stream and its COPY block passed the filter. A COPY error
    # can quote a row, so report the file by name and keep psql's original diagnostic off stdout/stderr.
    # PostgreSQL skips COPY's WAL only if this transaction truncates the table first.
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
  -- search_items (INFRA-7142) has no foreign key, so the loop above never reaches it. Each of its
  -- rows is one item's, by kind and id: a row whose item the loop deleted, or the night lacks, is
  -- a match no restored row answers for, so it goes as an orphan of a key goes.
  IF EXISTS (SELECT FROM corpus_restore.tables WHERE name = 'search_items') THEN
    WITH gone AS (
      DELETE FROM public.search_items s WHERE NOT CASE s.kind
        WHEN 'issue' THEN EXISTS (SELECT FROM public.issues i WHERE i.key = s.id)
        WHEN 'document' THEN EXISTS (SELECT FROM public.artifacts a
          JOIN public.document_search d ON d.artifact_id = a.id WHERE a.id = s.id::uuid)
        WHEN 'comment' THEN EXISTS (SELECT FROM public.comments c WHERE c.id = s.id::uuid)
        WHEN 'ask' THEN EXISTS (SELECT FROM public.asks q WHERE q.id = s.id::uuid)
        WHEN 'message' THEN EXISTS (SELECT FROM public.messages m WHERE m.id = s.id::uuid)
      END
      RETURNING jsonb_build_object('kind', s.kind, 'id', s.id) AS row_key)
    INSERT INTO corpus_restore.deleted SELECT 'public.search_items'::regclass, 'item', row_key FROM gone;
  END IF;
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

reset_backfill() {
  psql_copy >/dev/null <<'SQL'
BEGIN;
TRUNCATE public.search_term_queue, public.embedding_window_states, public.block_index_event_cursors;
INSERT INTO public.document_search_backfill (singleton, done) VALUES (true, true)
ON CONFLICT (singleton) DO UPDATE SET done = true;
COMMIT;
SQL
}

# INFRA-7142's fill record (search_items_fill) says whether every item has its row of search_items.
# The night's record is true of the night's rows only when the night holds both tables. Otherwise
# the record is the one 20261201082431 wrote when the night's versions ran on the empty database,
# which reads complete before any item loaded. So it is set not complete: a build of the merge base
# then fills the table from the restored items (api.RunSearchItemsFill), and a build that reads
# the table stops at its guard rather than serve it empty. A schema older than 20261201082431 has
# no record, and nothing changes.
set_search_fill() {
  local from=reset
  if [[ ${dumps[search_items]+yes} && ${dumps[search_items_fill]+yes} ]]; then from=night; fi
  psql_copy --set=from="$from" >> "$report" <<'SQL'
SELECT to_regclass('public.search_items_fill') IS NOT NULL AS has_fill, :'from' = 'reset' AS reset \gset
\if :has_fill
\if :reset
INSERT INTO public.search_items_fill (singleton, kind, id, done, completed_at) VALUES (true, '', '', false, NULL)
ON CONFLICT (singleton) DO UPDATE SET kind = '', id = '', done = false, completed_at = NULL;
\endif
SELECT jsonb_build_object('kind', 'search_fill', 'from', :'from', 'done', done) FROM public.search_items_fill;
\endif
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
TRUNCATE public.search_coverage_counts, public.search_coverage_deltas,
  public.search_coverage_issues, public.search_coverage_filled;
COMMIT;
VACUUM public.embeddings;
SQL
}

rebuild_indexes() {
  # 2.25M * 1536 float32 values take about 13 GiB before the HNSW graph and its tuples.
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
  # Writes made with fsync disabled must reach disk before durability is restored.
  "$pg_bin/initdb" -D "$pg_data" --sync-only
  "$pg_bin/pg_ctl" -D "$pg_data" -l "$pg_data/postgres.log" -o "$pg_options" -w start
  started=true
}

# The probe runs in a database of its own. The restored schema may already hold pg_textsearch
# (INFRA-7157's migration) with bm25 indexes that depend on it, and there the probe could neither
# create the extension nor drop it again.
probe_textsearch() {
  psql_at "$admin_url" -c "CREATE DATABASE $probe_database" >/dev/null
  psql_at "$probe_url" >> "$report" <<'SQL'
CREATE EXTENSION pg_textsearch;
CREATE TABLE probe (title text);
INSERT INTO probe VALUES ('copy run probe');
CREATE INDEX copy_run_probe_bm25 ON probe USING bm25 (title) WITH (text_config = 'english');
SELECT jsonb_build_object('kind','textsearch','extension',extname,'version',extversion,
  'index','copy_run_probe_bm25') FROM pg_extension WHERE extname = 'pg_textsearch';
SQL
  psql_at "$admin_url" -c "DROP DATABASE $probe_database" >/dev/null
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
run_stage state reset_backfill
run_stage search_fill set_search_fill
run_stage rewrite rewrite_vectors
run_stage indexes rebuild_indexes
run_stage analyze psql_copy -c 'VACUUM ANALYZE'
run_stage restart restart_postgres >&2
run_stage textsearch probe_textsearch
json --argjson seconds "$(elapsed "$start")" '{kind:"restore_seconds",$seconds}'
printf 'DATABASE_URL=%s\n' "$database_url"
