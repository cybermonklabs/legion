# clag-body.sh runs at EXPECT_HEAD with the base checkout at RT_SECOND_ROOT.
# The payload defines the declared browser runtime provider, samples.py and each control's commit and patch.
#   1. starts a PostgreSQL 18 of its own (pg_textsearch and pg_stat_statements preloaded) under the
#      work directory, which cold.sh can stop, drop from the page cache and start again;
#   2. builds the base's and the head's servers, seeds the corpus of production's sizes (ten copies of
#      INFRA-481's shape, SHAPEA..SHAPEJ) at the base's schema with SEED_TREE's seeder, settles it with
#      the base's server, clones it, and lets the head's server migrate, fill and settle the clone
#      (corpus_head);
#   3. builds the head's web app, and runs each case of e2e/backlink-count.multiprocess.e2e.ts alone,
#      in an invocation of its own over a fresh clone of corpus_head, on two processes of the head with
#      the worker on A alone (B runs DISPATCH_TEST_BACKLINK_WORKER=0) and the pages on B, with
#      samples.py beside it;
#   4. runs each control: the head's tree with the control commit's change applied (checked equal to
#      that commit's tree), its server built, and the case the control must fail.
# Every line a reader acts on starts with CLAG-.
set -uo pipefail
P=CLAG
say() { echo "$P-$*"; }
fail() {
  echo "$P-FAILED $*"
  exit 1
}
root=$PWD
base=${RT_SECOND_ROOT:?the base checkout (--second-ref)}
W=$(mktemp -d "${TMPDIR:-/tmp}/clag.XXXXXX")
unset PGHOST PGPORT PGUSER PGDATABASE PGPASSWORD PGHOSTADDR PGSERVICE

say "JOB pod=${PROOF_POD_NAME:-?} node=${PROOF_NODE_NAME:-?} job=${PROOF_JOB_NAME:-?} nproc=$(nproc) cpu.max=$(cat /sys/fs/cgroup/cpu.max 2> /dev/null) memory.max=$(cat /sys/fs/cgroup/memory.max 2> /dev/null) cpu='$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//')' kernel=$(uname -r)"
[ "$(git -C "$root" rev-parse HEAD)" = "$EXPECT_HEAD" ] || fail "the checkout is $(git -C "$root" rev-parse HEAD), not HEAD $EXPECT_HEAD"
[ "$(git -C "$base" rev-parse HEAD)" = "$EXPECT_BASE" ] || fail "the second checkout is $(git -C "$base" rev-parse HEAD), not BASE $EXPECT_BASE"
say "HEAD $EXPECT_HEAD BASE $EXPECT_BASE"
say "FILL-PASSES $(grep -E '^\s*backlinkCountPassesShipped\s*=' "$root/packages/envoy/cmd/dispatch/settings_backlink_count.go" | tr -s ' \t' ' ')"
frozen_browser_runtime "$root" "$W/runtime" || fail "declared browser runtime"

# ---- PostgreSQL ------------------------------------------------------------------------------------
PGPORT_OWN=5440
export COLD_PGDATA=$W/pg COLD_PGLOG=$W/pg.log
"$PGBIN/initdb" -D "$COLD_PGDATA" -U postgres --auth=trust -E UTF8 --locale-provider=icu --icu-locale=en-US --locale=C.UTF-8 --no-sync > "$W/initdb.log" 2>&1 || {
  cat "$W/initdb.log"
  fail initdb
}
export PG_START_OPTS="-p $PGPORT_OWN -k $W -c listen_addresses=127.0.0.1 -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_connections=1071 -c max_prepared_transactions=10 -c shared_preload_libraries=pg_textsearch,pg_stat_statements -c pg_textsearch.compress_segments=off -c dynamic_shared_memory_type=mmap"
# What the server logs beside each case. deadlock_timeout keeps its default: a shorter one would log
# shorter lock waits, but also cancel an autovacuum that blocks a statement sooner than production does.
# samples.py records who blocks whom.
PG_START_OPTS+=" -c log_timezone=UTC -c log_line_prefix='%m [%p] %d %a ' -c log_min_duration_statement=50 -c log_parameter_max_length=256"
PG_START_OPTS+=" -c log_lock_waits=on -c log_temp_files=0 -c log_checkpoints=on -c log_autovacuum_min_duration=0 -c track_io_timing=on"
"$PGBIN/pg_ctl" -D "$COLD_PGDATA" -l "$COLD_PGLOG" -w -t 120 -o "$PG_START_OPTS" start > /dev/null || {
  cat "$COLD_PGLOG"
  fail postgres
}
PGURL() { echo "postgres://postgres@127.0.0.1:$PGPORT_OWN/$1?sslmode=disable"; }
q() { psql -X -q -tA -h 127.0.0.1 -p "$PGPORT_OWN" -U postgres -d "$1" -c "$2"; }
say "POSTGRES $(q postgres 'select version()') preload=$(q postgres 'show shared_preload_libraries') bin=$PGBIN"
say "TOOLS $(go version) bun $(bun --version) node $(node --version)"

