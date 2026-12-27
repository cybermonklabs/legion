#!/usr/bin/env bash
# INFRA-7290's count Job library (INFRA-6776's lib.sh, carried), sourced at the top of each
# check's script (make-run.sh concatenates them): Postgres 18 with pgvector and pg_textsearch on
# loopback with CI's settings, the head ($SOURCE), the base ($BASE) and the seed tree ($SEED_TREE)
# checked out, the servers built. Every line a reader acts on starts with the check's prefix
# ($P-).
set -uo pipefail
export GOPATH=/work/go GOCACHE=/work/go-cache GOMODCACHE=/work/go/pkg/mod GOFLAGS=-modcacherw GOTOOLCHAIN=auto
export TMPDIR=/work/tmp
mkdir -p "$TMPDIR"
: "${P:?P names the line prefix of the check}"
BASE=${BASE:-b53a7a8dc62853ee41df9f9dcbaef6381964a919}
export PGBIN=/usr/lib/postgresql/18/bin
export PATH="$PGBIN:$PATH"
say() { echo "$P-$*"; }
fail() { echo "$P-FAILED $*"; exit 1; }

# The run script's sha256 ties the record to the archive's version whose make-run.sh wrote it.
say "JOB pod=${POD_NAME:-?} node=${NODE_NAME:-?} source=${SOURCE:-} base=$BASE run.sh=$(sha256sum /work/run.sh 2> /dev/null | cut -c1-64) nproc=$(nproc) cpu.max=$(cat /sys/fs/cgroup/cpu.max 2> /dev/null) cpu='$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//')'"

start_postgres() {
  "$PGBIN/initdb" -D /work/pg -U postgres --auth=trust -E UTF8 --locale-provider=icu --icu-locale=en-US --locale=C.UTF-8 --no-sync > /work/initdb.log 2>&1 || { cat /work/initdb.log; fail initdb; }
  # CI's settings (.github/scripts/postgres-service-settings.sh at the head: pg_textsearch preloaded,
  # which main's migration 20261208053027 creates, with compress_segments off), and
  # pg_stat_statements for the traces. PG_START_OPTS is exported so cold.sh starts Postgres again
  # on the same options.
  export PG_START_OPTS="-p 5432 -k /work -c listen_addresses=127.0.0.1 -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_connections=1071 -c max_prepared_transactions=10 -c shared_preload_libraries=pg_textsearch,pg_stat_statements${PG_PRELOAD_EXTRA:-} -c pg_textsearch.compress_segments=off -c dynamic_shared_memory_type=mmap ${PG_EXTRA_OPTS:-}"
  "$PGBIN/pg_ctl" -D /work/pg -l /work/pg.log -w -t 120 -o "$PG_START_OPTS" start > /dev/null \
    || { cat /work/pg.log; fail postgres; }
  say "POSTGRES $(psql -X -tA -h 127.0.0.1 -U postgres -c 'select version()') preload=$(psql -X -tA -h 127.0.0.1 -U postgres -c 'show shared_preload_libraries')"
  export DISPATCH_TEST_DATABASE_URL="postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable"
  export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
}

# checkout <dir> <commit> [overlay]: the public repository at commit (a full id) in dir, with the
# overlay's files over it.
checkout() {
  [[ $2 =~ ^[0-9a-f]{40}$ ]] || fail "checkout: '$2' is no full commit id"
  git init -q "$1" && git -C "$1" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$2" && git -C "$1" checkout -q FETCH_HEAD \
    || fail "clone $2"
  if [ -n "${3:-}" ]; then base64 -d <<< "$3" | tar -C "$1" -xzf - || fail overlay; fi
  say "TREE $1 $(git -C "$1" rev-parse HEAD) $(git -C "$1" add -A && git -C "$1" write-tree)"
}

# A control's worktree is the head's checkout itself, changed for the control's build or test and
# taken back after it: go's build cache keys a package by its directory, so a copy of the tree
# elsewhere would compile every package of the module again. checkout staged the head's tree (its
# overlay included), so what differs from the index is the control's change alone.

# head_diff <name>: the control's change of the head, each changed line and each new file's lines
# printed.
head_diff() {
  local added f
  added=$(git -C /work/head ls-files --others --exclude-standard)
  say "WORKTREE $1 $(git -C /work/head diff --stat | tail -1)${added:+ new: $(paste -sd' ' <<< "$added")}"
  git -C /work/head diff -U0 | grep -E '^[+-][^+-]' | cut -c1-240 | sed "s/^/$P-WORKTREE $1 | /"
  for f in $added; do cut -c1-240 "/work/head/$f" | sed "s/^/$P-WORKTREE $1 | +/"; done
}

# head_restore: the head's checkout as checkout left it.
head_restore() {
  git -C /work/head checkout -q -- . && git -C /work/head clean -fdq || fail "take a control's change back from the head"
  git -C /work/head diff --quiet && [ -z "$(git -C /work/head ls-files --others --exclude-standard)" ] \
    || fail "the head differs from its checkout after a control"
}

# build_server <dir> <out>: that tree's Dispatch server.
build_server() {
  (cd "$1/packages/envoy" && go build -o "$2" ./cmd/dispatch) > "$2.build.log" 2>&1 || { tail -n 40 "$2.build.log"; fail "build $1"; }
  say "BUILT $2 from $1 sha256=$(sha256sum "$2" | cut -c1-64)"
}

# run_go <name> <dir> <pattern> <packages...>: the named cases with -v from the tree's
# packages/envoy; each verdict line printed as $P-<name>, the whole output as $P-<name>-why.
run_go() {
  local name=$1 dir=$2 pattern=$3
  shift 3
  local started=$SECONDS
  (cd "$dir/packages/envoy" && go test "$@" -run "$pattern" -count=1 -v -timeout 60m) > "/work/$name.log" 2>&1
  local status=$?
  grep -E '^\s*--- (PASS|FAIL|SKIP)|^(ok |FAIL|panic)' "/work/$name.log" | cut -c1-600 | sed "s/^/$P-$name /"
  echo "$P-$name status=$status seconds=$((SECONDS - started))"
  # The pod takes /work with it, and what a passing case lists is in no verdict line.
  sed "s/^/$P-$name-why /" "/work/$name.log"
  return $status
}
# corpus.sh (after lib.sh): the corpus of production's sizes (plan section 9), the servers that
# read it, and the catalog difference of the issue backlink count (decision P3). Needs /work/head
# and /work/base checked out, and, for the corpus, $SHAPE_JSON (c-cause-infra-481.json).
PROJECTS=SHAPEA,SHAPEB,SHAPEC,SHAPED,SHAPEE,SHAPEF,SHAPEG,SHAPEH,SHAPEI,SHAPEJ
BASE_NEWEST=${BASE_NEWEST:-20261219115016}
# SEED_TREE: the tree whose seed-issue-shape writes the corpus, a full commit id the params pin
# (their comment says why that tree). Its seeder and the refs code it calls must write the corpus at
# the base's schema; baseline then holds the seeded corpus to the earlier records' census.
: "${SEED_TREE:?SEED_TREE names the tree whose seeder writes the corpus}"
# SEED_THROUGH: the base's newest migration. The base's server migrates the corpus, so it holds the
# base's schema whole; the seeder then migrates through SEED_THROUGH and applies only the seed
# tree's own migrations numbered at or below it that the base lacks.
SEED_THROUGH=${SEED_THROUGH:-$BASE_NEWEST}
# SHAPE_ARMS and SHAPE_QNULL: each of SHAPEA-1..SHAPEJ-1's arms and the base statement's Q(NULL) in
# the corpus the earlier records read (infra-7290-m9-cwrite-246tz, infra-7290-m9-cwrite-fn-p2xwr,
# infra-7290-m9-clag-zxvgb). baseline holds the seeded corpus to both, so another corpus stops the
# run before anything is timed.
SHAPE_ARMS="124|1358|65|1|1|4680|3021|2454|1699|106|69"
SHAPE_QNULL=5085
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
  local seed_is="the head"
  [ "$SEED_TREE" = "${SOURCE:-}" ] || seed_is="not the head ${SOURCE:-}: the params' SEED_TREE comment says why"
  say "SEED-TREE $SEED_TREE ($seed_is)"
  (cd /work/seed/packages/envoy && ISSUE_SHAPE_DATABASE_URL="$(PGURL "$1")" ISSUE_SHAPE_FILE=/work/shape.json \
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

# block_index_owed <versioned|unversioned>: the block index owed to documents, counted. A row is
# owed while its version is null or its store mark stands. The block-index loop reads each owed
# document's newest document version, 0 where it has none (docs.Service.owedDocuments,
# versions.IsDocument), and leaves a document at 0 owed (indexOwedDocument): the seed writes
# documents with blocks and no version, and a migration of main owes a block index to each document
# with a block of no position, those included, so no build drains them. versioned counts the rows
# the loop drains, unversioned the rest.
block_index_owed() {
  local op='<>'
  [ "$1" = versioned ] || op='='
  echo "(select count(*) from public.document_block_versions b where (b.version is null or b.store_owed_at is not null)
      and coalesce((select max(v.number) from public.artifact_versions v where v.artifact_id = b.artifact_id
        and (v.markdown is not null or exists (select from public.artifact_version_forms version_form
          where version_form.version_id = v.id and version_form.text_form is not null))), 0) $op 0)"
}

