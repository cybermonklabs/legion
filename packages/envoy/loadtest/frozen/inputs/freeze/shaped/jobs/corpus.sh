# corpus.sh (after lib.sh): the corpus of production's sizes (plan section 9), the servers that
# read it, and the catalog difference of the issue backlink count (decision P3). Needs /work/head
# and /work/base checked out, and, for the corpus, $SHAPE_JSON (c-cause-infra-481.json).
PROJECTS=SHAPEA,SHAPEB,SHAPEC,SHAPED,SHAPEE,SHAPEF,SHAPEG,SHAPEH,SHAPEI,SHAPEJ
BASE_NEWEST=${BASE_NEWEST:-20261219115016}
# SEED_THROUGH: the newest migration of the base below the head's own (20261219120000, the first of
# the count's). The base's server migrates the corpus, so it holds the base's schema whole, main's
# migrations numbered above the head's own included; the head's seeder then migrates through
# SEED_THROUGH, which the base already recorded, and applies nothing. Its MigrateThrough through
# BASE_NEWEST would apply the head's own migrations once main's newest is numbered above them.
SEED_THROUGH=${SEED_THROUGH:-$BASE_NEWEST}
# The node kinds the oracle's $2 binds (refs/refstest.BacklinkKinds).
KINDS="'{artifact,ask,ask_block,block,comment,comment_block,component,constraint,interaction,issue,lens,lens_block,lens_kind,message,message_block,page,person,result,risk,role,session}'::text[]"
ORACLE=/work/head/packages/envoy/internal/dispatch/refs/refstest/base-5b70d2ad-backlink-count/issue-one.sql
CATALOG_SQL=/work/head/packages/dispatch/e2e/backlink-count-catalog-difference.sql
PGURL() { echo "postgres://postgres@127.0.0.1:5432/$1?sslmode=disable"; }
q() { psql -X -q -tA -h 127.0.0.1 -U postgres -d "$1" -c "$2"; }

# qnull <db> <key>: Q(NULL), the base's statement (the pinned oracle file) bound for no reader.
qnull() {
  local sql
  sql=$(sed -e "s/\$1/'$2'/g" -e "s/\$2/$KINDS/g" -e 's/\$3/null/g' "$ORACLE")
  local n
  n=$(q "$1" "$sql" | cut -d'|' -f2)
  echo "${n:-0}"
}

# seed_corpus <db>: a database at the base's schema holding ten copies of the shape.
seed_corpus() {
  psql -X -q -h 127.0.0.1 -U postgres -c "create database $1" || fail "createdb $1"
  q "$1" 'create extension vector' > /dev/null || fail "vector in $1"
  printf '%s\n' "$SHAPE_JSON" > /work/shape.json
  local started=$SECONDS
  start_server migrate-base /work/dispatch-base "$1" 8800
  stop_server migrate-base
  local migrated
  migrated=$(q "$1" 'select max(version) from schema_migrations')
  [ "$migrated" = "$BASE_NEWEST" ] || fail "the base's server migrated $1 through $migrated, not BASE_NEWEST $BASE_NEWEST"
  (cd /work/head/packages/envoy && ISSUE_SHAPE_DATABASE_URL="$(PGURL "$1")" ISSUE_SHAPE_FILE=/work/shape.json \
    ISSUE_SHAPE_PROJECTS=$PROJECTS ISSUE_SHAPE_MIGRATE_THROUGH=$SEED_THROUGH \
    go test ./internal/dispatch/cmd/seed-issue-shape -run '^TestSeedIssueShape$' -count=1 -v -timeout 0) \
    > /work/seed.log 2>&1 || { tail -n 60 /work/seed.log; fail "seed $1"; }
  local schema
  schema=$(q "$1" 'select max(version) from schema_migrations')
  say "SEEDED $1 seconds=$((SECONDS - started)) schema=$schema"
  [ "$schema" = "$BASE_NEWEST" ] || fail "seed $1 left schema $schema, not the base's $BASE_NEWEST"
}