# ---- servers ---------------------------------------------------------------------------------------
started=$SECONDS
(cd "$base/packages/envoy" && go build -o "$W/dispatch-base" ./cmd/dispatch) > "$W/build-base.log" 2>&1 || {
  tail -n 40 "$W/build-base.log"
  fail "build the base's server"
}
(cd "$root/packages/envoy" && go build -o ./dispatch-e2e ./cmd/dispatch) > "$W/build-head.log" 2>&1 || {
  tail -n 40 "$W/build-head.log"
  fail "build the head's server"
}
HEAD_BIN=$root/packages/envoy/dispatch-e2e
say "BUILT seconds=$((SECONDS - started)) base=$W/dispatch-base sha256=$(sha256sum "$W/dispatch-base" | cut -c1-64) head=packages/envoy/dispatch-e2e sha256=$(sha256sum "$HEAD_BIN" | cut -c1-64)"

# ---- the corpus (INFRA-7290's count-jobs corpus.sh, on this Job's paths) ------------------------------
PROJECTS=SHAPEA,SHAPEB,SHAPEC,SHAPED,SHAPEE,SHAPEF,SHAPEG,SHAPEH,SHAPEI,SHAPEJ
BASE_NEWEST=$(ls "$base/packages/envoy/internal/dispatch/store/migrations" | sed -n 's/^\([0-9]\{14\}\)_.*\.up\.sql$/\1/p' | sort | tail -n 1)
# SEED_TREE (make-clag.sh's preamble): the tree whose seed-issue-shape writes the corpus, a full
# commit id the params pin (their comment says why that tree). Its seeder and the refs code it calls
# must write the corpus at the base's schema. The seeder migrates through SEED_THROUGH and applies
# only the seed tree's own migrations at or below it.
: "${SEED_TREE:?SEED_TREE names the tree whose seeder writes the corpus}"
SEED_THROUGH=$BASE_NEWEST
say "BASE_NEWEST $BASE_NEWEST"
# SHAPE_ARMS and SHAPE_QNULL: each of SHAPEA-1..SHAPEJ-1's arms and the base statement's Q(NULL) in
# the corpus the earlier records read (infra-7290-m9-cwrite-246tz, infra-7290-m9-cwrite-fn-p2xwr,
# infra-7290-m9-clag-zxvgb). baseline holds the seeded corpus to both, so another corpus stops the
# run before any case runs.
SHAPE_ARMS="124|1358|65|1|1|4680|3021|2454|1699|106|69"
SHAPE_QNULL=5085
KINDS="'{artifact,ask,ask_block,block,comment,comment_block,component,constraint,interaction,issue,lens,lens_block,lens_kind,message,message_block,page,person,result,risk,role,session}'::text[]"
ORACLE=$root/packages/envoy/internal/dispatch/refs/refstest/base-5b70d2ad-backlink-count/issue-one.sql

qnull() {
  local sql n
  sql=$(sed -e "s/\$1/'$2'/g" -e "s/\$2/$KINDS/g" -e 's/\$3/null/g' "$ORACLE")
  n=$(q "$1" "$sql" | cut -d'|' -f2)
  echo "${n:-0}"
}

start_server() {
  local name=$1 binary=$2 db=$3 port=$4
  shift 4
  mkdir -p "$W/home-$name" "$W/web" "$W/tmp"
  [ -f "$W/web/index.html" ] || echo '<!doctype html><title>corpus</title>' > "$W/web/index.html"
  env -i PATH="$PATH" HOME="$W/home-$name" TMPDIR="$W/tmp" \
    DATABASE_URL="$(PGURL "$db")" DISPATCH_AGENT_TOKEN="corpus-$name" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$port" DISPATCH_SERVER_URL="http://127.0.0.1:$port" \
    DISPATCH_WEB_DIST="$W/web" DISPATCH_NATS_DISABLED=1 DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_EMBEDDER_OFF=1 \
    ENVOY_URL=http://127.0.0.1:9 "$@" "$binary" > "$W/server-$name.log" 2>&1 &
  eval "SERVER_${name//-/_}=$!"
  local pid=$! since=$SECONDS
  while [ $((SECONDS - since)) -lt 1200 ]; do
    curl -fsS -o /dev/null "http://127.0.0.1:$port/healthz" 2> /dev/null && {
      say "SERVER $name up port=$port db=$db after=$((SECONDS - since))s"
      return 0
    }
    kill -0 "$pid" 2> /dev/null || break
    sleep 0.05
  done
  tail -n 60 "$W/server-$name.log"
  fail "server $name"
}

stop_server() {
  local pid
  eval "pid=\${SERVER_${1//-/_}:-}"
  [ -n "$pid" ] || return 0
  kill "$pid" 2> /dev/null
  wait "$pid" 2> /dev/null
  say "SERVER $1 stopped"
}