# The drain tables main's migrations add past 5b70d2ad. The one source rule's live and bootstrap
# queues are drained by the forms duty, which every server starts with only a lease of its own
# database (internal/dispatch/docs/refs_forms.go:29-35, 133-164; cmd/dispatch/startup_store_loops.go:86)
# and which runs over the whole database once after a deploy, so settle waits for them on either side
# (owed's one_source); the seed's kinds still unread (refs_one_source_seed_cursor) owe the bootstrap
# queue rows not written yet. The other two have drains that no server here runs, so drains counts
# them and nothing waits on them: rows a timed run adds to them are that side's own write cost.
DRAIN_TABLES=(refs_one_source_owed refs_one_source_seed_owed delivery_owed_envelopes merge_window_base_moves_owed)
declare -A DRAIN_UNWAITED=(
  [delivery_owed_envelopes]="not waited on: its drain, the delivery reconcile, idles without a GitHub App key, which start_server does not give, and its one writer is the NATS intake, which every server here runs without (internal/dispatch/delivery/reconcile.go:179-190, owed_deliveries.go:42-101)"
  [merge_window_base_moves_owed]="not waited on: its drain, the merge window reconcile, starts only with DISPATCH_MERGE_WINDOW_REPOS, which needs NATS, and its one writer is the NATS intake (cmd/dispatch/startup_github_loops.go:123-132, settings.go:218-225; internal/dispatch/delivery/window_apply.go:471-499)"
)

# drains <when> <db>: one DRAIN line per drain table of db: its rows, the bootstrap queue's with the
# seed's unread kinds, and whether settle waits for it; or its absence, as to_regclass reads it.
drains() {
  local when=$1 db=$2 t n
  for t in "${DRAIN_TABLES[@]}"; do
    [ -n "$(q "$db" "select to_regclass('public.$t')")" ] || { say "DRAIN $when $db $t absent"; continue; }
    n=$(q "$db" "select count(*) from $t")
    [ "$t" != refs_one_source_seed_owed ] || n="$n seed_kinds_unread=$(q "$db" 'select count(*) from refs_one_source_seed_cursor where done_at is null')"
    say "DRAIN $when $db $t=$n ${DRAIN_UNWAITED[$t]:-waited on}"
  done
}

# one_source_owed <db>: the one source rule's two queues and the seed's unread kinds, as an SQL term;
# a table db lacks (to_regclass) adds nothing.
one_source_owed() {
  local t term=0
  for t in refs_one_source_owed refs_one_source_seed_owed; do
    [ -z "$(q "$1" "select to_regclass('public.$t')")" ] || term+=" + (select count(*) from $t)"
  done
  [ -z "$(q "$1" "select to_regclass('public.refs_one_source_seed_cursor')")" ] ||
    term+=" + (select count(*) from refs_one_source_seed_cursor where done_at is null)"
  echo "$term"
}

# owed <db>: what the server still owes the corpus before a measurement may read it, by kind: the
# re-index queues, the mentions owed an excerpt, the search queue and fill, the priority fill, the
# block index the loop can drain, the windows and the one source rule's queues.
owed() {
  local one
  one=$(one_source_owed "$1")
  q "$1" "select 'grammar=' || (select count(*) from refs_grammar_owed) || ' forms=' || (select count(*) from refs_forms_owed)
    || ' block_grammar=' || (select count(*) from block_grammar_owed)
    || ' excerpts=' || (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null)
    || ' search_queue=' || (select count(*) from search_items_queue) || ' search_fill=' || (select count(*) from search_items_fill where not done)
    || ' priority_fill=' || (select count(*) from priority_members_fill where not done)
    || ' document_index=' || $(block_index_owed versioned)
    || ' windows=' || ($(window_owed documents) + $(window_owed comments) + $(window_owed messages) + $(window_owed asks))
    || ' one_source=' || ($one)"
}
owed_zero() { [[ $1 =~ ^grammar=0\ forms=0\ block_grammar=0\ excerpts=0\ search_queue=0\ search_fill=0\ priority_fill=0\ document_index=0\ windows=0\ one_source=0$ ]]; }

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
  drains settle-start "$db"
  owed_unversioned "$db" start
  unversioned=$OWED_UNVERSIONED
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
  fail "settle $db ($(owed "$db"))"
}