# window_owed <kind>: the block-index worker's window arm's work of one kind (INFRA-7290's lib.sh,
# window_kind and window_owed_count: refs.DocumentsOwedWindows and refs.ItemsOwedWindows without
# their cursor).
window_owed() {
  case $1 in
    documents) echo "(select count(*) from public.document_block_versions v left join lateral (select 1 from public.document_blocks b where b.artifact_id = v.artifact_id limit 1) held (block) on true where v.windows_owed_at is not null and (v.version is not null or held.block is not null))" ;;
    *) local i=${1%s}
       echo "(select count(*) from public.${i}_block_state s left join lateral (select 1 from public.${i}_blocks b where b.${i}_id = s.${i}_id and b.position is not null limit 1) held (block) on true where s.windows_owed_at is not null and (s.body_sha256 is not null or held.block is not null))" ;;
  esac
}

# block_index_version: the block-index loop's version of the document of document_block_versions
# row b, its newest document version, 0 where it has none (docs.Service.owedDocuments,
# versions.IsDocument).
block_index_version() {
  echo "coalesce((select max(v.number) from public.artifact_versions v where v.artifact_id = b.artifact_id
      and (v.markdown is not null or exists (select from public.artifact_version_forms version_form
        where version_form.version_id = v.id and version_form.text_form is not null))), 0)"
}

# block_index_owed <versioned|unversioned|every>: the block index owed to documents, counted. A row
# is owed while its version is null or its store mark stands. The loop leaves a document at
# block_index_version 0 owed (indexOwedDocument): the seed writes documents with blocks and no
# version, and a migration of main owes a block index to each document with a block of no
# position, those included, so no build drains them. versioned counts the rows the loop drains,
# unversioned the rest, every both.
block_index_owed() {
  local version
  version=$(block_index_version)
  case $1 in
    versioned) version=" and $version <> 0" ;;
    unversioned) version=" and $version = 0" ;;
    every) version='' ;;
  esac
  echo "(select count(*) from public.document_block_versions b where (b.version is null or b.store_owed_at is not null)$version)"
}

# version_read <name> <db>: block_index_version read over every row of document_block_versions, as
# the line VERSION-READ with its count and time. Every warm-up of both sides runs it, so each side's
# timed starts begin with the pages of that read cached alike.
version_read() {
  local started rows took
  started=${EPOCHREALTIME/[.,]/}
  rows=$(q "$2" "select count(*) from public.document_block_versions b where $(block_index_version) <> 0") ||
    fail "the version read of $2 in $1"
  took=$(((${EPOCHREALTIME/[.,]/} - started) / 1000))
  say "VERSION-READ $1 db=$2 rows=$rows seconds=$((took / 1000)).$(printf '%03d' $((took % 1000)))"
}

# The drain tables that main's migrations past 5b70d2ad add. The one source rule's two queues, and
# its seed's kinds still unread (refs_one_source_seed_cursor), which owe the bootstrap queue rows
# not written yet, are drained by the forms duty (internal/dispatch/docs/refs_forms.go:29-35,
# 110-164, refs_one_source_seed.go:70), which every server starts (cmd/dispatch/
# startup_store_loops.go:86), the same lines at c565fefa and 26f89f1b, so owed counts them on both
# sides. The other two have drains that this Job's servers cannot run, so drains counts them and no
# settle waits on them: rows that the timed runs add to them are their side's own write cost.
DRAIN_TABLES=(refs_one_source_owed refs_one_source_seed_owed delivery_owed_envelopes merge_window_base_moves_owed)
declare -A UNWAITED=(
  [delivery_owed_envelopes]="not waited on: its drain, the delivery reconcile, idles without a GitHub App key, which start_server and live_start do not give, and its one writer is the NATS intake, which every server here runs without, DISPATCH_NATS_DISABLED=1 (internal/dispatch/delivery/reconcile.go:179-190, owed_deliveries.go:42-101)"
  [merge_window_base_moves_owed]="not waited on: its drain, the merge window reconcile, starts only with DISPATCH_MERGE_WINDOW_REPOS, which needs NATS, and its one writer is the NATS intake (cmd/dispatch/startup_github_loops.go:123-132, settings.go:218-225; internal/dispatch/delivery/window_apply.go:471-499)"
)