window_owed() {
  case $1 in
    documents) echo "(select count(*) from public.document_block_versions v left join lateral (select 1 from public.document_blocks b where b.artifact_id = v.artifact_id limit 1) held (block) on true where v.windows_owed_at is not null and (v.version is not null or held.block is not null))" ;;
    *)
      local i=${1%s}
      echo "(select count(*) from public.${i}_block_state s left join lateral (select 1 from public.${i}_blocks b where b.${i}_id = s.${i}_id and b.position is not null limit 1) held (block) on true where s.windows_owed_at is not null and (s.body_sha256 is not null or held.block is not null))"
      ;;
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
# them and nothing waits on them: rows a case adds to them are the head's own write cost.
DRAIN_TABLES=(refs_one_source_owed refs_one_source_seed_owed delivery_owed_envelopes merge_window_base_moves_owed)
declare -A DRAIN_UNWAITED=(
  [delivery_owed_envelopes]="not waited on: its drain, the delivery reconcile, idles without a GitHub App key, which start_server does not give, and its one writer is the NATS intake, which every server here runs without (internal/dispatch/delivery/reconcile.go:179-190, owed_deliveries.go:42-101; packages/dispatch/e2e/run-server.sh:299-304)"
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

# The head's count work (e2e/corpus-test.ts's COUNT_WORK_SQL at the head) and the corpus issues that
# hold no stored count of the newest definition: 0 once every corpus issue's count is stored and the
# worker is quiet.
count_owed() {
  q "$1" "select 'work=' || ((select count(*) from public.issue_backlink_marks)
      + (select count(*) from public.issue_backlink_mark_queue q where q.definition_id = (
          select d.id from public.issue_backlink_count_definitions d order by d.registered_at desc limit 1))
      + (select count(*) from public.issue_backlink_issue_marks)
      + (select count(*) from (select * from public.issue_backlink_count_definitions order by registered_at desc limit 1) d
          where d.fill_ended_at is null
            or d.last_sweep_started_at > coalesce(d.last_sweep_ended_at, '-infinity'::timestamptz)))
    || ' unstored=' || (select count(*) from issues i where i.key ~ '^SHAPE[A-J]-1\$' and not exists (
        select 1 from public.issue_backlink_counts c where c.issue_key = i.key and c.part = '' and c.definition_id = (
          select d.id from public.issue_backlink_count_definitions d order by d.registered_at desc limit 1)))"
}

settle() {
  local db=$1 calm=0 since=$SECONDS now last=0 unversioned
  drains settle-start "$db"
  owed_unversioned "$db" start
  unversioned=$OWED_UNVERSIONED
  for _ in $(seq 1 2400); do
    now=$(owed "$db") || fail "read what $db is owed"
    local counted=ok
    if [ "${2:-}" = counts ]; then
      counted=$(count_owed "$db") || fail "read the count work of $db"
      now="$now $counted"
      [ "$counted" = "work=0 unstored=0" ] && counted=ok
    fi
    if owed_zero "${now%% work=*}" && [ "$counted" = ok ]; then calm=$((calm + 1)); else calm=0; fi
    [ "$calm" -ge 3 ] && {
      owed_unversioned "$db" end "$unversioned"
      drains settle-end "$db"
      say "SETTLED $db seconds=$((SECONDS - since)) $now"
      return 0
    }
    [ $((SECONDS - last)) -lt 60 ] || {
      say "SETTLE $db seconds=$((SECONDS - since)) $now"
      last=$SECONDS
    }
    sleep 5
  done
  owed_unversioned "$db" end "$unversioned"
  fail "settle $db ($(owed "$db"))"
}