# baseline <db> [qnull]: each copy's rows by arm and Q(NULL), in one REPEATABLE READ snapshot, as
# lines BASELINE <db> <key> <arms...> qnull=<n>. It fails unless all ten of SHAPEA-1..SHAPEJ-1 read
# SHAPE_ARMS and, where qnull is given, that Q(NULL).
baseline() {
  local db=$1 want_q=${2:-}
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
  local bad=0 seen=0
  while IFS= read -r row; do
    [ -n "$row" ] || continue
    local key=${row%%|*} arms=${row#*|}
    local n
    n=$(qnull "$db" "$key")
    seen=$((seen + 1))
    echo "$key $arms $n" >> "/work/baseline-$db.txt"
    say "BASELINE $db $key arms=$arms qnull=$n"
    [ "$arms" = "$SHAPE_ARMS" ] || { bad=1; say "BASELINE $db $key differs from the shape's $SHAPE_ARMS"; }
    [ -z "$want_q" ] || [ "$n" = "$want_q" ] || { bad=1; say "BASELINE $db $key reads qnull=$n, not $want_q"; }
  done < <(psql -X -q -tA -h 127.0.0.1 -U postgres -d "$db" <<EOF
begin isolation level repeatable read read only;
$sql;
commit;
EOF
)
  [ "$seen" = 10 ] || { bad=1; say "BASELINE $db holds $seen of the ten copies SHAPEA-1..SHAPEJ-1"; }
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

# kept_settled <server> <db> [bound]: kept_settle (kept-settle.sh) on db; an ask kept count
# (cybermonklabs/legion#10660) unsettled at the bound fails the run. The bound defaults to
# KEPT_SETTLE_SECONDS, 1,800 s: a seeded corpus's first start counts every ask, and a clone of a
# settled template reads settled at once.
kept_settled() {
  kept_settle "$1" "${3:-${KEPT_SETTLE_SECONDS:-1800}}" -h 127.0.0.1 -U postgres -d "$2" ||
    fail "the ask kept count of $2 did not settle on $1"
}

# build_templates: corpus (the base's schema, settled by the base's server, its ask kept count
# settled) and corpus_head (a clone the head's server migrated and filled, settled), each with its
# baseline; then the catalog difference of corpus_head over corpus, which lists only triggers corpus
# does not hold and fails nothing. Every clone of either starts on a settled ask kept count.
build_templates() {
  seed_corpus corpus
  start_server settle-base /work/dispatch-base corpus 8801
  settle corpus
  kept_settled settle-base corpus
  stop_server settle-base
  baseline corpus "$SHAPE_QNULL"
  clone corpus corpus_head
  start_server settle-head /work/dispatch-head corpus_head 8802
  settle corpus_head fill
  kept_settled settle-head corpus_head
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
# kept-settle.sh: the wait for a settled ask kept count (cybermonklabs/legion#10660), which a
# harness runs against each server's database before its first timed or compared request where the
# server booted over a seeded or copied database.
#
# kept_settle <server> <bound seconds> <psql connection arguments...>: reads KEPT_SETTLE_SQL every
# 2 s until it reads settled=t, and prints one KEPT-SETTLED line with that reading and the seconds
# it waited; every 60 s it prints a KEPT-SETTLE line with the reading so far; past the bound it
# prints KEPT-SETTLE-TIMEOUT with the last reading and returns 1, and a reading psql cannot make
# returns 2. The caller fails its run on either. Lines start with ${P:-KEPT}-.

# Every ask has its row, keyed as the worker keys it (refs/kept_counts_worker.go at b57518e8: the
# fill's list and its upsert, target_kind 'ask' and the ask's id as text), and no mark or pending
# row is left. psql's \if keeps a schema without #10660's tables from parsing the read: such a
# database owes the worker nothing.
KEPT_SETTLE_SQL=$(cat << 'KEPT_SETTLE_SQL_TEXT'
select (pg_catalog.to_regclass('public.backlink_counts') is not null) as kept_present \gset
\if :kept_present
select 'kept=present asks=' || s.asks || ' rows=' || s.rows_ || ' missing=' || s.missing || ' marks=' || s.marks
  || ' pending=' || s.pending || ' definitions=' || s.definitions || ' storages=' || s.storages || ' epoch=' || s.epoch
  || ' newest_count_age_s=' || coalesce(s.newest_age::text, 'none')
  || ' settled=' || case when s.missing = 0 and s.marks = 0 and s.pending = 0 then 't' else 'f' end
from (
  select
    (select count(*) from public.asks) as asks,
    (select count(*) from public.backlink_counts where target_kind = 'ask') as rows_,
    (select count(*) from public.asks a
      where not exists (select from public.backlink_counts c where c.target_kind = 'ask' and c.target_id = a.id::text)) as missing,
    (select count(*) from public.backlink_marks) as marks,
    (select count(*) from public.backlink_pending) as pending,
    (select count(distinct definition) from public.backlink_counts) as definitions,
    (select count(distinct storage) from public.backlink_counts) as storages,
    (select epoch from public.backlink_count_epochs) as epoch,
    (select round(extract(epoch from now() - max(counted_at)))::bigint from public.backlink_counts) as newest_age
) s;
\else
select 'kept=absent settled=t';
\endif
KEPT_SETTLE_SQL_TEXT
)

kept_settle_read() {
  psql -X -q -tA -v ON_ERROR_STOP=1 "$@" <<< "$KEPT_SETTLE_SQL" 2>&1
}

kept_settle() {
  local server=$1 bound=$2 started=$SECONDS shown=$SECONDS line
  shift 2
  while :; do
    if ! line=$(kept_settle_read "$@"); then
      echo "${P:-KEPT}-KEPT-SETTLE-FAILED server=$server the reading failed: $(paste -sd' ' <<< "$line")"
      return 2
    fi
    if [[ $line == *' settled=t' ]]; then
      echo "${P:-KEPT}-KEPT-SETTLED server=$server waited_s=$((SECONDS - started)) bound_s=$bound $line"
      return 0
    fi
    if [ $((SECONDS - started)) -ge "$bound" ]; then
      echo "${P:-KEPT}-KEPT-SETTLE-TIMEOUT server=$server waited_s=$((SECONDS - started)) bound_s=$bound $line"
      return 1
    fi
    if [ $((SECONDS - shown)) -ge 60 ]; then
      echo "${P:-KEPT}-KEPT-SETTLE server=$server waited_s=$((SECONDS - started)) bound_s=$bound $line"
      shown=$SECONDS
    fi
    sleep 2
  done
}
# kept-stats.sh (after the script's q, say and fail): the work of main's ask kept count worker
# (cybermonklabs/legion#10660, refs/kept_counts_worker.go), which runs in every server process, base
# and head alike, read beside a timed window. kept_begin <label> <db> and kept_end <label> <db> bound
# the window; kept_end prints, for db alone:
#   - each of the worker's statements that ran in the window, from pg_stat_statements read at both
#     ends (track = top, so a trigger's own statements are the write's, not listed here): its calls,
#     total and mean time and its text;
#   - every transaction of the worker's that was open while the window ran, from pg_stat_activity read
#     every 200 ms on one connection (psql's \watch), so the reader adds no connection per sample.
# A statement is the worker's where its text, blanks folded, starts as one of the statements the
# worker sends at cybermonklabs/legion f98ad18b and ccd91893 (refs/kept_counts_worker.go and
# kept_counts.go, the same at both): its setting, its locks, its read and delete of the pending rows
# and its expansion of them, its epoch,
# its read of the marks, its fill reads, its count, key and store statements, its delete of the
# marks, its storage read (the one that reads backlink_count_epochs) and its notify. Each form takes
# the normalized text pg_stat_statements keeps ($n for a constant) and the raw text pg_stat_activity
# shows. The worker's notify, select pg_notify($1, ''), is the one form another sender could share.
# Lines start <P>-KEPT-WORK.
KEPT_STATEMENT_RX='^ ?(set local dispatch\.backlink_counts_worker'\
'|select pg_try_advisory_xact_lock\(hashtext\((\$1|'"'"'backlink_counts'"'"')\), (\$2|0)\) ?$'\
'|select id, kind, key from backlink_pending order by id limit '\
'|with pending_taken \(kind, key\) as \( select \* from unnest\('\
'|update backlink_count_epochs set epoch'\
'|delete from backlink_pending where id = any\('\
'|select m\.target_id from \( select distinct target_id from backlink_marks '\
'|select a\.id::text from asks a where not exists \( select (\$[0-9]+|1) from backlink_counts c '\
'|insert into backlink_counts \(target_kind, target_id, definition, storage, count, keys, deltas, counted_at\)'\
'|delete from backlink_marks where target_kind = (\$1|'"'"'ask'"'"') and target_id = any\('\
'|with targets \(to_kind, to_id\) as \( select '\
'|select coalesce\(sum\(n\), (\$[0-9]+|0)\) from \('\
'|select coalesce\(\(.* from backlink_count_epochs epochs'\
'|select pg_notify\(\$1, ('"''"'|\$2)\) ?$)'
KEPT_SAMPLE_MS=${KEPT_SAMPLE_MS:-200}

kept_psql() { psql -X -q -tA -h 127.0.0.1 ${PGPORT_OWN:+-p "$PGPORT_OWN"} -U postgres "$@"; }

# kept_snapshot <db> <file>: the worker's statements in db so far, one per line:
# queryid|calls|total_ms|text.
kept_snapshot() {
  kept_psql -d postgres -c "select s.queryid, sum(s.calls), round(sum(s.total_exec_time)::numeric, 3),
      left(regexp_replace(min(s.query), '\s+', ' ', 'g'), 200)
    from pg_stat_statements s join pg_database d on d.oid = s.dbid
    where d.datname = '$1' and regexp_replace(s.query, '\s+', ' ', 'g') ~* \$rx\$$KEPT_STATEMENT_RX\$rx\$
    group by s.queryid" > "$2" || fail "read the kept count worker's statements in $1"
}

kept_begin() {
  local label=$1 db=$2 file=/work/kept-$1
  [ -d /work ] && [ -w /work ] || file=$W/kept-$1
  PGOPTIONS='-c client_min_messages=warning' kept_psql -d postgres -c 'create extension if not exists pg_stat_statements' > /dev/null || fail "pg_stat_statements"
  kept_snapshot "$db" "$file.before"
  # One line a sample: the time, how many of the worker's transactions were open in db, the oldest
  # one's age in ms, their pids and the last statement of each.
  printf '%s\n' "select to_char(clock_timestamp(), 'HH24:MI:SS.MS'), count(*), coalesce(max(round(extract(epoch from clock_timestamp() - xact_start) * 1000)), 0),
      coalesce(string_agg(pid::text, ','), ''), coalesce(string_agg(distinct left(regexp_replace(query, '\s+', ' ', 'g'), 60), ' / '), '')
    from pg_stat_activity where datname = '$db' and xact_start is not null and pid <> pg_backend_pid()
      and regexp_replace(query, '\s+', ' ', 'g') ~* \$rx\$$KEPT_STATEMENT_RX\$rx\$ \\watch $(python3 -c "print($KEPT_SAMPLE_MS / 1000)")" |
    psql -X -q -tA -h 127.0.0.1 ${PGPORT_OWN:+-p "$PGPORT_OWN"} -U postgres -d postgres -F '|' > "$file.xacts" 2> "$file.xacts.err" &
  KEPT_SAMPLER=$!
  KEPT_FILE=$file
}

kept_end() {
  local label=$1 db=$2 file=$KEPT_FILE
  kill "$KEPT_SAMPLER" 2> /dev/null
  wait "$KEPT_SAMPLER" 2> /dev/null
  kept_snapshot "$db" "$file.after"
  python3 - "$file" "$P-KEPT-WORK $label db=$db" << 'PYEOF'
import sys
path, head = sys.argv[1], sys.argv[2]
def read(name):
    rows = {}
    for line in open(path + name):
        parts = line.rstrip("\n").split("|", 3)
        if len(parts) == 4 and parts[0]:
            rows[parts[0]] = (int(parts[1]), float(parts[2]), parts[3])
    return rows
before, after = read(".before"), read(".after")
calls = total = 0
for qid, (c, t, text) in sorted(after.items(), key=lambda kv: -(kv[1][1] - before.get(kv[0], (0, 0.0, ""))[1])):
    c0, t0, _ = before.get(qid, (0, 0.0, ""))
    dc, dt = c - c0, round(t - t0, 3)
    if dc > 0:
        calls += dc; total += dt
        print(f"{head} statement calls={dc} total_ms={dt} mean_ms={round(dt / dc, 3)} query={text}")
samples = open_samples = 0
oldest = 0.0
pids, open_lines = set(), []
for line in open(path + ".xacts"):
    parts = line.rstrip("\n").split("|")
    if len(parts) < 5 or not parts[1].isdigit():
        continue
    samples += 1
    if int(parts[1]) > 0:
        open_samples += 1
        oldest = max(oldest, float(parts[2]))
        pids.update(p for p in parts[3].split(",") if p)
        open_lines.append(line.rstrip("\n"))
print(f"{head} summary statements_calls={calls} total_ms={round(total, 3)} samples={samples} "
      f"samples_with_an_open_worker_transaction={open_samples} oldest_open_ms={oldest:g} pids={','.join(sorted(pids)) or '-'}")
for line in open_lines[:20]:
    print(f"{head} open {line}")
PYEOF
  [ -s "$file.xacts.err" ] && sed "s/^/$P-KEPT-WORK $label sampler-error /" "$file.xacts.err" | head -5
  return 0
}
# marks.sh (after lib.sh and corpus.sh): c-write's time of the issue count's mark functions and the
# controls that change the head's catalog. The mark functions are the catalog difference's
# (corpus.sh, catalog_difference: the distinct functions of the triggers the head adds or changes
# over the base), read in each timed database by their oids there; their time is the sum of
# pg_stat_user_functions' total_time over them, each counted once, with track_functions = pl, read
# before and after each write. self_time's sum is printed beside it, so a helper that a listed
# function calls (the sixth control) is told from the functions' own work.

# fn_totals <db> <label>: "<total_time> <self_time>" summed over the difference <label>'s functions.
fn_totals() {
  q "$1" "select coalesce(round(sum(f.total_time)::numeric, 3), 0) || ' ' || coalesce(round(sum(f.self_time)::numeric, 3), 0)
    from pg_stat_user_functions f where f.funcid in ($(catalog_oids "$2"))"
}

# fn_timed <db> <label> <what>: the timed list beside the difference: each function of the
# difference, by its oid in db, with the signature db gives that oid and its calls, total and self
# time so far. A function whose oid names another signature in db, or none, means the timed list is
# not the difference, which fails the check.
fn_timed() {
  local bad
  jq -r '.functions[] | "\(.oid) \(.signature)"' "/work/difference-$2.json" | while read -r oid signature; do
    echo "$P-TIMED $3 db=$1 $signature oid=$oid $(q "$1" "select coalesce((select p.oid::regprocedure::text from pg_proc p where p.oid = $oid), 'none')
      || ' calls=' || coalesce(f.calls, 0) || ' total_ms=' || coalesce(round(f.total_time::numeric, 3), 0) || ' self_ms=' || coalesce(round(f.self_time::numeric, 3), 0)
      from (select 1) one left join pg_stat_user_functions f on f.funcid = $oid")"
  done
  bad=$(jq -r '.functions[] | "\(.oid)|\(.signature)"' "/work/difference-$2.json" | while IFS='|' read -r oid signature; do
    [ "$(q "$1" "select coalesce((select p.oid::regprocedure::text from pg_proc p where p.oid = $oid), 'none')")" = "$signature" ] || echo "$signature"
  done)
  [ -z "$bad" ] || { say "TIMED $3 differs from the catalog difference $2: $bad"; return 1; }
  say "TIMED $3 is the catalog difference $2: $(jq '.functions | length' "/work/difference-$2.json") functions"
}

# fn_after <db> <label> <before>: the totals once the write's counts are in. A backend sends its
# counts to the shared statistics when a transaction ends at most once a second, and otherwise from
# its idle timer (PGSTAT_IDLE_INTERVAL, ten seconds), so the read waits until the total has moved
# and then held still for eleven seconds: every backend the write and its settlement ran on has
# sent its counts by then.
fn_after() {
  local now last=$3 moved=0 still=0 i
  for i in $(seq 1 120); do
    sleep 0.5
    now=$(fn_totals "$1" "$2")
    if [ "$now" != "$last" ]; then last=$now moved=1 still=0; else still=$((still + 1)); fi
    [ "$moved" = 1 ] && [ "$still" -ge 22 ] && break
  done
  echo "$last"
}

# links_doc <n> <links>: links/10 paragraphs, each citing the ten large issues.
links_doc() {
  local n=$1 links=$2 i k
  printf '# links %s run %s\n\n' "$links" "$n"
  for i in $(seq 1 $((links / 10))); do
    printf 'Paragraph %s of run %s cites' "$i" "$n"
    for k in A B C D E F G H I J; do printf ' dispatch://SHAPE%s-1' "$k"; done
    printf '.\n\n'
  done
}

# fn_quiet <db> <label>: waits (at most 10 minutes) until no mark function has run for 15 s, so no
# work of the server's own start (a fill's or a sweep's writes) is read as a write's.
fn_quiet() {
  local last now still=0 i
  last=$(fn_totals "$1" "$2")
  for i in $(seq 1 1200); do
    sleep 0.5
    now=$(fn_totals "$1" "$2")
    if [ "$now" = "$last" ]; then still=$((still + 1)); else last=$now still=0; fi
    [ "$still" -ge 30 ] && { say "FN-QUIET $1 after $((i / 2)) s"; return 0; }
  done
  say "FN-QUIET $1 never quiet for 15 s in 10 minutes"
  # What keeps a mark function running: the counted tables' row changes over 5 s, the functions'
  # calls, and the statements running.
  local tables="relname in ('refs', 'block_refs', 'graph_tuples', 'graph_nodes', 'document_blocks', 'artifacts', 'issues', 'issue_links', 'comments', 'messages', 'asks')"
  local funcs="funcid in ($(catalog_oids "$2"))"
  q "$1" "select relname, n_tup_ins, n_tup_upd, n_tup_del from pg_stat_user_tables where $tables order by 1" > /work/quiet-1.txt
  q "$1" "select funcname, calls from pg_stat_user_functions where $funcs order by 1" > /work/quiet-f1.txt
  sleep 5
  q "$1" "select relname, n_tup_ins, n_tup_upd, n_tup_del from pg_stat_user_tables where $tables order by 1" > /work/quiet-2.txt
  q "$1" "select funcname, calls from pg_stat_user_functions where $funcs order by 1" > /work/quiet-f2.txt
  paste -d'|' /work/quiet-1.txt /work/quiet-2.txt | sed "s/^/$P-FN-QUIET-TABLES $1 /"
  paste -d'|' /work/quiet-f1.txt /work/quiet-f2.txt | sed "s/^/$P-FN-QUIET-FUNCS $1 /"
  q "$1" "select pid, application_name, state, left(regexp_replace(query, '\s+', ' ', 'g'), 200) from pg_stat_activity
    where datname = '$1' and pid <> pg_backend_pid() and state <> 'idle'" | sed "s/^/$P-FN-QUIET-ACTIVE $1 /"
}

# pf <percentile>: nearest rank of stdin's first field, as a decimal; "-" for no sample.
pf() { sort -g | awk -v q="$1" '{a[NR]=$1} END{if (NR == 0) {print "-"; exit} r=int((q*NR+99)/100); if (r < 1) r = 1; print a[r]}'; }

# fn_writes <name> <port> <db> <label> <links...>: 3 warm-up and 20 timed versions at each size, each
# changing every paragraph and so every link, the mark functions of difference <label> read before
# and after each; prints each size's total_time per write (marks_ms) and self_time per write
# (self_ms) at p50 and p90, the total's cost per link, and the version's elapsed_ms beside them, and
# each round's total and self, warm-ups included (FN-ROUNDS: n:total:self in round order).
# /work/fn-<name>-<links> keeps each timed write's total, /work/fn-self-<name>-<links> its self.
fn_writes() {
  local name=$1 port=$2 db=$3 label=$4 links n before after status dt ds
  shift 4
  for links in "$@"; do
    : > "/work/fn-$name-$links"
    : > "/work/fn-self-$name-$links"
    : > "/work/fn-rounds-$name-$links"
    for n in $(seq -2 20); do
      [ "$n" = 1 ] && kept_begin "fn-$name-$links" "$db"
      jq -n --arg c "$(links_doc "$n" "$links")" --arg name "fn-links-$links.md" '{name: $name, content: $c}' > /work/doc.json
      before=$(fn_totals "$db" "$label")
      status=$(post "$port" "cw-$name-fn$links#$n" /api/v1/issues/SHAPEJ-2/artifacts "@/work/doc.json")
      case "$status" in 2??) ;; *) say "WRITE $name fn$links#$n status=$status" ;; esac
      after=$(fn_after "$db" "$label" "$before")
      read -r dt ds < <(python3 -c "print(round(${after% *} - ${before% *}, 3), round(${after#* } - ${before#* }, 3))")
      echo "$n:$dt:$ds" >> "/work/fn-rounds-$name-$links"
      if [ "$n" -ge 1 ]; then
        echo "$dt" >> "/work/fn-$name-$links"
        echo "$ds" >> "/work/fn-self-$name-$links"
      fi
    done
    kept_end "fn-$name-$links" "$db"
    elapsed "$name" "cw-$name-fn$links#" | awk '{ n = $3; sub(/.*#/, "", n); if (n + 0 >= 1 && $2 ~ /^2/) print $1 }' > "/work/fn-elapsed-$name-$links"
    local p90 p50 s90
    p90=$(pf 90 < "/work/fn-$name-$links") p50=$(pf 50 < "/work/fn-$name-$links") s90=$(pf 90 < "/work/fn-self-$name-$links")
    say "FN $name links=$links writes=$(wc -l < "/work/fn-$name-$links") marks_ms_p50=$p50 marks_ms_p90=$p90 self_ms_p50=$(pf 50 < "/work/fn-self-$name-$links") self_ms_p90=$s90 per_link_us_p50=$(python3 -c "print(round($p50 / $links * 1000, 1))") elapsed_p50=$(p 50 < "/work/fn-elapsed-$name-$links") elapsed_p90=$(p 90 < "/work/fn-elapsed-$name-$links") total=[$(paste -sd' ' "/work/fn-$name-$links")] self=[$(paste -sd' ' "/work/fn-self-$name-$links")]"
    say "FN-ROUNDS $name links=$links [$(paste -sd' ' "/work/fn-rounds-$name-$links")]"
  done
}

# over15 <ms>: whether the value is over the 15 ms bound.
over15() { python3 -c "import sys; sys.exit(0 if float('$1') > 15 else 1)"; }

# ---- the controls that change the head's catalog ---------------------------------------------------
# Each is the head's worktree changed for its build (lib.sh, head_diff and head_restore), whose
# migrations hold the change: a migration numbered after the count's own, or the count's first
# migration patched, so the server built from it migrates the change in as the head's own.
MIGRATIONS=packages/envoy/internal/dispatch/store/migrations

# control_change <name> [dir]: the control's change, made in the head's worktree (dir, /work/head
# unless named). The count's first migration is the one named *_issue_backlink_counts.up.sql; a
# control's own migration takes the version one above the count's last, so it applies after them.
control_change() {
  local dir=${2:-/work/head} last
  COUNT_MIGRATION=$MIGRATIONS/$(cd "$dir/$MIGRATIONS" && ls -- *_issue_backlink_counts.up.sql) || fail "find the count's first migration"
  last=$(cd "$dir/$MIGRATIONS" && ls -- *_issue_backlink_*.up.sql | sort | tail -n 1 | cut -d_ -f1)
  CONTROL_MIGRATION=$MIGRATIONS/$((last + 1))_zz_c_write_control.up.sql
  case $1 in
    fourth)
      # A trigger outside the count's on refs, which the version write's references write, whose
      # function waits 20 ms on each call.
      cat > "$dir/$CONTROL_MIGRATION" <<'SQL'
-- c-write's fourth control, a scratch worktree of the head that never merges.
create function public.zz_c_write_wait() returns trigger
language plpgsql as $$
begin
  perform pg_catalog.pg_sleep(0.02);
  return null;
end $$;

create trigger zz_c_write_wait_refs after insert or update or delete on public.refs
  for each statement execute function public.zz_c_write_wait();
SQL
      ;;
    sixth)
      # The refs mark function calls, on each call and before anything else it does, a new PL/pgSQL
      # function that waits 20 ms.
      python3 - "$dir/$COUNT_MIGRATION" <<'PYEOF' || fail "patch the sixth control"