# rows_of <db> <table> [where]: the table's rows in db that match where, or absent where db holds no
# such table (a schema before the migration that makes it).
rows_of() {
  if [ -z "$(q "$1" "select pg_catalog.to_regclass('public.$2')")" ]; then
    echo absent
  else
    q "$1" "select count(*) from public.$2${3:+ where $3}"
  fi
}

# one_source_owed <db>: the SQL term of the one source rule's work left in db, its two queues' rows
# and its seed's unread kinds summed, or 'absent' where db holds none of the three tables.
one_source_owed() {
  local present t term=''
  present=$(q "$1" "select string_agg(t, ' ' order by t) from unnest(array['refs_one_source_owed', 'refs_one_source_seed_cursor', 'refs_one_source_seed_owed']) t
    where pg_catalog.to_regclass('public.' || t) is not null") || return 1
  for t in $present; do
    if [ "$t" = refs_one_source_seed_cursor ]; then
      term+="${term:+ + }(select count(*) from public.$t where done_at is null)"
    else
      term+="${term:+ + }(select count(*) from public.$t)"
    fi
  done
  echo "${term:-'absent'}"
}

# owed <db> [every]: what the server still owes the corpus before a measurement may read it, by kind:
# the re-index queues, the mentions owed an excerpt, the search queue and fill, the priority fill,
# the block index the loop can drain (every: all of it), the windows and the one source rule's work.
owed() {
  local one_source
  one_source=$(one_source_owed "$1") || return 1
  q "$1" "select 'grammar=' || (select count(*) from refs_grammar_owed) || ' forms=' || (select count(*) from refs_forms_owed)
    || ' block_grammar=' || (select count(*) from block_grammar_owed)
    || ' excerpts=' || (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null)
    || ' search_queue=' || (select count(*) from search_items_queue) || ' search_fill=' || (select count(*) from search_items_fill where not done)
    || ' priority_fill=' || (select count(*) from priority_members_fill where not done)
    || ' document_index=' || $(block_index_owed "${2:-versioned}")
    || ' windows=' || ($(window_owed documents) + $(window_owed comments) + $(window_owed messages) + $(window_owed asks))
    || ' one_source=' || ($one_source)"
}
owed_zero() { [[ $1 =~ ^grammar=0\ forms=0\ block_grammar=0\ excerpts=0\ search_queue=0\ search_fill=0\ priority_fill=0\ document_index=0\ windows=0\ one_source=(0|absent)$ ]]; }

# drains <when> <db>: each drain table's rows in db, or its absence, and whether a settle waits on it,
# as DRAIN lines.
drains() {
  local t n
  for t in "${DRAIN_TABLES[@]}"; do
    n=$(rows_of "$2" "$t")
    if [ "$n" = absent ]; then
      say "DRAIN $1 $2 $t absent"
      continue
    fi
    [ "$t" != refs_one_source_seed_owed ] || n="$n seed_kinds_unread=$(rows_of "$2" refs_one_source_seed_cursor 'done_at is null')"
    say "DRAIN $1 $2 $t=$n ${UNWAITED[$t]:-waited on}"
  done
}

# owed_unversioned <db> <start|end> [count at the start]: the block index owed to documents with no
# document version, which owed leaves out, as the line OWED-UNVERSIONED, its count kept in
# OWED_UNVERSIONED. The seed's documents with no version are a fixed set, so at a wait's end a count
# other than its start's stops the run.
owed_unversioned() {
  OWED_UNVERSIONED=$(q "$1" "select $(block_index_owed unversioned)") || fail "read the block index $1 owes documents with no version"
  say "OWED-UNVERSIONED $1 document_index=$OWED_UNVERSIONED at=$2"
  [ "$2" = start ] || [ "$OWED_UNVERSIONED" = "$3" ] ||
    fail "the block index $1 owes documents with no version moved while its wait read it: document_index=$3 at the start, $OWED_UNVERSIONED at the end"
}

# start_server <name> <binary> <db> <port> [VAR=value...]: a Dispatch server with the test hooks,
# header sign-in, no NATS and no embedder, its log in /work/server-<name>.log; waits (at most
# SERVER_BOOT_SECONDS, 50 ms a try) for /healthz.
start_server() {
  local name=$1 binary=$2 db=$3 port=$4
  shift 4
  mkdir -p "/work/home-$name" /work/web
  [ -f /work/web/index.html ] || echo '<!doctype html><title>corpus</title>' > /work/web/index.html
  env -i PATH="$PATH" HOME="/work/home-$name" TMPDIR=/work/tmp \
    DATABASE_URL="$(PGURL "$db")" DISPATCH_AGENT_TOKEN="corpus-$name" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$port" DISPATCH_SERVER_URL="http://127.0.0.1:$port" \
    DISPATCH_WEB_DIST=/work/web DISPATCH_NATS_DISABLED=1 DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_EMBEDDER_OFF=1 \
    ENVOY_URL=http://127.0.0.1:9 "$@" "$binary" > "/work/server-$name.log" 2>&1 &
  eval "SERVER_${name//-/_}=$!"
  local pid=$! started=$SECONDS
  while [ $((SECONDS - started)) -lt "${SERVER_BOOT_SECONDS:-1200}" ]; do
    curl -fsS -o /dev/null "http://127.0.0.1:$port/healthz" 2> /dev/null && { say "SERVER $name up port=$port db=$db at=$(date -u +%FT%T.%3NZ) after=$((SECONDS - started))s $*"; return 0; }
    kill -0 "$pid" 2> /dev/null || break
    sleep 0.05
  done
  tail -n 60 "/work/server-$name.log"
  fail "server $name"
}

# stop_server <name>
stop_server() {
  local pid
  eval "pid=\${SERVER_${1//-/_}:-}"
  [ -n "$pid" ] || return 0
  kill "$pid" 2> /dev/null
  wait "$pid" 2> /dev/null
  say "SERVER $1 stopped"
}

# settle <db> [fill]: waits until the server over db owes no work of owed's (three reads 5 s apart
# in a row), and with fill, until the head's definition recorded its fill's end; reads
# owed_unversioned and the drain tables (drains) at its start and its end.
settle() {
  local db=$1 calm=0 started=$SECONDS now last=0 unversioned
  owed_unversioned "$db" start
  unversioned=$OWED_UNVERSIONED
  drains settle-start "$db"
  for _ in $(seq 1 "${SETTLE_TRIES:-2400}"); do
    local ended=1
    now=$(owed "$db") || fail "read what $db is owed"
    if [ "${2:-}" = fill ]; then
      ended=$(q "$db" "select count(*) from issue_backlink_count_definitions where fill_ended_at is not null")
    fi
    if owed_zero "$now" && [ "${ended:-0}" -ge 1 ]; then calm=$((calm + 1)); else calm=0; fi
    [ "$calm" -ge 3 ] && { owed_unversioned "$db" end "$unversioned"; drains settle-end "$db"; say "SETTLED $db seconds=$((SECONDS - started))"; return 0; }
    [ $((SECONDS - last)) -lt 60 ] || { say "SETTLE $db seconds=$((SECONDS - started)) $now fill_ended=${ended:-0}"; last=$SECONDS; }
    sleep 5
  done
  owed_unversioned "$db" end "$unversioned"
  drains settle-end "$db"
  fail "settle $db ($(owed "$db"))"
}

# baseline <db>: each copy's rows by arm and Q(NULL), in one REPEATABLE READ snapshot, as lines
# BASELINE <db> <key> <arms...> qnull=<n>, held to the shape's counts.
baseline() {
  local db=$1
  local sql="select i.key,
    (select count(*) from artifacts a where a.issue_key = i.key),
    (select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = i.key),
    (select count(*) from issues c where c.parent_key = i.key),
    (select count(*) from issue_links l where l.target_key = i.key and l.kind = 'blocked_by'),
    (select count(*) from asks k where k.issue_key = i.key and k.state = 'open'),
    (select count(*) from graph_tuples t where t.to_kind = 'issue' and t.to_id = i.key and t.from_kind = 'block'),
    (select count(*) from block_refs r where r.to_kind = 'issue' and r.to_id = i.key and r.node_kind = 'block'),
    (select count(*) from refs r where r.to_kind = 'issue' and r.to_id = i.key),
    (select count(*) from comment_block_refs r where r.to_kind = 'issue' and r.to_id = i.key),
    (select count(*) from message_block_refs r where r.to_kind = 'issue' and r.to_id = i.key),
    (select count(*) from ask_block_refs r where r.to_kind = 'issue' and r.to_id = i.key)
    from issues i where i.key ~ '^SHAPE[A-J]-1$' order by i.key"
  local want="124|1358|65|1|1|4680|3021|2454|1699|106|69"
  local bad=0
  while IFS= read -r row; do
    [ -n "$row" ] || continue
    local key=${row%%|*} arms=${row#*|}
    local n
    n=$(qnull "$db" "$key")
    echo "$key $arms $n" >> "/work/baseline-$db.txt"
    say "BASELINE $db $key arms=$arms qnull=$n"
    [ "$arms" = "$want" ] || { bad=1; say "BASELINE $db $key differs from the shape's $want"; }
  done < <(psql -X -q -tA -h 127.0.0.1 -U postgres -d "$db" <<EOF
begin isolation level repeatable read read only;
$sql;
commit;
EOF
)
  [ "$bad" = 0 ] || fail "baseline $db"
}

# stats <db> <label>: whether the planner has statistics of the four relations the count's arms
# read most, as one line each: the rows and pages pg_class holds, the columns pg_stats holds
# (which a clone copies with its template), and the analyses the cumulative statistics record
# (which a clone starts without).
stats() {
  q "$1" "select c.relname || ' reltuples=' || c.reltuples::bigint || ' relpages=' || c.relpages
      || ' pg_stats_columns=' || (select count(*) from pg_stats p where p.schemaname = 'public' and p.tablename = c.relname)
      || ' last_analyze=' || coalesce(to_char(s.last_analyze, 'HH24:MI:SS'), '-')
      || ' last_autoanalyze=' || coalesce(to_char(s.last_autoanalyze, 'HH24:MI:SS'), '-')
      || ' live=' || coalesce(s.n_live_tup, 0) || ' changed_since_analyze=' || coalesce(s.n_mod_since_analyze, 0)
    from pg_class c left join pg_stat_user_tables s on s.relid = c.oid
    where c.relnamespace = 'public'::regnamespace and c.relname in ('graph_tuples', 'block_refs', 'graph_nodes', 'refs')
    order by c.relname" | sed "s/^/$P-STATS $2 | /"
}

# clone <template> <new db>
clone() {
  for _ in $(seq 1 60); do
    [ "$(q postgres "select count(*) from pg_stat_activity where datname = '$1'")" = 0 ] && break
    sleep 1
  done
  psql -X -q -h 127.0.0.1 -U postgres -c "create database $2 template $1" || fail "clone $1 -> $2"
  # The first clone of each template, as every later one is made the same way: the statistics a
  # timed read meets before it starts.
  if [ ! -e "/work/stats-of-$1" ]; then
    stats "$2" "first clone of $1 ($2)"
    touch "/work/stats-of-$1"
  fi
}

# ---- the catalog difference (decision P3) ----------------------------------------------------------
# The head's backlink-count-catalog-difference.sql, the one comparison the c-write scripts and the
# c-page helper read: its listing run on a database at the base's schema, kept in a file; its
# comparison run on a database the head's server migrated, over that listing. The count's mark
# functions are the distinct functions of the triggers the difference lists, which the timing reads
# sum total_time over, read by the oid each has in the database timed.

# catalog_listing <db>: the base's listing of db into /work/catalog-base.json.
catalog_listing() {
  psql -X -tA -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -d "$1" -f "$CATALOG_SQL" > /work/catalog-base.json \
    || fail "the catalog listing on $1"
  jq -e 'has("triggers") and has("functions") and has("rules") and has("dependents")' /work/catalog-base.json > /dev/null \
    || fail "the catalog listing on $1 lacks a list"
  say "CATALOG-BASE $1 backlink-count-catalog-difference.sql sha256=$(sha256sum "$CATALOG_SQL" | cut -c1-16) $(jq -c '{triggers: (.triggers | length), functions: (.functions | length), rules: (.rules | length), dependents: (.dependents | length)}' /work/catalog-base.json)"
}

# catalog_difference <db> <label>: the difference of db over the base's listing, in
# /work/difference-<label>.json, printed as CATALOG lines: its triggers by relation with the reason
# each is listed, the distinct functions of those triggers (the timed set), the functions they call,
# and each failure. Returns 1 where it lists a failure, which fails the check.
catalog_difference() {
  local db=$1 label=$2
  psql -X -tA -v ON_ERROR_STOP=1 -v base_listing_file=/work/catalog-base.json -h 127.0.0.1 -U postgres -d "$db" -f "$CATALOG_SQL" \
    > "/work/difference-$label.json" || fail "the catalog difference on $db"
  say "CATALOG $label db=$db triggers=$(jq '.triggers | length' "/work/difference-$label.json") relations=$(jq -c '[.triggers[].relation] | unique' "/work/difference-$label.json")"
  jq -r '.triggers[] | "\(.relation) \(.name) \(.function) (\(.why))"' "/work/difference-$label.json" | sed "s/^/$P-CATALOG $label trigger /"
  say "CATALOG $label functions=$(jq -c '[.functions[].signature]' "/work/difference-$label.json") calls=$(jq -c '.calls' "/work/difference-$label.json")"
  jq -c '.failures[]' "/work/difference-$label.json" | sed "s/^/$P-CATALOG $label FAILURE /"
  [ "$(jq '.failures | length' "/work/difference-$label.json")" = 0 ]
}

# catalog_oids <label>: the oids of the difference's functions, comma-separated, for a read of
# pg_stat_user_functions in the database the difference ran on or a clone of it.
catalog_oids() { jq -r '[.functions[].oid] | join(",")' "/work/difference-$1.json"; }

# build_templates: corpus (the base's schema, settled by the base's server) and corpus_head (a clone
# the head's server migrated and filled, settled), each with its baseline; then the catalog
# difference of corpus_head over corpus, which lists only triggers corpus does not hold and fails
# nothing.
build_templates() {
  seed_corpus corpus
  start_server settle-base /work/dispatch-base corpus 8801
  settle corpus
  stop_server settle-base
  baseline corpus
  clone corpus corpus_head
  start_server settle-head /work/dispatch-head corpus_head 8802
  settle corpus_head fill
  stop_server settle-head
  say "FILL $(q corpus_head "select id, fill_started_at, fill_ended_at from issue_backlink_count_definitions")"
  catalog_listing corpus
  catalog_difference corpus_head head || fail "the catalog difference of the head lists a failure"
  local absent
  absent=$(jq '[.triggers[] | select(.why == "the base has no such trigger")] | length' /work/difference-head.json)
  say "TRIGGERS head-listed=$(jq '.triggers | length' /work/difference-head.json) absent-from-the-base=$absent"
  [ "$absent" = "$(jq '.triggers | length' /work/difference-head.json)" ] || fail "the base's corpus holds a trigger the difference lists"
  say "INDEX $(q corpus "select indexdef from pg_indexes where schemaname = 'public' and tablename = 'block_refs'" | tr '\n' ';')"
  baseline corpus_head
  stats corpus "template corpus"
  stats corpus_head "template corpus_head"
}

# elapsed <server name> <user agent prefix>: elapsed_ms of each logged request whose user agent
# starts with the prefix, one per line, with status: "<elapsed> <status> <ua>".
elapsed() {
  grep 'msg="dispatch: request"' "/work/server-$1.log" | grep -E "user_agent=\"?$2" | awk '{
    delete v; ua = ""
    for (i = 1; i <= NF; i++) { if (split($i, kv, "=") == 2) v[kv[1]] = kv[2] }
    if (match($0, /user_agent="[^"]*"/)) ua = substr($0, RSTART + 12, RLENGTH - 13)
    else if (match($0, /user_agent=[^ ]*/)) ua = substr($0, RSTART + 11, RLENGTH - 11)
    print v["elapsed_ms"], v["status"], ua
  }'
}

# p <percentile>: nearest rank of stdin's first field; "-" for no sample.
p() { sort -n | awk -v q="$1" '{a[NR]=$1} END{if (NR == 0) {print "-"; exit} r=int((q*NR+99)/100); if (r < 1) r = 1; print a[r]}'; }