# baseline <db> [qnull]: each copy's rows by arm and Q(NULL), in one REPEATABLE READ snapshot, as
# lines BASELINE <db> <key> arms=<arms> qnull=<n>. It fails unless all ten of SHAPEA-1..SHAPEJ-1
# read SHAPE_ARMS and, where qnull is given, that Q(NULL).
baseline() {
  local db=$1 want_q=${2:-} bad=0 seen=0 row key arms n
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
  while IFS= read -r row; do
    [ -n "$row" ] || continue
    key=${row%%|*} arms=${row#*|}
    n=$(qnull "$db" "$key")
    seen=$((seen + 1))
    say "BASELINE $db $key arms=$arms qnull=$n"
    [ "$arms" = "$SHAPE_ARMS" ] || {
      bad=1
      say "BASELINE $db $key differs from the shape's $SHAPE_ARMS"
    }
    [ -z "$want_q" ] || [ "$n" = "$want_q" ] || {
      bad=1
      say "BASELINE $db $key reads qnull=$n, not $want_q"
    }
  done < <(psql -X -q -tA -h 127.0.0.1 -p "$PGPORT_OWN" -U postgres -d "$db" << EOF
begin isolation level repeatable read read only;
$sql;
commit;
EOF
  )
  [ "$seen" = 10 ] || {
    bad=1
    say "BASELINE $db holds $seen of the ten copies SHAPEA-1..SHAPEJ-1"
  }
  [ "$bad" = 0 ] || fail "baseline $db"
}

clone() {
  for _ in $(seq 1 60); do
    [ "$(q postgres "select count(*) from pg_stat_activity where datname = '$1'")" = 0 ] && break
    sleep 1
  done
  psql -X -q -h 127.0.0.1 -p "$PGPORT_OWN" -U postgres -c "create database $2 template $1" || fail "clone $1 -> $2"
}

cat > "$W/shape.json" << 'SHAPE'
{
  "source": "INFRA-481 on production, 2026-11-30: c-cause's record (dispatch://INFRA-6683/comment/e3de6a6c-3990-4ad3-82d2-3643b930f561) for 124 documents and files, 1,358 versions with 778 on one, 65 children, 1 open ask, and the count's arms (3,021 current block tuples of 4,680 tuples, 2,454 held mentions, 1,699 comment block links, 106 message block links, 69 ask block links); the read-only login of the same morning for the split of sources by kind",
  "docs": 86,
  "files": 37,
  "images": 1,
  "versions": 1358,
  "largest_versions": [778, 180, 133, 57, 23],
  "version_bytes": 155397,
  "children": 65,
  "blocked_issues": 1,
  "open_asks": 1,
  "citing_documents": 970,
  "block_relations": 3863,
  "current_relations": 3021,
  "tuple_rows": 4680,
  "document_mentions": 953,
  "comments": {"items": 1353, "links": 1699},
  "messages": {"items": 96, "links": 106},
  "asks": {"items": 52, "links": 69}
}
SHAPE

started=$SECONDS
psql -X -q -h 127.0.0.1 -p "$PGPORT_OWN" -U postgres -c "create database corpus" || fail "createdb corpus"
q corpus 'create extension vector' > /dev/null || fail "vector in corpus"
start_server migrate-base "$W/dispatch-base" corpus 8800
stop_server migrate-base
migrated=$(q corpus 'select max(version) from schema_migrations')
[ "$migrated" = "$BASE_NEWEST" ] || fail "the base's server migrated corpus through $migrated, not BASE_NEWEST $BASE_NEWEST"
git init -q "$W/seed" && git -C "$W/seed" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$SEED_TREE" &&
  git -C "$W/seed" checkout -q FETCH_HEAD || fail "check out the seed tree $SEED_TREE"
[ "$(git -C "$W/seed" rev-parse HEAD)" = "$SEED_TREE" ] || fail "the seed tree holds $(git -C "$W/seed" rev-parse HEAD), not SEED_TREE $SEED_TREE"
seed_is="the head"
[ "$SEED_TREE" = "$EXPECT_HEAD" ] || seed_is="not the head $EXPECT_HEAD: the params' SEED_TREE comment says why"
say "SEED-TREE $SEED_TREE ($seed_is)"
(cd "$W/seed/packages/envoy" && ISSUE_SHAPE_DATABASE_URL="$(PGURL corpus)" ISSUE_SHAPE_FILE="$W/shape.json" \
  ISSUE_SHAPE_PROJECTS=$PROJECTS ISSUE_SHAPE_MIGRATE_THROUGH=$SEED_THROUGH \
  go test ./internal/dispatch/cmd/seed-issue-shape -run '^TestSeedIssueShape$' -count=1 -v -timeout 0) \
  > "$W/seed.log" 2>&1 || {
  tail -n 60 "$W/seed.log"
  fail "seed corpus"
}
schema=$(q corpus 'select max(version) from schema_migrations')
say "SEEDED corpus seconds=$((SECONDS - started)) schema=$schema mark_triggers=$(q corpus "select count(*) from pg_trigger where tgname like '%backlink_mark%'")"
[ "$schema" = "$BASE_NEWEST" ] || fail "the seed left schema $schema, not the base's $BASE_NEWEST"
# kept_settled <server> <db> [bound]: kept_settle (kept-settle.sh, ahead of this script in the Job) on
# db; an ask kept count (cybermonklabs/legion#10660) unsettled at the bound (KEPT_SETTLE_SECONDS,
# 1800 s, where none is given) fails the run. corpus and corpus_head wait before their server stops,
# so every case's clone starts settled; each case reads its clone again before Playwright starts,
# so its record gives the counts at the first request.
kept_settled() {
  kept_settle "$1" "${3:-${KEPT_SETTLE_SECONDS:-1800}}" -h 127.0.0.1 -p "$PGPORT_OWN" -U postgres -d "$2" ||
    fail "the ask kept count of $2 did not settle on $1"
}
start_server settle-base "$W/dispatch-base" corpus 8801
settle corpus
kept_settled settle-base corpus
stop_server settle-base
baseline corpus "$SHAPE_QNULL"
clone corpus corpus_head
start_server settle-head "$HEAD_BIN" corpus_head 8802
settle corpus_head counts
kept_settled settle-head corpus_head
stop_server settle-head
say "FILL $(q corpus_head "select 'definition=' || id || ' fill_started_at=' || fill_started_at || ' fill_ended_at=' || fill_ended_at from issue_backlink_count_definitions order by registered_at desc limit 1") mark_triggers=$(q corpus_head "select count(*) from pg_trigger where tgname like 'issue_backlink_mark%'")"
grep -E 'msg="dispatch: backlink count (fill|definition registered)' "$W/server-settle-head.log" | cut -c1-400 | sed "s/^/$P-SETTLE-HEAD-LOG /"
baseline corpus_head
q corpus_head "select c.issue_key || ' stored=' || c.count from issue_backlink_counts c
  where c.issue_key ~ '^SHAPE[A-J]-1\$' and c.part = '' and c.definition_id = (
    select d.id from issue_backlink_count_definitions d order by d.registered_at desc limit 1)
  order by c.issue_key" | sed "s/^/$P-STORED /"

# ---- the web app -----------------------------------------------------------------------------------
started=$SECONDS
bun install --frozen-lockfile > "$W/bun-install.log" 2>&1 || {
  tail -n 40 "$W/bun-install.log"
  fail "bun install"
}
(cd packages/dispatch && bun run build:contracts && bun run build:web) > "$W/web.log" 2>&1 || {
  tail -n 40 "$W/web.log"
  fail "web"
}
say "WEB built seconds=$((SECONDS - started))"

# ---- cold.sh (INFRA-6776's section 8, count-jobs/cold.sh, on this Job's Postgres) --------------------
cat > "$W/cold.sh" << 'COLD'
#!/usr/bin/env bash
set -u
pgdata=${COLD_PGDATA:?}
pglog=${COLD_PGLOG:?}
die() { echo "cold.sh: $*" >&2; exit 1; }
[ -n "${DATABASE_URL:-}" ] || die "no DATABASE_URL"
[ -n "${PGBIN:-}" ] && [ -n "${PG_START_OPTS:-}" ] || die "no PGBIN or PG_START_OPTS"
[ -n "${DISPATCH_E2E_PORT_A:-}" ] && [ -n "${DISPATCH_E2E_PORT_B:-}" ] || die "no DISPATCH_E2E_PORT_A or DISPATCH_E2E_PORT_B"
q() { psql -X -q -tA -F ' ' "$DATABASE_URL" -c "$1"; }
oid=$(q 'select oid from pg_database where datname = current_database()') || die "read the clone's oid"
dir=$pgdata/base/$oid
[ -d "$dir" ] || die "no directory $dir"
resident() {
  python3 - "$dir" <<'PY'
import ctypes, mmap, os, sys

libc = ctypes.CDLL("libc.so.6", use_errno=True)
libc.mmap.restype = ctypes.c_void_p
libc.mmap.argtypes = [ctypes.c_void_p, ctypes.c_size_t, ctypes.c_int, ctypes.c_int, ctypes.c_int, ctypes.c_long]
libc.mincore.argtypes = [ctypes.c_void_p, ctypes.c_size_t, ctypes.c_void_p]
libc.munmap.argtypes = [ctypes.c_void_p, ctypes.c_size_t]
page = mmap.PAGESIZE
total = 0
for root, _, names in os.walk(sys.argv[1]):
    for name in names:
        path = os.path.join(root, name)
        size = os.path.getsize(path)
        if size == 0:
            continue
        fd = os.open(path, os.O_RDONLY)
        try:
            addr = libc.mmap(None, size, mmap.PROT_READ, mmap.MAP_SHARED, fd, 0)
            if addr in (None, ctypes.c_void_p(-1).value):
                raise OSError(ctypes.get_errno(), f"mmap {path}")
            pages = (size + page - 1) // page
            vec = (ctypes.c_ubyte * pages)()
            if libc.mincore(addr, size, vec) != 0:
                raise OSError(ctypes.get_errno(), f"mincore {path}")
            total += sum(b & 1 for b in vec)
            libc.munmap(addr, size)
        finally:
            os.close(fd)
print(total)
PY
}
mark=$(date +%s%3N)
steps=
step() {
  local now
  now=$(date +%s%3N)
  steps+=",\"$1_ms\":$((now - mark))"
  mark=$now
}
q checkpoint > /dev/null || die checkpoint
step checkpoint
"$PGBIN/pg_ctl" -D "$pgdata" -m fast -w -t 120 stop > /dev/null || die "stop Postgres"
step stop
before=$(resident) || die "read the resident pages before the drop"
step count_before
python3 - "$pgdata" <<'PY' || die "drop the data directory's pages"
import os, sys

for root, _, names in os.walk(sys.argv[1]):
    for name in names:
        fd = os.open(os.path.join(root, name), os.O_RDONLY)
        try:
            os.fsync(fd)
            os.posix_fadvise(fd, 0, 0, os.POSIX_FADV_DONTNEED)
        finally:
            os.close(fd)
PY
step drop
after=$(resident) || die "read the resident pages after the drop"
files=$(find "$dir" -type f | wc -l)
step count_after
if [ "$after" != 0 ]; then
  "$PGBIN/pg_ctl" -D "$pgdata" -l "$pglog" -w -t 120 -o "$PG_START_OPTS" start > /dev/null
  die "$after of the clone's pages stay resident after the drop (before it: $before), so the run would not be cold"
fi
"$PGBIN/pg_ctl" -D "$pgdata" -l "$pglog" -w -t 120 -o "$PG_START_OPTS" start > /dev/null || die "start Postgres"
step start
while :; do
  a=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$DISPATCH_E2E_PORT_A/healthz")
  b=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$DISPATCH_E2E_PORT_B/healthz")
  read -r listeners relays <<< "$(q "select count(*) filter (where application_name like 'dispatch-listener %'),
      count(*) filter (where application_name like 'dispatch-backlink-relay %')
    from pg_stat_activity where datname = current_database()" 2> /dev/null)"
  [ "$a" != 200 ] || [ "$b" != 200 ] || [ "${listeners:-0}" -lt 2 ] || [ "${relays:-0}" -lt 1 ] || break
  [ $(($(date +%s%3N) - mark)) -lt 120000 ] ||
    die "after 120 s: healthz A=$a B=$b, shared listeners ${listeners:-0} of 2, relays ${relays:-0} of 1; the steps before: ${steps#,}"
  sleep 0.1
done
step listening_again
printf '{"database_files":%s,"resident_pages_before":%s,"resident_pages_after":%s%s}\n' "$files" "$before" "$after" "$steps"
COLD
chmod +x "$W/cold.sh"

# ---- the cases -------------------------------------------------------------------------------------
SPEC=e2e/backlink-count.multiprocess.e2e.ts
rx() { python3 -c 'import re, sys; print(re.escape(sys.argv[1]))' "$1"; }
summary=$W/groups.txt
: > "$summary"
printf '%s' "$CLAG_SAMPLES" | base64 -d > "$W/samples.py" || fail "unpack samples.py"
q postgres 'create database clag_samples' || fail "createdb clag_samples"

# group <label> <title>: one invocation over a fresh clone of corpus_head running the one case whose
# title is <title>; prints its pass or fail lines, each c-lag record line and, on a failure, its
# errors and its page snapshot. Each case's server logs and Playwright output are copied under
# /work/out/<db>/ (the run's --artifacts directory, which the pod stores in the bucket at its end;
# the runner's environment reset does not hand the command RT_ARTIFACTS), with samples.py's files, the
# case's part of PostgreSQL's log and its statements' times and blocks. With CLAG_ONLY set, a case
# whose label that regex does not match is skipped. With CLAG_DIAG=1, it also prints, for the
# case's issue, the page's own reads and live frames (the diagnostic tap of corpus-test.ts), every
# access line of the issue's routes and its host's on A and B, A's stored lines, B's notice and
# subscription lines and the two issues' events.
group() {
  local label=$1 title=$2 db logs since=$SECONDS status=0 counts started_at issue host sampler pg_from
  if [ -n "${CLAG_ONLY:-}" ] && ! [[ $label =~ $CLAG_ONLY ]]; then return 0; fi
  db="g_$(printf '%s' "$label" | sha256sum | cut -c1-12)"
  logs=$W/logs/$db
  mkdir -p "$logs"
  clone corpus_head "$db"
  kept_settled "group-$label" "$db" 600
  # The kept count worker's work while the case runs, on both processes (kept-stats.sh, ahead of
  # this script): the case's timed runs are inside the spec, so the case is the window.
  kept_begin "$db" "$db"
  pg_from=$(($(wc -c < "$COLD_PGLOG") + 1))
  CLAG_SAMPLES_DSN=$(PGURL clag_samples) python3 "$W/samples.py" record "$logs" "$db" > "$logs/samples.log" 2>&1 &
  sampler=$!
  for _ in $(seq 1 600); do
    [ ! -e "$logs/ready" ] && kill -0 "$sampler" 2> /dev/null || break
    sleep 0.05
  done
  [ -e "$logs/ready" ] || fail "samples.py took no first sample of $db: $(tail -n 1 "$logs/samples.log")"
  started_at=$(date -u +%FT%T.%3NZ)
  (cd packages/dispatch && frozen_browser_run env DISPATCH_E2E_CORPUS=1 DATABASE_URL="$(PGURL "$db")" DISPATCH_E2E_PROCESSES=2 \
    DISPATCH_E2E_LOG_DIR="$logs" DISPATCH_E2E_B_ENV=DISPATCH_TEST_BACKLINK_WORKER=0 \
    DISPATCH_E2E_COLD_SCRIPT="$W/cold.sh" CI=1 \
    bunx playwright test --config e2e/playwright.config.ts "$SPEC" --project=chromium \
    --grep "$(rx "$title")" --workers=1 --retries=0 --reporter=line --output "$logs/results") > "$logs/pw.log" 2>&1 || status=$?
  kill "$sampler" 2> /dev/null
  wait "$sampler" || say "WARNING: samples.py failed beside $label: $(tail -n 1 "$logs/samples.log")"
  tail -c "+$pg_from" "$COLD_PGLOG" > "$logs/postgres.log"
  kept_end "$db" "$db"
  q postgres "select json_build_object('calls', s.calls, 'total_ms', round(s.total_exec_time::numeric, 3), 'max_ms', round(s.max_exec_time::numeric, 3),
      'blocks_hit', s.shared_blks_hit, 'blocks_read', s.shared_blks_read, 'read_ms', round(s.shared_blk_read_time::numeric, 3),
      'temp_blocks_written', s.temp_blks_written, 'query', left(regexp_replace(s.query, '\s+', ' ', 'g'), 200))
    from pg_stat_statements s join pg_database d on d.oid = s.dbid where d.datname = '$db' order by s.total_exec_time desc" > "$logs/statements.jsonl"
  counts=$(grep -E '^\s+[0-9]+ (passed|failed|flaky|skipped|did not run)' "$logs/pw.log" | tr -s ' ' | paste -sd',')
  say "GROUP $label status=$status seconds=$((SECONDS - since)) server=$(sha256sum "$HEAD_BIN" | cut -c1-12) db=$db [$counts]"
  grep -E '^\[1/1\]|^\s+[0-9]+ (passed|failed|flaky|skipped|did not run)|No tests found' "$logs/pw.log" | cut -c1-600 | sed "s/^/$P-P $label | /"
  grep -hE '"check":"c-lag' "$logs/pw.log" | cut -c1-6000 | sed "s/^/$P-R $label | /"
  python3 "$W/samples.py" summary "$logs" 2>&1 | sed "s/^/$P-SMALL $label | /"
  if [ "$status" != 0 ]; then
    grep -vE '^\s+at |^\s*$' "$logs/pw.log" | grep -vE '"check":"c-lag|"diag":' | head -160 | cut -c1-600 | sed "s/^/$P-G $label | /"
    local context
    context=$(find "$logs/results" -name error-context.md 2> /dev/null | sort | head -1)
    [ -n "$context" ] && awk '/^- main/{f=1} f' "$context" | head -80 | cut -c1-300 | sed "s/^/$P-CTX $label | /"
  fi
  for id in a b; do
    grep -m1 'msg="dispatch: backlink count queue"' "$logs/dispatch-$id.log" 2> /dev/null | sed "s/^/$P-QUEUE-$id $label | /"
  done
  if [ "${CLAG_DIAG:-}" = 1 ] && [[ $label =~ (SHAPE[A-J])-1 ]]; then
    issue=${BASH_REMATCH[1]}-1 host=${BASH_REMATCH[1]}-2
    grep -hE '"diag":' "$logs/pw.log" | cut -c1-2000 | sed "s/^/$P-DIAG-PAGE $label | /"
    for id in a b; do
      grep -hE "msg=\"dispatch: request\".* path=/api/v1/issues/($issue|$host)[ /]" "$logs/dispatch-$id.log" 2> /dev/null \
        | cut -c1-900 | sed "s/^/$P-DIAG-ACCESS-$id $label | /"
      grep -hE "msg=\"dispatch: backlink count (stored|notice|subscribed)\".* issue=$issue( |$)" "$logs/dispatch-$id.log" 2> /dev/null \
        | cut -c1-600 | sed "s/^/$P-DIAG-COUNT-$id $label | /"
    done
    q "$db" "select json_build_object('issue', issue_key, 'seq', seq, 'type', type, 'created_at', created_at)
      from events where issue_key in ('$issue', '$host') and created_at >= '$started_at'::timestamptz order by created_at" \
      | sed "s/^/$P-DIAG-EVENT $label | /"
  fi
  if [ -d /work/out ] && [ -w /work/out ]; then
    mkdir -p "/work/out/$db" && cp "$logs/dispatch-a.log" "$logs/dispatch-b.log" "$logs/pw.log" "$logs"/{small,activity,pressure,statements}.jsonl \
      "$logs/load.json" "$logs/samples.log" "$logs/postgres.log" "/work/out/$db/" 2> /dev/null
    printf '%s\t%s\n' "$db" "$label" >> /work/out/cases.tsv
  else
    say "WARNING: /work/out is no writable directory; the logs of $label are not kept"
  fi
  echo "$label status=$status [$counts]" >> "$summary"
  LAST_LOGS=$logs
  drains after-runs "$db"
  psql -X -q -h 127.0.0.1 -p "$PGPORT_OWN" -U postgres -c "drop database if exists $db with (force)" > /dev/null
}