import re, sys
p = sys.argv[1]; s = open(p).read()
heads = re.findall(r"create function public\.issue_backlink_mark_refs\(\) returns trigger\nlanguage plpgsql[^\n]* as \$\$\nbegin\n", s)
assert len(heads) == 1, "the refs mark function's head is not in the migration once"
helper = "create function public.zz_c_write_wait_twenty_ms() returns void\nlanguage plpgsql as $$\nbegin\n  perform pg_catalog.pg_sleep(0.02);\nend $$;\n\n"
s = s.replace(heads[0], helper + heads[0] + "  perform public.zz_c_write_wait_twenty_ms();\n")
open(p, "w").write(s)
PYEOF
      ;;
    markwork)
      # Each listed trigger's function does its work twice: each of its inserts into
      # issue_backlink_marks runs a second time.
      python3 - "$dir/$COUNT_MIGRATION" <<'PYEOF' || fail "patch the mark-work control"
import re, sys
p = sys.argv[1]; s = open(p).read()
count = 0
def twice(m):
    global count
    body = m.group(2)
    inserts = re.findall(r"(?:    with moved as \(.*?\)\n)?    insert into public\.issue_backlink_marks .*?;\n", body, re.S)
    new = body
    for ins in inserts:
        new = new.replace(ins, ins + ins, 1)
        count += 1
    return m.group(1) + new + m.group(3)