# The diagnostic tap (CLAG_DIAG=1 alone): the page fixture of e2e/corpus-test.ts also prints, as JSON
# lines that carry "diag", each request of a SHAPE issue's routes the page sends, with its browser
# times and, for a read of the issue itself, the referenced_by_count it answered, and each frame its
# live socket received but heartbeats. It changes no case: it adds listeners and asserts nothing.
if [ "${CLAG_DIAG:-}" = 1 ]; then
  python3 - "$root/packages/dispatch/e2e/corpus-test.ts" << 'TAP' || fail "apply the diagnostic tap"
import sys
p = sys.argv[1]
s = open(p).read()
anchor = "export const test = base.extend<CorpusOptions & CorpusFixtures, CorpusWorkerFixtures>({\n"
assert s.count(anchor) == 1, "no fixture anchor"
tap = '''function clagDiagTap(page: import("@playwright/test").Page): void {
  const issuePath = /^\\/api\\/v1\\/issues\\/SHAPE[A-J]-[0-9]+/;
  page.on("response", async (res) => {
    const req = res.request();
    const url = new URL(res.url());
    if (!issuePath.test(url.pathname)) return;
    const t = req.timing();
    let count: unknown;
    if (req.method() === "GET" && /^\\/api\\/v1\\/issues\\/SHAPE[A-J]-1$/.test(url.pathname)) {
      try {
        count = ((await res.json()) as { referenced_by_count?: unknown }).referenced_by_count;
      } catch {
        count = "unread";
      }
    }
    console.log(JSON.stringify({ diag: "read", method: req.method(), path: url.pathname + url.search, status: res.status(),
      start_ms: Math.round(t.startTime), end_ms: t.responseEnd >= 0 ? Math.round(t.startTime + t.responseEnd) : null,
      at_ms: Date.now(), count }));
  });
  page.on("websocket", (ws) => {
    if (new URL(ws.url()).pathname !== "/ws/live") return;
    ws.on("framereceived", ({ payload }) => {
      const at = Date.now();
      let f: Record<string, unknown>;
      try {
        f = JSON.parse(String(payload)) as Record<string, unknown>;
      } catch {
        return;
      }
      if (f.type === "heartbeat") return;
      const ev = (f.event ?? undefined) as Record<string, unknown> | undefined;
      console.log(JSON.stringify({ diag: "frame", at_ms: at, type: f.type, sub: f.sub, issue: f.issue, count: f.count, id: f.id,
        event: ev === undefined ? undefined : { type: ev.type, seq: ev.seq, issue: ev.issue_key ?? ev.issue, at: ev.created_at ?? ev.at } }));
    });
  });
}

'''
override = '''  page: async ({ page }, use) => {
    clagDiagTap(page);
    await use(page);
  },
'''
s = s.replace(anchor, tap + anchor + override)
open(p, "w").write(s)
TAP
  say "DIAG tap applied to packages/dispatch/e2e/corpus-test.ts: $(git -C "$root" diff --stat -- packages/dispatch/e2e/corpus-test.ts | tail -1)"