s = re.sub(r"(create function public\.issue_backlink_mark_[a-z_]+\(\) returns trigger\nlanguage plpgsql(?: set [^\n]*)? as \$\$)(.*?)(\$\$;)", twice, s, flags=re.S)
assert count >= 14, f"the mark-work control doubled {count} inserts, want one per mark function's branch"
open(p, "w").write(s)
print(count)
PYEOF
      ;;
    default | rule | view | when)
      # The eighth control: an object that marks, which the difference must fail by its listing.
      local mark="insert into public.issue_backlink_marks (relation, op, issues, nodes) values ('', 'c-write eighth control', '{}', '[]');"
      {
        echo "-- c-write's eighth control ($1), a scratch worktree of the head that never merges."
        case $1 in
          default)
            printf 'create function public.zz_c_write_marked_default() returns text\nlanguage plpgsql as $$\nbegin\n  %s\n  return %s;\nend $$;\n' "$mark" "'marked'"
            echo "alter table public.document_blocks add column zz_c_write_marked text default public.zz_c_write_marked_default();" ;;
          rule)
            echo "create rule zz_c_write_mark_on_delete as on delete to public.refs do also $mark" ;;
          view)
            printf 'create function public.zz_c_write_marked_view() returns integer\nlanguage plpgsql as $$\nbegin\n  %s\n  return 1;\nend $$;\n' "$mark"
            echo "create view public.zz_c_write_marking_view as select public.zz_c_write_marked_view() as marked;" ;;
          when)
            printf 'create function public.zz_c_write_marked_when() returns boolean\nlanguage plpgsql as $$\nbegin\n  %s\n  return true;\nend $$;\n' "$mark"
            echo "create or replace trigger issue_backlink_mark_refs_delete after delete on public.refs
  referencing old table as old_rows
  for each statement when (public.zz_c_write_marked_when()) execute function public.issue_backlink_mark_refs();" ;;
        esac
      } > "$dir/$CONTROL_MIGRATION"
      ;;
    *) fail "no control $1" ;;
  esac
}

# control_server <name>: the server /work/dispatch-control-<name>, built from the head with the
# control's change, which is then taken back.
control_server() {
  control_change "$1"
  head_diff "control-$1"
  build_server /work/head "/work/dispatch-control-$1"
  head_restore
}

# control_catalog <name> <port>: the eighth control's server migrates an empty database, whose
# difference over the base's listing must fail and name the control's object: CONTROL lines say
# whether it did.
control_catalog() {
  local name=$1 db=cw_catalog_$1
  control_server "$name"
  psql -X -q -h 127.0.0.1 -U postgres -c "create database $db" || fail "create $db"
  q "$db" 'create extension vector' > /dev/null || fail "vector in $db"
  start_server "catalog-$name" "/work/dispatch-control-$name" "$db" "$2"
  stop_server "catalog-$name"
  if catalog_difference "$db" "control-$name"; then
    say "CONTROL eighth-$name the difference lists no failure, so the check cannot see it"
  else
    say "CONTROL eighth-$name fails by the catalog listing, as it must: $(jq -c '[.failures[] | {object, failure, functions}]' "/work/difference-control-$name.json")"
  fi
}

# control_timed <name> <port> <links> <fill|nofill> [VAR=value...]: the control's server, with the
# variables given, over a clone of the base-schema corpus, which it migrates (and with fill, fills),
# track_functions = pl; its difference; then fn_writes at links, and the timed list.
control_timed() {
  local name=$1 port=$2 links=$3 mode=$4 db=cw_$1
  shift 4
  control_server "$name"
  clone corpus "$db"
  q "$db" "alter database $db set track_functions = 'pl'" > /dev/null || fail "track_functions on $db"
  start_server "$name" "/work/dispatch-control-$name" "$db" "$port" "$@"
  if [ "$mode" = fill ]; then settle "$db" fill; else settle "$db"; fi
  catalog_difference "$db" "control-$name" || say "CONTROL $name the difference lists a failure"
  fn_quiet "$db" "control-$name"
  fn_writes "$name" "$port" "$db" "control-$name" $links
  fn_timed "$db" "control-$name" "$name" || true
  stop_server "$name"
  drains after-runs "$db"
}

# control_verdict <name> <links>: the fourth and sixth controls' CONTROL lines over fn_writes' files.
control_verdict() {
  local name=$1 links=$2 total self
  total=$(pf 90 < "/work/fn-$name-$links") self=$(pf 90 < "/work/fn-self-$name-$links")
  case $name in
    fourth)
      local listed
      listed=$(jq -c --slurpfile head /work/difference-head.json \
        '[.triggers[] | select([.relation, .name] as $t | [$head[0].triggers[] | [.relation, .name]] | index([$t]) | not) | {relation, name, function, why}]' \
        /work/difference-control-fourth.json)
      if over15 "$total"; then
        say "CONTROL fourth links=$links marks_ms_p90=$total self_ms_p90=$self bound=15 the difference lists $listed; fails the bound, as it must"
      else
        say "CONTROL fourth links=$links marks_ms_p90=$total self_ms_p90=$self bound=15 the difference lists $listed; PASSES the bound, so the check cannot see it"
      fi ;;
    sixth)
      # Verification v24: the sixth control counts where the total_time sum passes 15 ms while the
      # self_time sum of the listed functions alone (the helper is no listed function) stays under
      # 15 ms; where that sum is not under 15 ms at about 100 links, it is timed at 10 links.
      if over15 "$total" && python3 -c "import sys; sys.exit(0 if float('$self') < 15 else 1)"; then
        say "CONTROL sixth links=$links marks_ms_p90=$total self_ms_p90=$self bound=15 calls=$(jq -c .calls /work/difference-control-sixth.json); fails the bound on total_time while the listed functions' self_time stays under 15 ms, as it must"
      else
        say "CONTROL sixth links=$links marks_ms_p90=$total self_ms_p90=$self bound=15; does not count: it must fail on total_time while self_time stays under 15 ms"
      fi ;;
  esac
}