fi

for issue in SHAPEA-1 SHAPEB-1 SHAPEC-1; do
  for kind in today new; do
    for title in "warm runs draw the new number within 1 s at p90" "cold runs draw it within 6 s" \
      "an eventless write is drawn within 1 s" \
      "a count held between the first read and the subscription is drawn within 1 s of the first frame" \
      "the first load of an unmoved count reads the issue once"; do
      group "$title — $issue ($kind)" "$title — $issue ($kind) @corpus"
    done
  done
done
for title in "recovery after B's listener breaks draws within 1 s of B listening again, with no reload and no reconnect" \
  "a count at the LISTEN and scan boundary is drawn" \
  "a reader who loses the right during the break gets no notice" \
  "a reader who may not read the issue gets no frame of it" \
  "each process writes the queue line once in each of 10 minutes"; do
  group "$title" "$title @corpus"
done
grep -h 'msg="dispatch: backlink count queue"' "$LAST_LOGS/dispatch-a.log" 2> /dev/null | head -n 3 | sed "s/^/$P-QUEUE-LINE-HEAD-A /"
grep -h 'msg="dispatch: backlink count queue"' "$LAST_LOGS/dispatch-b.log" 2> /dev/null | head -n 3 | sed "s/^/$P-QUEUE-LINE-HEAD-B /"