# markwork_control <port>: the mark-work control, which every c-write Job runs first so it knows
# whether it measures on a slow machine before its timed writes: each listed trigger's function does
# its work twice, and its mark functions' time per 1,000-link version must pass 15 ms at p90. MW keeps
# that p90 for machine_line.
markwork_control() {
  control_timed markwork "$1" 1000 fill
  MW=$(pf 90 < /work/fn-markwork-1000)
  say "CONTROL mark-work version marks_ms_p90=$MW self_ms_p90=$(pf 90 < /work/fn-self-markwork-1000) bound=15 $(over15 "$MW" && echo 'fails the bound, as it must' || echo 'PASSES the bound, so the check cannot see it')"
}

# machine_line <1,000-link mark time p90, or - where the Job times none> <base version p90, or - where
# the Job writes none>: Verification v23's reading of the mark-work control. Its range comes from
# c-write's Jobs at 33a5375a, 4bc612e5 and bc35067a, 19.1 to 21.0 ms with a median of 19.47 ms. Above
# 1.5 times that median, 29.2 ms, the Job measured a slow machine: its readings are recorded and are
# no reading of the bound, and it runs once more in a new Job at the same head; a value within the
# bound there still passes. Within the range, the Job is the reading, and a value over the bound
# fails with no re-run.
machine_line() {
  local machine
  if python3 -c "import sys; sys.exit(0 if $MW > 29.2 else 1)"; then
    case $1 in
      -) machine="slow: its readings are recorded and are no reading of the bound; a value within the bound still passes" ;;
      *) machine="slow: $(over15 "$1" && echo 'the bound is no reading here; run once more in a new Job at the same head, with the same corpus and steps' || echo 'the version bound holds even so, and passes')" ;;
    esac
  else
    machine="within range: this Job is the reading of the bound"
  fi
  say "MACHINE mark-work control p90=$MW range=19.1..21.0 median=19.47 slow_above=29.2 base_version_elapsed_p90=$2 $machine"
}
cat > /work/control-fifth.patch <<'CONTROL_PATCH_EOF'
diff --git a/packages/envoy/internal/dispatch/api/issue_patch.go b/packages/envoy/internal/dispatch/api/issue_patch.go
--- a/packages/envoy/internal/dispatch/api/issue_patch.go
+++ b/packages/envoy/internal/dispatch/api/issue_patch.go
@@ -1007,6 +1007,9 @@
 		if _, err := tx.Exec(ctx, `update issues set `+strings.Join(sets, ", ")+` where key = $1`, args...); err != nil {
 			return issueWriteResult{}, err
 		}
+		if _, err := tx.Exec(ctx, `select public.issue_backlink_mark_issues($1, $2)`, []string{key}, "direct-call control"); err != nil {
+			return issueWriteResult{}, err
+		}
 	}
 	if err := writeReopenedAbove(ctx, tx, above); err != nil {
 		return issueWriteResult{}, err
CONTROL_PATCH_EOF
cat > /work/control-seventh-insert.patch <<'CONTROL_PATCH_EOF'
diff --git a/packages/envoy/internal/dispatch/api/issue_patch.go b/packages/envoy/internal/dispatch/api/issue_patch.go
--- a/packages/envoy/internal/dispatch/api/issue_patch.go
+++ b/packages/envoy/internal/dispatch/api/issue_patch.go
@@ -1007,6 +1007,10 @@
 		if _, err := tx.Exec(ctx, `update issues set `+strings.Join(sets, ", ")+` where key = $1`, args...); err != nil {
 			return issueWriteResult{}, err
 		}
+		if _, err := tx.Exec(ctx, `insert into public.issue_backlink_marks (relation, op, issues, nodes) values ('', $2, $1, '[]')`,
+			[]string{key}, "relation-write control"); err != nil {
+			return issueWriteResult{}, err
+		}
 	}
 	if err := writeReopenedAbove(ctx, tx, above); err != nil {
 		return issueWriteResult{}, err
CONTROL_PATCH_EOF
cat > /work/control-seventh-for-update.patch <<'CONTROL_PATCH_EOF'
diff --git a/packages/envoy/internal/dispatch/api/issue_patch.go b/packages/envoy/internal/dispatch/api/issue_patch.go
--- a/packages/envoy/internal/dispatch/api/issue_patch.go
+++ b/packages/envoy/internal/dispatch/api/issue_patch.go
@@ -1007,6 +1007,9 @@
 		if _, err := tx.Exec(ctx, `update issues set `+strings.Join(sets, ", ")+` where key = $1`, args...); err != nil {
 			return issueWriteResult{}, err
 		}
+		if _, err := tx.Exec(ctx, `select issue_key from public.issue_backlink_count_claims where issue_key = $1 for update`, key); err != nil {
+			return issueWriteResult{}, err
+		}
 	}
 	if err := writeReopenedAbove(ctx, tx, above); err != nil {
 		return issueWriteResult{}, err
CONTROL_PATCH_EOF
cat > /work/control-seventh-cte.patch <<'CONTROL_PATCH_EOF'
diff --git a/packages/envoy/internal/dispatch/api/issue_patch.go b/packages/envoy/internal/dispatch/api/issue_patch.go
--- a/packages/envoy/internal/dispatch/api/issue_patch.go
+++ b/packages/envoy/internal/dispatch/api/issue_patch.go
@@ -1007,6 +1007,10 @@
 		if _, err := tx.Exec(ctx, `update issues set `+strings.Join(sets, ", ")+` where key = $1`, args...); err != nil {
 			return issueWriteResult{}, err
 		}
+		if _, err := tx.Exec(ctx, `with marked as (insert into public.issue_backlink_marks (relation, op, issues, nodes) values ('', $2, $1, '[]') returning id)
+			select count(*) from marked`, []string{key}, "relation-write control"); err != nil {
+			return issueWriteResult{}, err
+		}
 	}
 	if err := writeReopenedAbove(ctx, tx, above); err != nil {
 		return issueWriteResult{}, err
CONTROL_PATCH_EOF
# cwrite.sh (after lib.sh, corpus.sh and marks.sh): c-write, Verification v23. A server of the base
# (with the one test-only route POST /api/v1/_test/node-visibility laid over it, the plan's
# departure 2) and one of the head, each over its own clone of the corpus; four writes timed by the
# access log's elapsed_ms, 3 warm-ups and 20 timed successes each; then, on the head, the held
# claim; then the issue count's mark functions' time per version at 100, 300 and 1,000 links, over
# the catalog difference's functions (marks.sh); then TestNoSaveCallsAWritingFunctionOfTheCount at
# the head; then the eight controls. Lines start CWRITE-.
start_postgres
checkout /work/head "$SOURCE" "${OVERLAY:-}"
checkout /work/base "$BASE"
checkout /work/seed "$SEED_TREE"
# This route is all of the head's code that the base runs, so the base's commit must not hold it.
route="packages/envoy/internal/dispatch/api/route_api_v1_~test_node-visibility+post.go"
at_base=$(git -C /work/base ls-tree --name-only "$BASE" "$route") || fail "read the base's tree"
[ -z "$at_base" ] || fail "the base $BASE holds $route itself"
cp "/work/head/$route" "/work/base/$route" || fail "lay the node-visibility route over the base"
say "BASE-OVERLAY ${route##*/} sha256=$(sha256sum "/work/base/$route" | cut -c1-64) absent_at=$BASE"
build_server /work/base /work/dispatch-base
build_server /work/head /work/dispatch-head
build_templates

post() { # post <port> <ua> <path> <json>: prints the status
  curl -sS --max-time 900 -o /dev/null -w '%{http_code}' -A "$2" -H 'X-Dispatch-User: alice' -H 'Content-Type: application/json' \
    -X POST --data-binary "$4" "http://127.0.0.1:$1$3"
}
doc_content() { # doc_content <n>: 100 paragraphs, each citing the ten large issues: 1,000 links
  local n=$1 i k
  printf '# c-write %s\n\n' "$n"
  for i in $(seq 1 100); do
    printf 'Paragraph %s of run %s cites' "$i" "$n"
    for k in A B C D E F G H I J; do printf ' dispatch://SHAPE%s-1' "$k"; done
    printf '.\n\n'
  done
}

# run_writes <name> <port> <db>: the four writes on one server.
run_writes() {
  local name=$1 port=$2 db=$3 n status
  # The node whose visibility the third write changes: a constraint written under SHAPEA-1 before
  # the warm-up runs, which the issue's count counts by its part_of tuple (Verification v45).
  local constraint
  status=$(curl -sS --max-time 900 -o /work/constraint-$name.json -w '%{http_code}' -A "cw-$name-constraint" -H 'X-Dispatch-User: alice' \
    -H 'Content-Type: application/json' -X POST --data-binary '{"standard":"c-write standard","reference":"c-write reference","visibility":"project"}' \
    "http://127.0.0.1:$port/api/v1/issues/SHAPEA-1/constraints")
  [ "$status" = 201 ] || { cat /work/constraint-$name.json; fail "write the constraint under SHAPEA-1 on $name: status=$status"; }
  constraint=$(jq -er .id /work/constraint-$name.json) || fail "read the constraint's id on $name"
  say "WRITES $name constraint=$constraint graph_node=$(q "$db" "select kind || ' ' || visibility from graph_nodes where kind = 'constraint' and id = '$constraint'") qnull_before=$(qnull "$db" SHAPEA-1)"
  for n in $(seq -2 20); do
    [ "$n" = 1 ] && kept_begin "writes-$name" "$db"
    # 1. a comment that names one large issue
    status=$(post "$port" "cw-$name-comment#$n" /api/v1/issues/SHAPEB-2/comments "{\"body\":\"c-write $n cites dispatch://SHAPEA-1.\"}")
    [ "$status" = 201 ] || say "WRITE $name comment#$n status=$status"
    # 2. a document version with 1,000 links into the ten large issues
    jq -n --arg c "$(doc_content "$n")" '{name: "c-write-links.md", content: $c}' > /work/doc.json
    status=$(post "$port" "cw-$name-version#$n" /api/v1/issues/SHAPEJ-2/artifacts "@/work/doc.json")
    case "$status" in 2??) ;; *) say "WRITE $name version#$n status=$status" ;; esac
    # 3. a change of the visibility of a constraint written under a large issue, which the issue's
    # count counts by its part_of tuple
    local vis=author
    [ $((n % 2)) -eq 0 ] && vis=project
    status=$(post "$port" "cw-$name-visibility#$n" /api/v1/_test/node-visibility "{\"kind\":\"constraint\",\"id\":\"$constraint\",\"visibility\":\"$vis\"}")
    [ "$status" = 204 ] || say "WRITE $name visibility#$n status=$status"
    [ "$status" = 204 ] || [ "$n" != -2 ] || fail "the first visibility write on $name answered $status"
    # 4. two comments on two issues that name one large issue, sent together behind a barrier
    local go=/work/go-$name-$n
    rm -f "$go"
    local pids=()
    for target in SHAPEC-2 SHAPED-2; do
      ( while [ ! -e "$go" ]; do :; done
        post "$port" "cw-$name-pair-$target#$n" "/api/v1/issues/$target/comments" "{\"body\":\"c-write pair $n cites dispatch://SHAPEA-1.\"}" > "/work/pair-$name-$target-$n" ) &
      pids+=($!)
    done
    # The pair's own two, by pid: a bare wait would wait for the server this shell started too.
    sleep 0.2; touch "$go"; wait "${pids[@]}"
    for target in SHAPEC-2 SHAPED-2; do
      status=$(cat "/work/pair-$name-$target-$n"); [ "$status" = 201 ] || say "WRITE $name pair-$target#$n status=$status"
    done
    say "ITER $name $n at $(date -u +%T)"
  done
  kept_end "writes-$name" "$db"
  say "WRITES $name qnull_after=$(qnull "$db" SHAPEA-1)"
}