# The check's own eventless write of each issue and page is the one above. Nine more of each, every one
# on a clone of its own as that one is, are recorded beside it and decide nothing.
for repeat in $(seq 2 10); do
  for issue in SHAPEA-1 SHAPEB-1 SHAPEC-1; do
    for kind in today new; do
      group "repeat-$repeat: an eventless write is drawn within 1 s — $issue ($kind)" "an eventless write is drawn within 1 s — $issue ($kind) @corpus"
    done
  done
done

# ---- the controls ----------------------------------------------------------------------------------
control() {
  local name=$1 commit=$2 patch=$3 title=$4 files
  if [ -n "${CLAG_ONLY:-}" ] && ! [[ control-$name =~ $CLAG_ONLY ]]; then return 0; fi
  [ -n "$commit" ] || { say "CONTROL $name SKIPPED: no control commit"; return 0; }
  files=$(printf '%s' "$patch" | base64 -d | git -C "$root" apply --numstat - | cut -f3 | paste -sd' ')
  [ -n "$files" ] || { say "CONTROL $name SKIPPED: its patch names no file"; return 0; }
  printf '%s' "$patch" | base64 -d | git -C "$root" apply - || { say "CONTROL $name SKIPPED: the patch does not apply"; return 0; }
  # shellcheck disable=SC2086
  if git -C "$root" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$commit" \
    && git -C "$root" diff --quiet FETCH_HEAD -- $files; then
    say "CONTROL $name files equal to $commit's: $files"
  else
    say "CONTROL $name WARNING: could not show $files equal to $commit's"
  fi
  say "CONTROL $name commit=$commit patch_sha256=$(printf '%s' "$patch" | base64 -d | sha256sum | cut -c1-64)"
  # shellcheck disable=SC2086
  git -C "$root" diff -U0 -- $files | grep -E '^[+-][^+-]' | cut -c1-240 | sed "s/^/$P-CONTROL $name | /"
  if (cd "$root/packages/envoy" && go build -o ./dispatch-e2e ./cmd/dispatch) > "$W/build-$name.log" 2>&1; then
    say "CONTROL $name server sha256=$(sha256sum "$HEAD_BIN" | cut -c1-64)"
    group "control-$name: ${title% @corpus}" "$title"
  else
    tail -n 40 "$W/build-$name.log" | sed "s/^/$P-CONTROL $name build | /"
    say "CONTROL $name SKIPPED: its server did not build"
  fi
  # shellcheck disable=SC2086
  git -C "$root" checkout -q -- $files && git -C "$root" diff --quiet -- $files \
    || fail "take control $name back from $files"
}

for v in notice_off recovery_off count_before_register relay_reader_check_off reporter_2min; do eval ": \"\${CTL_$v:=}\""; done
control notice-off "${CTL_notice_off%% *}" "${CTL_notice_off#* }" "an eventless write is drawn within 1 s — SHAPEA-1 (today) @corpus"
control recovery-off "${CTL_recovery_off%% *}" "${CTL_recovery_off#* }" "recovery after B's listener breaks draws within 1 s of B listening again, with no reload and no reconnect @corpus"
control count-before-register "${CTL_count_before_register%% *}" "${CTL_count_before_register#* }" "a count held between the first read and the subscription is drawn within 1 s of the first frame — SHAPEA-1 (new) @corpus"
control relay-reader-check-off "${CTL_relay_reader_check_off%% *}" "${CTL_relay_reader_check_off#* }" "a reader who may not read the issue gets no frame of it @corpus"
control reporter-2min "${CTL_reporter_2min%% *}" "${CTL_reporter_2min#* }" "each process writes the queue line once in each of 10 minutes @corpus"

sed "s/^/$P-SUMMARY /" "$summary"
say "DONE"