# summarize <name>: median, p90 and max of the timed runs (n >= 1, 2xx) of each write, and each
# round's elapsed_ms and status, warm-ups included (ROUNDS: n:elapsed_ms:status in round order), so a
# reading of any 20 rounds is exact from the log alone.
summarize() {
  local name=$1 w
  for w in comment version visibility pair-SHAPEC-2 pair-SHAPED-2; do
    elapsed "$name" "cw-$name-$w#" | awk '{ n = $3; sub(/.*#/, "", n); if (n + 0 >= 1 && $2 ~ /^2/) print $1 }' > "/work/t-$name-$w"
    say "RESULT $name $w samples=$(wc -l < "/work/t-$name-$w") p50=$(p 50 < "/work/t-$name-$w") p90=$(p 90 < "/work/t-$name-$w") max=$(p 100 < "/work/t-$name-$w") all=[$(tr '\n' ' ' < "/work/t-$name-$w")]"
    say "ROUNDS $name $w [$(elapsed "$name" "cw-$name-$w#" | awk '{ n = $3; sub(/.*#/, "", n); print n ":" $1 ":" $2 }' | sort -t: -k1,1n | paste -sd' ')]"
  done
  cat "/work/t-$name-pair-SHAPEC-2" "/work/t-$name-pair-SHAPED-2" > "/work/t-$name-pair"
  say "RESULT $name pair samples=$(wc -l < "/work/t-$name-pair") p50=$(p 50 < "/work/t-$name-pair") p90=$(p 90 < "/work/t-$name-pair") max=$(p 100 < "/work/t-$name-pair")"
  # The pair's overlap: each request's interval [end - elapsed, end] from the log line's time.
  grep 'msg="dispatch: request"' "/work/server-$name.log" | grep -E "user_agent=\"?cw-$name-pair-" | python3 -c '
import sys, re, datetime, collections
runs = collections.defaultdict(list)
for line in sys.stdin:
    t = re.search(r"time=(\S+)", line).group(1); e = int(re.search(r"elapsed_ms=(\d+)", line).group(1))
    n = int(re.search(r"#(-?\d+)\"?(?: |$)", line).group(1))
    end = datetime.datetime.fromisoformat(t.replace("Z", "+00:00")).timestamp() * 1000
    runs[n].append((end - e, end))
over = [n for n, iv in runs.items() if n >= 1 and len(iv) == 2 and iv[0][0] < iv[1][1] and iv[1][0] < iv[0][1]]
print(f"overlapping={len(over)} of {len([n for n in runs if n >= 1])}")
' | sed "s/^/$P-OVERLAP $name /"
}

# The third control, the mark-work control, runs first (marks.sh's markwork_control).
markwork_control 8816

clone corpus cw_base
clone corpus_head cw_head
catalog_difference cw_head cw-head || fail "the catalog difference of cw_head lists a failure"
[ "$(jq '[.triggers[] | select(.why != "the base has no such trigger")] | length' /work/difference-cw-head.json)" = 0 ] \
  || fail "cw_base, a clone of the base's corpus, holds a trigger the difference of cw_head lists"
start_server base /work/dispatch-base cw_base 8811
kept_settled base cw_base
run_writes base 8811 cw_base
stop_server base
drains after-runs cw_base
summarize base
start_server head /work/dispatch-head cw_head 8812
kept_settled head cw_head
run_writes head 8812 cw_head

# The held claim: the worker's next count of SHAPEA-1 stands before its commit with SHAPEA-1's count
# rows locked, and two comments that name SHAPEA-1 answer before the hold is released. A second
# connection's NOWAIT on the part '' row fails before the comments go and again just before the
# release, and names the backend and the transaction that hold the row: the same both times, so the
# hold never broke. A count of table locks would not show it: a hold over an unchanged count locks its
# rows with select ... for update, which takes RowShareLock and not an update's RowExclusiveLock. The
# release waits for what the comments do, answer or wait for that backend, and not for a fixed time.
# Their clients outlive it, so the control's answers are timed against it too.
utc_ms() { date -u +%s%3N; }
row_is_locked() { # row_is_locked <name> <db> <when>
  local def
  def=$(q "$2" "select id from issue_backlink_count_definitions order by registered_at desc limit 1")
  psql -X -q -tA -h 127.0.0.1 -U postgres -d "$2" -v ON_ERROR_STOP=1 -v VERBOSITY=verbose > "/work/nowait-$1-$3.txt" 2>&1 <<EOF
begin;
select 'holder=' || coalesce(string_agg(distinct l.pid || '/' || l.transactionid, ','), 'none')
from issue_backlink_counts c join pg_locks l on l.locktype = 'transactionid' and l.transactionid = c.xmax and l.mode = 'ExclusiveLock' and l.granted
where c.issue_key = 'SHAPEA-1' and c.definition_id = '$def' and c.part = '';
select count from issue_backlink_counts where issue_key = 'SHAPEA-1' and definition_id = '$def' and part = '' for update nowait;
rollback;
EOF
  say "HOLD $1 nowait-$3 status=$? $(grep -E '^holder=|ERROR|could not' "/work/nowait-$1-$3.txt" | paste -sd' ')"
}
held() { # held <name> <port> <db>
  local name=$1 port=$2 db=$3 go=/work/go-held-$1 target holder limit sent released ds at code took answered waiting=0 held_pids=()
  say "HOLD $name post status=$(post "$port" "cw-$name-hold" /api/v1/_test/backlink-claim-hold '{"issue":"SHAPEA-1"}')"
  row_is_locked "$name" "$db" before-the-comments
  holder=$(sed -n 's|^holder=\([0-9]*\)/.*|\1|p' "/work/nowait-$name-before-the-comments.txt")
  for target in SHAPEE-2 SHAPEF-2; do
    ( while [ ! -e "$go" ]; do :; done
      out=$(curl -sS -o /dev/null -w '%{http_code} %{time_total}' --max-time 60 -A "cw-$name-held-$target" -H 'X-Dispatch-User: alice' \
        -H 'Content-Type: application/json' -X POST --data-binary "{\"body\":\"held cites dispatch://SHAPEA-1.\"}" \
        "http://127.0.0.1:$port/api/v1/issues/$target/comments")
      echo "$(utc_ms) $out" > "/work/held-$name-$target" ) &
    held_pids+=($!)
  done
  sleep 0.2
  sent=$(utc_ms)
  touch "$go"
  limit=$((SECONDS + 20))
  while [ "$SECONDS" -lt "$limit" ]; do
    [ "$(cat "/work/held-$name-"* 2> /dev/null | wc -l)" = 2 ] && break
    # The second comment can wait behind the first, so a wait counts wherever its chain ends at the holder.
    waiting=$(q "$db" "with recursive waits (pid, blocker) as (
        select a.pid, b from pg_stat_activity a, unnest(pg_blocking_pids(a.pid)) b
        where a.datname = current_database() and a.wait_event_type = 'Lock' and exists (select from pg_locks l
          where l.pid = a.pid and l.relation = 'public.comment_block_refs'::regclass and l.mode = 'RowExclusiveLock' and l.granted)
        union select w.pid, b from waits w, unnest(pg_blocking_pids(w.blocker)) b)
      select count(distinct pid) from waits where blocker = ${holder:-0}")
    [ "$waiting" = 2 ] && break
    sleep 0.05
  done
  row_is_locked "$name" "$db" before-the-release
  # curl writes 000 for a client that got no answer.
  answered=$(cat "/work/held-$name-"* 2> /dev/null | grep -cv ' 000 ')
  released=$(utc_ms)
  ds=$(curl -sS -o /dev/null -w '%{http_code}' -A "cw-$name-release" -H 'X-Dispatch-User: alice' -X DELETE "http://127.0.0.1:$port/api/v1/_test/backlink-claim-hold")
  say "HOLD $name release status=$ds sent_at_ms=$sent released_at_ms=$released answered_before_the_release=$answered of 2 waiting_for_the_holder=$waiting of 2"
  wait "${held_pids[@]}"
  for target in SHAPEE-2 SHAPEF-2; do
    read -r at code took < "/work/held-$name-$target"
    say "HOLD $name comment $target status=$code took_s=$took answered_at_ms=$at after_the_release_ms=$((at - released))"
  done
}
held head 8812 cw_head
stop_server head
drains after-runs cw_head
summarize head
for w in comment visibility pair; do
  b=$(p 90 < "/work/t-base-$w"); h=$(p 90 < "/work/t-head-$w")
  if [ "$b" != - ] && [ "$h" != - ] && [ "$h" -le $((b + 5)) ]; then v=pass; else v=fail; fi
  say "BOUND $w base_p90=$b head_p90=$h verdict=$v"
done
say "VERSION-ELAPSED base_p50=$(p 50 < /work/t-base-version) base_p90=$(p 90 < /work/t-base-version) head_p50=$(p 50 < /work/t-head-version) head_p90=$(p 90 < /work/t-head-version) (recorded beside the mark functions' time; R7 bounds that time, not this one)"

# The mark functions' time per document version write: Postgres's function timer on for the test
# database (track_functions = pl), and the total time of the catalog difference's functions,
# read before and after each write (marks.sh, fn_writes). cw_fn is a clone of corpus_head, so the
# difference's oids there are corpus_head's.
clone corpus_head cw_fn
q cw_fn "alter database cw_fn set track_functions = 'pl'" > /dev/null || fail "track_functions on cw_fn"
start_server fn /work/dispatch-head cw_fn 8815
settle cw_fn fill
kept_settled fn cw_fn
fn_quiet cw_fn head
fn_writes fn 8815 cw_fn head 100 300 1000
fn_timed cw_fn head fn || fail "the timed list is not the catalog difference"
stop_server fn
drains after-runs cw_fn
fn1000=$(pf 90 < /work/fn-fn-1000)
say "BOUND version marks_ms_p90=$fn1000 self_ms_p90=$(pf 90 < /work/fn-self-fn-1000) bound=15 verdict=$(over15 "$fn1000" && echo fail || echo pass)"

# No save calls a writing function of the count, nor writes or locks a relation the head adds
# (decision P3), at the head; the fifth control and the seventh's two, with the seventh's INSERT as
# a writing CTE beside them, each a worktree of the head that must fail it on its own statement.
DIRECT_CALL='^TestNoSaveCallsAWritingFunctionOfTheCount$'
run_go direct-call /work/head "$DIRECT_CALL" ./internal/dispatch/api/
say "DIRECT-CALL head status=$?"
direct_control() { # direct_control <name> <the failing statement's text>
  git -C /work/head apply --whitespace=nowarn "/work/control-$1.patch" || fail "apply the control $1"
  head_diff "ctl-$1"
  run_go "direct-call-$1" /work/head "$DIRECT_CALL" ./internal/dispatch/api/
  local status=$?
  head_restore
  if [ "$status" -ne 0 ] && grep -qF -- "$2" "/work/direct-call-$1.log"; then
    say "CONTROL $1 fails TestNoSaveCallsAWritingFunctionOfTheCount on its own statement, as it must: $(grep -F -- "$2" "/work/direct-call-$1.log" | head -1 | sed 's/^ *//')"
  else
    say "CONTROL $1 status=$status, and no failing line names '$2', so the check cannot see it"
  fi
}

# The controls. The first two, each on a fresh clone of the filled head template with one trigger
# added: a recount inside the comment write, and a mark that updates the count row.
oracle=$(sed -e "s/\$2/$KINDS/g" -e 's/\$3/null::jsonb/g' -e "s/\$1/k/g" "$ORACLE")
clone corpus_head cw_recount
psql -X -q -h 127.0.0.1 -U postgres -d cw_recount -v ON_ERROR_STOP=1 > /work/recount.log 2>&1 <<EOF || fail "recount control trigger"
create function public.zz_recount_in_write() returns trigger language plpgsql as \$f\$
declare k text; n bigint;
begin
  for k in select distinct r.to_id from new_rows r where r.to_kind = 'issue' loop
    select count(*) into n from (${oracle}) c;
  end loop;
  return null;
end \$f\$;
create trigger zz_recount_in_write after insert on public.comment_block_refs referencing new table as new_rows
  for each statement execute function public.zz_recount_in_write();
EOF
start_server recount /work/dispatch-head cw_recount 8813
kept_settled recount cw_recount
for n in $(seq -2 20); do
  status=$(post 8813 "cw-recount-comment#$n" /api/v1/issues/SHAPEB-2/comments "{\"body\":\"control $n cites dispatch://SHAPEA-1.\"}")
  [ "$status" = 201 ] || say "WRITE recount comment#$n status=$status"
done
stop_server recount
drains after-runs cw_recount
elapsed recount "cw-recount-comment#" | awk '{ n = $3; sub(/.*#/, "", n); if (n + 0 >= 1 && $2 ~ /^2/) print $1 }' > /work/t-recount
say "ROUNDS recount comment [$(elapsed recount "cw-recount-comment#" | awk '{ n = $3; sub(/.*#/, "", n); print n ":" $1 ":" $2 }' | sort -t: -k1,1n | paste -sd' ')]"
b=$(p 90 < /work/t-base-comment); h=$(p 90 < /work/t-recount)
say "CONTROL recount-in-write comment p90=$h base_p90=$b bound=$((b + 5)) $([ "$h" -gt $((b + 5)) ] && echo 'fails the bound, as it must' || echo 'PASSES the bound, so the check cannot see it')"

clone corpus_head cw_rowmark
psql -X -q -h 127.0.0.1 -U postgres -d cw_rowmark -v ON_ERROR_STOP=1 > /work/rowmark.log 2>&1 <<'EOF' || fail "row-mark control trigger"
create function public.zz_mark_updates_the_count_row() returns trigger language plpgsql as $f$
begin
  update public.issue_backlink_counts c set count = c.count
  where c.part = '' and c.issue_key in (select r.to_id from new_rows r where r.to_kind = 'issue');
  return null;
end $f$;
create trigger zz_mark_updates_the_count_row after insert on public.comment_block_refs referencing new table as new_rows
  for each statement execute function public.zz_mark_updates_the_count_row();
EOF
start_server rowmark /work/dispatch-head cw_rowmark 8814
kept_settled rowmark cw_rowmark
held rowmark 8814 cw_rowmark
stop_server rowmark
drains after-runs cw_rowmark

machine_line "$fn1000" "$(p 90 < /work/t-base-version)"

# The fourth: a trigger outside the record's list on refs, waiting 20 ms on each call.
control_timed fourth 8817 1000 fill
control_verdict fourth 1000
# The fifth: the status move calls issue_backlink_mark_issues(keys, reason) directly.
direct_control fifth 'issue_backlink_mark_issues(text[],text), which the head adds or changes and which can write'
# The sixth: the refs mark function calls a new function that waits 20 ms on each call.
control_timed sixth 8818 1000 fill
control_verdict sixth 1000
# The seventh: the status move inserts into the count's marks, and reads its claims FOR UPDATE.
direct_control seventh-insert 'it writes public.issue_backlink_marks, which the head adds (insert)'
direct_control seventh-for-update 'it locks rows of public.issue_backlink_count_claims, which the head adds'
direct_control seventh-cte 'it writes public.issue_backlink_marks, which the head adds (insert, in CTE'
# The eighth, in four worktrees: each must fail by the catalog listing alone.
port=8820
for control in default rule view when; do
  port=$((port + 1))
  control_catalog "$control" "$port"
done
say DONE
