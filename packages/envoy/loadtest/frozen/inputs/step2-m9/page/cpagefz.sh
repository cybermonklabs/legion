# cpagefz.sh runs at HEAD_SHA with the base checkout at RT_SECOND_ROOT.
# The payload defines the declared browser runtime provider before this body.
#
# Before any server, web or runtime build, the awaited-save inventory (the AwaitedSaveInventory block of
# packages/dispatch/e2e/__tests__/awaited-saves.test.ts, run by package.json's test:harness) runs
# once at the root: it fails for a write site of either issue page that the awaited-save table does
# not name, so a Job whose table misses an act measures nothing. Its line names its result, its
# test count, the frozen head and the measuring commit; the record (analyze/cpage.sh) reads no
# c-page result of a Job without its PASS line.
#
# PostgreSQL runs in a cluster owned by this Job, so its statement log stays beside the browser records.
#
# The corpus: ten copies of INFRA-481's shape seeded at main's schema (main's server migrates the
# empty database, SEED_TREE's seeder seeds through main's newest migration) and settled by main's
# server (template corpus); corpus_head, a clone the head's server migrated and filled; corpus_held,
# one it migrated and filled holding SHAPEJ-1; each server control with a template of its own, a
# clone of corpus its own server migrated and filled.
#
# Inputs (the caller's preamble):
#   HEAD_SHA, BASE_SHA
#   FROZEN_HEAD  the frozen head that HEAD_SHA, the c-page harness (the measuring commit), is
#                built on
#   SEED_TREE    the full commit id of the tree whose seeder writes the corpus
#   CTL_SERVER   lines "<name> <sha> <own|head>": a server control, the head's packages/envoy with
#                that commit's changes laid over it; own gives it a template of its own
#   CTL_WEB      lines "<name> <sha>": a web control, the head's web app with that commit's changes
#   HELD=1       build corpus_held
#   PLAN         lines, by kind:
#     pair|<label>|<act title>|<project>|<server>|<schedule: cpage[N]|headonly[N]>|<flags>
#         flags: MARK_STATS, WEB=<web control>, SETTLE=<duration> (both servers)
#     group|<label>|<spec>|<title>|<project>|<template>|<server: head, base or a control>|<env...>
#     row|<label>|<web: head or a web control>
#   POOL_IDLE    harness (the default) keeps run-server.sh's 15 s idle close; production passes
#                DISPATCH_TEST_POOL_IDLE empty to every server the specs start, so each pool keeps
#                DATABASE_URL's idle time and health check, else pgxpool's 30m and 1m, as production does
#                <n>s passes that idle close to every server
#   JUDGES       all (the default), or first-save: the Job decides the status move's first-save mean alone
#                (analyze_v29.py), under a POOL_IDLE that closes connections between its paced runs;
#                or requests: the Job traces acts, untimed, and decides their request gate alone
# Lines start $P-.
set -uo pipefail
P=${P:-CPF}
say() { echo "$P-$*"; }
fail() {
  echo "$P-FAILED $*"
  exit 1
}
: "${HEAD_SHA:?}" "${BASE_SHA:?}" "${FROZEN_HEAD:?}" "${PLAN:?}"
case ${POOL_IDLE:=harness} in
  production) export DISPATCH_TEST_POOL_IDLE= ;;
  harness) ;;
  *)
    [[ $POOL_IDLE =~ ^[1-9][0-9]*s$ ]] || fail "POOL_IDLE is production, harness or a count of seconds such as 15s, not $POOL_IDLE"
    export DISPATCH_TEST_POOL_IDLE=$POOL_IDLE
    ;;
esac
case ${JUDGES:=all} in
  all) ;;
  first-save) [ "$POOL_IDLE" != production ] || fail "a Job that decides the first-save bound needs connections that close: POOL_IDLE is production" ;;
  requests) ;;
  *) fail "JUDGES is all, first-save or requests, not $JUDGES" ;;
esac
# How long after the click each run of today's page counts its requests, at least, as c-page's words fix it.
REQUEST_WINDOW_MS=2500
say "POOL-IDLE $POOL_IDLE"
say "JUDGES $JUDGES"
say "REQUEST-WINDOW-MS $REQUEST_WINDOW_MS"
HEAD_ROOT=$PWD
BASE_ROOT=${RT_SECOND_ROOT:?the base tree comes from --second-ref}
W=$(mktemp -d)
PGURL() { echo "postgres://postgres@127.0.0.1:$PGPORT/$1?sslmode=disable"; }
q() { psql -X -q -tA -h 127.0.0.1 -p "$PGPORT" -U postgres -d "$1" -c "$2"; }
rx() { python3 -c 'import re, sys; print(re.escape(sys.argv[1]))' "$1"; }
SPEC_AWAITED=e2e/backlink-count-awaited.e2e.ts
PROJECTS=SHAPEA,SHAPEB,SHAPEC,SHAPED,SHAPEE,SHAPEF,SHAPEG,SHAPEH,SHAPEI,SHAPEJ
DIFF_SQL=$HEAD_ROOT/packages/dispatch/e2e/backlink-count-catalog-difference.sql

[ "$(git -C "$HEAD_ROOT" rev-parse HEAD)" = "$HEAD_SHA" ] || fail "the root holds $(git -C "$HEAD_ROOT" rev-parse HEAD), not HEAD_SHA $HEAD_SHA"
[ "$(git -C "$BASE_ROOT" rev-parse HEAD)" = "$BASE_SHA" ] || fail "the second tree holds $(git -C "$BASE_ROOT" rev-parse HEAD), not BASE_SHA $BASE_SHA"
say "TREE head=$HEAD_SHA base=$BASE_SHA node=${NODE_NAME:-unknown} pod=${HOSTNAME:-unknown}"
say "CPUS nproc=$(nproc) cpu.max=$(cat /sys/fs/cgroup/cpu.max 2> /dev/null) $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2)"
BASE_NEWEST=$(find "$BASE_ROOT/packages/envoy/internal/dispatch/store/migrations" -name '*.up.sql' -printf '%f\n' | sort | tail -1 | cut -d_ -f1)
say "BASE_NEWEST $BASE_NEWEST"

# ---- the awaited-save inventory ----------------------------------------------------------------
(cd "$HEAD_ROOT" && bun install --frozen-lockfile) > "$W/bun-install.log" 2>&1 || {
  tail -n 40 "$W/bun-install.log"
  fail "bun install in $HEAD_ROOT"
}
(cd "$HEAD_ROOT/packages/dispatch" && bun run test:harness e2e/__tests__/awaited-saves.test.ts -t '^AwaitedSaveInventory ') \
  > "$W/inventory.log" 2>&1
inventory=$?
passed=$(sed -nE 's/^ *([0-9]+) pass$/\1/p' "$W/inventory.log" | tail -n 1)
failed=$(sed -nE 's/^ *([0-9]+) fail$/\1/p' "$W/inventory.log" | tail -n 1)
if [ "$inventory" = 0 ] && [ "${passed:-0}" -gt 0 ]; then
  say "AWAITED-SAVE-INVENTORY PASS $passed tests frozen_head=$FROZEN_HEAD measuring=$HEAD_SHA"
else
  say "AWAITED-SAVE-INVENTORY FAIL exit=$inventory passed=${passed:-none} failed=${failed:-none} frozen_head=$FROZEN_HEAD measuring=$HEAD_SHA"
  grep -vE '^\s+at |^\s*$' "$W/inventory.log" | head -120 | cut -c1-600 | sed "s|^|$P-AWAITED-SAVE-INVENTORY-LOG \| |"
  fail "the awaited-save inventory at $HEAD_SHA"
fi

frozen_browser_runtime "$HEAD_ROOT" "$W/runtime" || fail "declared browser runtime"
PGPORT=5433
say "TOOLS $(go version) bun $(bun --version) node $(node --version) $(postgres --version)"

# ---- PostgreSQL --------------------------------------------------------------------------------
initdb -D "$W/pg" -U postgres --auth=trust -E UTF8 --locale-provider=icu --icu-locale=en-US --locale=C.UTF-8 --no-sync \
  > "$W/initdb.log" 2>&1 || {
  cat "$W/initdb.log"
  fail initdb
}
# CI's settings (.github/scripts/postgres-service-settings.sh), the statement log's prefix with each
# backend's pid, and pg_stat_statements beside the preloaded pg_textsearch.
pg_ctl -D "$W/pg" -l "$W/pg.log" -w -t 120 -o "-p $PGPORT -k $W -c listen_addresses=127.0.0.1 -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1071 -c max_prepared_transactions=10 -c pg_textsearch.compress_segments=off -c shared_preload_libraries=pg_textsearch,pg_stat_statements -c log_timezone=UTC -c log_line_prefix='%m [%p] ' -c dynamic_shared_memory_type=mmap" start \
  > /dev/null || {
  cat "$W/pg.log"
  fail postgres
}
say "POSTGRES $(q postgres 'select version()') preload=$(q postgres 'show shared_preload_libraries')"

# ---- servers -----------------------------------------------------------------------------------
build_server() {
  local tree=$1 out=$2 started=$SECONDS
  (cd "$tree/packages/envoy" && go build -o "$out" ./cmd/dispatch) > "$out.build.log" 2>&1 || {
    tail -n 40 "$out.build.log"
    fail "build $tree"
  }
  say "BUILT $out from $tree sha256=$(sha256sum "$out" | cut -c1-64) seconds=$((SECONDS - started))"
}
build_server "$HEAD_ROOT" "$W/dispatch-head"
# Only absent test-hook files are added to the base; existing base implementations stay unchanged.
BASE_OVERLAY=('packages/envoy/internal/dispatch/api/route_api_v1_artifacts_{id}_~test_remove+post.go'
  'packages/envoy/internal/dispatch/api/route_api_v1_artifacts_{id}_~test_suggestion-mark+post.go'
  packages/envoy/internal/dispatch/api/artifact_removal_hook.go
  packages/envoy/internal/dispatch/refs/block_nodes_removal.go)
BASE_ADDED=()
for hook in "${BASE_OVERLAY[@]}"; do
  [ ! -e "$BASE_ROOT/$hook" ] || continue
  cp "$HEAD_ROOT/$hook" "$BASE_ROOT/$hook" || fail "lay $hook over main"
  say "BASE-OVERLAY $hook sha256=$(sha256sum "$BASE_ROOT/$hook" | cut -c1-64)"
  BASE_ADDED+=("$hook")
done
build_server "$BASE_ROOT" "$W/dispatch-base"
for hook in "${BASE_ADDED[@]}"; do rm "$BASE_ROOT/$hook"; done
[ -z "$(git -C "$BASE_ROOT" status --porcelain -- packages/envoy)" ] || fail "main's tree is not as it was after its build"

# over <sha> <path...>: lays the changes that commit makes to the paths over the head's tree;
# restore puts the head's tree back.
over() {
  local sha=$1
  shift
  git -C "$HEAD_ROOT" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$sha" || fail "fetch $sha"
  git -C "$HEAD_ROOT" diff "$HEAD_SHA" "$sha" -- "$@" > "$W/over.patch" || fail "diff $sha"
  [ -s "$W/over.patch" ] || fail "$sha changes nothing under $*"
  mapfile -t OVER_FILES < <(git -C "$HEAD_ROOT" diff --name-only "$HEAD_SHA" "$sha" -- "$@")
  git -C "$HEAD_ROOT" apply "$W/over.patch" || fail "apply $sha"
  git -C "$HEAD_ROOT" diff "$HEAD_SHA" "$sha" --stat -- "$@" | sed "s/^/$P-OVER $sha /"
}
restore() {
  git -C "$HEAD_ROOT" apply -R "$W/over.patch" || fail "restore the head's tree"
  git -C "$HEAD_ROOT" diff --quiet "$HEAD_SHA" -- "${OVER_FILES[@]}" || fail "the head's tree is not as it was: ${OVER_FILES[*]}"
}

# basehead: main's server serving this tree's web, as the base-refusal case runs it.
declare -A SERVER_BIN=([head]="$W/dispatch-head" [base]="$W/dispatch-base" [basehead]="$W/dispatch-base")
declare -A TEMPLATE=([head]=corpus_head [base]=corpus)
while read -r name sha tmpl; do
  [ -n "$name" ] || continue
  over "$sha" packages/envoy
  build_server "$HEAD_ROOT" "$W/dispatch-ctl-$name"
  restore
  SERVER_BIN[$name]=$W/dispatch-ctl-$name
  if [ "$tmpl" = own ]; then TEMPLATE[$name]=corpus_ctl_$name; else TEMPLATE[$name]=corpus_head; fi
done <<< "${CTL_SERVER:-}"

# ---- corpus ------------------------------------------------------------------------------------
start_server() {
  local name=$1 binary=$2 db=$3 port=$4
  shift 4
  mkdir -p "$W/home-$name" "$W/web"
  [ -f "$W/web/index.html" ] || echo '<!doctype html><title>corpus</title>' > "$W/web/index.html"
  env -i PATH="$PATH" HOME="$W/home-$name" TMPDIR="$W" \
    DATABASE_URL="$(PGURL "$db")" DISPATCH_AGENT_TOKEN="corpus-$name" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$port" DISPATCH_SERVER_URL="http://127.0.0.1:$port" \
    DISPATCH_WEB_DIST="$W/web" DISPATCH_NATS_DISABLED=1 DISPATCH_TEST_HOOKS=1 ENVOY_URL=http://127.0.0.1:9 \
    "$@" "$binary" > "$W/server-$name.log" 2>&1 &
  SERVER_PID=$!
  for _ in $(seq 600); do
    curl -fsS -o /dev/null "http://127.0.0.1:$port/healthz" 2> /dev/null && {
      say "SERVER $name up port=$port db=$db"
      return 0
    }
    kill -0 "$SERVER_PID" 2> /dev/null || break
    sleep 1
  done
  tail -n 60 "$W/server-$name.log"
  fail "server $name"
}
stop_server() {
  kill "$SERVER_PID" 2> /dev/null
  wait "$SERVER_PID" 2> /dev/null
}
owed_base="(select count(*) from refs_grammar_owed) + (select count(*) from refs_forms_owed)
  + (select count(*) from block_grammar_owed)
  + (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null)
  + (select count(*) from search_items_queue) + (select count(*) from search_items_fill where not done)
  + (select case when exists (select 1 from priority_members_fill where done) then 0 else 1 end)
  + (select count(*) from refs_one_source_owed) + (select count(*) from refs_one_source_seed_owed)
  + (select count(*) from refs_one_source_seed_cursor where done_at is null)"
# Main's four drain tables, which both sides' schemas hold. The one source rule's two are drained by
# the forms duty (internal/dispatch/docs/refs_forms.go:29-35, 133-164), which every server starts
# with only a lease of its own database (cmd/dispatch/startup_store_loops.go:86,
# startup_leases.go:42), so each side's settle waits for them (owed_base); the seed's kinds still
# unread (refs_one_source_seed_cursor) owe the bootstrap queue rows not written yet. The other two
# have drains that this Job's servers cannot run, so they are counted and not waited on: rows that
# the timed runs add to them are that side's own write cost.
DRAIN_TABLES=(refs_one_source_owed refs_one_source_seed_owed delivery_owed_envelopes merge_window_base_moves_owed)
declare -A UNWAITED=(
  [delivery_owed_envelopes]="not waited on: its drain, the delivery reconcile, idles without a GitHub App key, which start_server does not give, and its one writer is the NATS intake, which every server here runs without (internal/dispatch/delivery/reconcile.go:179-190, owed_deliveries.go:42-101; packages/dispatch/e2e/run-server.sh:299-304)"
  [merge_window_base_moves_owed]="not waited on: its drain, the merge window reconcile, starts only with DISPATCH_MERGE_WINDOW_REPOS, which needs NATS, and its one writer is the NATS intake (cmd/dispatch/startup_github_loops.go:123-132, settings.go:218-225; internal/dispatch/delivery/window_apply.go:471-499)"
)
drains() { # <when> <db>: each drain table's rows in db, and whether a settle waits for it
  local when=$1 db=$2 t n
  for t in "${DRAIN_TABLES[@]}"; do
    n=$(q "$db" "select count(*) from $t")
    [ "$t" != refs_one_source_seed_owed ] || n="$n seed_kinds_unread=$(q "$db" 'select count(*) from refs_one_source_seed_cursor where done_at is null')"
    say "DRAIN $when $db $t=$n ${UNWAITED[$t]:-waited on}"
  done
}
newest_def="(select d.id from issue_backlink_count_definitions d order by d.registered_at desc limit 1)"
owed_count() { # <issue regex the fill must have stored> <issue regex left marked> <fill end owed: 1 or 0>
  # A server that holds an issue never ends its fill, so a held template owes no fill end.
  echo "$owed_base
  + (select count(*) from issue_backlink_marks)
  + (select count(*) from issue_backlink_mark_queue q where q.definition_id = $newest_def)
  + (select count(*) from issue_backlink_issue_marks m where m.issue_key !~ '$2')
  + (select count(*) from (select * from issue_backlink_count_definitions order by registered_at desc limit 1) d
      where ($3 = 1 and d.fill_ended_at is null)
        or d.last_sweep_started_at > coalesce(d.last_sweep_ended_at, '-infinity'::timestamptz))
  + (select count(*) from issues i where i.key ~ '$1' and not exists (
      select 1 from issue_backlink_counts c where c.issue_key = i.key and c.part = '' and c.definition_id = $newest_def))"
}
settle() {
  local db=$1 sql=$2 calm=0 started=$SECONDS n
  for _ in $(seq 720); do
    n=$(q "$db" "select $sql" 2> /dev/null)
    if [ "$n" = 0 ]; then calm=$((calm + 1)); else calm=0; fi
    [ "$calm" -ge 3 ] && {
      say "SETTLED $db seconds=$((SECONDS - started))"
      return 0
    }
    sleep 5
  done
  fail "settle $db (owed=$n)"
}
clone() {
  for _ in $(seq 60); do
    [ "$(q postgres "select count(*) from pg_stat_activity where datname = '$1'")" = 0 ] && break
    sleep 1
  done
  q postgres "create database $2 template $1" > /dev/null || fail "clone $1 -> $2"
}
dropdb_() { psql -X -q -h 127.0.0.1 -p "$PGPORT" -U postgres -c "drop database if exists $1 with (force)" > /dev/null; }

started=$SECONDS
q postgres "create database corpus" > /dev/null || fail "create database corpus"
q corpus "create extension if not exists vector" > /dev/null || fail "vector in corpus"
start_server migrate-base "$W/dispatch-base" corpus 8800
stop_server
migrated=$(q corpus 'select max(version) from schema_migrations')
[ "$migrated" = "$BASE_NEWEST" ] || fail "main's server migrated corpus through $migrated, not $BASE_NEWEST"
cat > "$W/shape.json" << 'SHAPE'
{
  "source": "INFRA-481 on production, 2026-11-30",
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
# SEED_TREE (the preamble's) is the tree whose seeder writes the corpus, a full commit id the params
# pin (their comment says why that tree); its seeder and the refs code it calls must write the corpus
# at main's schema. SHAPE_ARMS and SHAPE_QNULL are
# each of SHAPEA-1..SHAPEJ-1's arms and the base statement's Q(NULL) in that corpus
# (infra-7290-m9-cwrite-246tz, infra-7290-m9-clag-zxvgb; the before_q of infra-7290-m9-cpage-m9c2's
# first act), which baseline holds the settled corpus to.
: "${SEED_TREE:?SEED_TREE names the tree whose seeder writes the corpus}"
SHAPE_ARMS="124|1358|65|1|1|4680|3021|2454|1699|106|69"
SHAPE_QNULL=5085
KINDS="'{artifact,ask,ask_block,block,comment,comment_block,component,constraint,interaction,issue,lens,lens_block,lens_kind,message,message_block,page,person,result,risk,role,session}'::text[]"
ORACLE=$HEAD_ROOT/packages/envoy/internal/dispatch/refs/refstest/base-5b70d2ad-backlink-count/issue-one.sql
qnull() { # <db> <key>: Q(NULL), the base's statement (the pinned oracle file) bound for no reader
  local sql n
  sql=$(sed -e "s/\$1/'$2'/g" -e "s/\$2/$KINDS/g" -e 's/\$3/null/g' "$ORACLE")
  n=$(q "$1" "$sql" | cut -d'|' -f2)
  echo "${n:-0}"
}
baseline() { # <db> <qnull>: each copy's arms and Q(NULL); fails unless all ten read SHAPE_ARMS and qnull
  local db=$1 want_q=$2 bad=0 seen=0 row key arms n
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
    [ "$arms" = "$SHAPE_ARMS" ] && [ "$n" = "$want_q" ] || {
      bad=1
      say "BASELINE $db $key differs from arms=$SHAPE_ARMS qnull=$want_q"
    }
  done < <(psql -X -q -tA -h 127.0.0.1 -p "$PGPORT" -U postgres -d "$db" << EOF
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
git init -q "$W/seed" && git -C "$W/seed" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$SEED_TREE" &&
  git -C "$W/seed" checkout -q FETCH_HEAD || fail "check out the seed tree $SEED_TREE"
[ "$(git -C "$W/seed" rev-parse HEAD)" = "$SEED_TREE" ] || fail "the seed tree holds $(git -C "$W/seed" rev-parse HEAD), not SEED_TREE $SEED_TREE"
seed_is="the head"
[ "$SEED_TREE" = "$FROZEN_HEAD" ] || seed_is="not the head $FROZEN_HEAD: the params' SEED_TREE comment says why"
say "SEED-TREE $SEED_TREE ($seed_is)"
(cd "$W/seed/packages/envoy" && ISSUE_SHAPE_DATABASE_URL="$(PGURL corpus)" ISSUE_SHAPE_FILE="$W/shape.json" \
  ISSUE_SHAPE_PROJECTS=$PROJECTS ISSUE_SHAPE_MIGRATE_THROUGH=$BASE_NEWEST \
  go test ./internal/dispatch/cmd/seed-issue-shape -run '^TestSeedIssueShape$' -count=1 -v -timeout 0) \
  > "$W/seed.log" 2>&1 || {
  tail -n 60 "$W/seed.log"
  fail "seed corpus"
}
schema=$(q corpus 'select max(version) from schema_migrations')
triggers=$(q corpus "select count(*) from pg_trigger where tgname like 'issue_backlink_mark%'")
say "SEEDED corpus seconds=$((SECONDS - started)) schema=$schema mark_triggers=$triggers"
[ "$schema" = "$BASE_NEWEST" ] && [ "$triggers" = 0 ] || fail "the seed left schema $schema and $triggers mark triggers"
# kept_settled <server> <db> [bound]: kept_settle (kept-settle.sh, ahead of this script in the Job) on
# db; an ask kept count (cybermonklabs/legion#10660) unsettled at the bound (KEPT_SETTLE_SECONDS,
# 1800 s, where none is given) fails the run. corpus and each template wait before their server
# stops, so every pair's and group's clone starts settled; group and row read their database again
# before Playwright starts, so their records give the counts at the first request.
kept_settled() {
  kept_settle "$1" "${3:-${KEPT_SETTLE_SECONDS:-1800}}" -h 127.0.0.1 -p "$PGPORT" -U postgres -d "$2" ||
    fail "the ask kept count of $2 did not settle on $1"
}
start_server settle-base "$W/dispatch-base" corpus 8801
drains settle-start corpus
settle corpus "$owed_base"
kept_settled settle-base corpus
drains settle-end corpus
stop_server
baseline corpus "$SHAPE_QNULL"
psql -X -tA -h 127.0.0.1 -p "$PGPORT" -U postgres -d corpus -f "$DIFF_SQL" > "$W/base-catalog.json" || fail "main's catalog listing"
say "BASE-CATALOG functions=$(jq '.functions | length' "$W/base-catalog.json") triggers=$(jq '.triggers | length' "$W/base-catalog.json")"

template() { # <name> <db> <binary> [VAR=value...]: a clone of corpus that binary migrated and filled
  local name=$1 db=$2 binary=$3 held=
  shift 3
  local issues='^SHAPE[A-J]-1$' marks='^$' fill_end=1
  case " $* " in *DISPATCH_TEST_BACKLINK_HOLD_ISSUES=SHAPEJ-1*) issues='^SHAPE[A-I]-1$' marks='^SHAPEJ-1$' held=SHAPEJ-1 fill_end=0 ;; esac
  clone corpus "$db"
  start_server "settle-$name" "$binary" "$db" 8802 "$@"
  drains settle-start "$db"
  settle "$db" "$(owed_count "$issues" "$marks" "$fill_end")"
  kept_settled "settle-$name" "$db"
  drains settle-end "$db"
  stop_server
  psql -X -tA -h 127.0.0.1 -p "$PGPORT" -U postgres -d "$db" -v base_listing_file="$W/base-catalog.json" -f "$DIFF_SQL" > "$W/diff-$name.json" \
    || fail "the catalog difference of $db"
  say "CATALOG-DIFF $name triggers=$(jq '.triggers | length' "$W/diff-$name.json") functions=$(jq -c '[.functions[].signature]' "$W/diff-$name.json") calls=$(jq -c '.calls' "$W/diff-$name.json") failures=$(jq -c '.failures' "$W/diff-$name.json")"
  jq -r '.triggers[] | "\(.relation) \(.name) \(.function) | \(.why)"' "$W/diff-$name.json" | sed "s/^/$P-CATALOG-TRIGGER $name /"
  say "TEMPLATE $name db=$db held=${held:-none} $(q "$db" "select 'definition=' || id || ' fill_ended_at=' || coalesce(fill_ended_at::text, 'none') from issue_backlink_count_definitions order by registered_at desc limit 1") stored=$(q "$db" "select count(*) from issue_backlink_counts where part = '' and issue_key ~ '^SHAPE[A-J]-1\$'")"
  [ "$name" != head ] || [ "$(q "$db" "select count(*) from issue_backlink_counts where part = '' and issue_key ~ '^SHAPE[A-J]-1\$'")" = 10 ] || fail "the head's template does not store one count for each of SHAPEA-1..SHAPEJ-1"
}
template head corpus_head "$W/dispatch-head"
[ "${HELD:-}" != 1 ] || template held corpus_held "$W/dispatch-head" DISPATCH_TEST_BACKLINK_HOLD_ISSUES=SHAPEJ-1
while read -r name sha tmpl; do
  [ -n "$name" ] && [ "$tmpl" = own ] || continue
  template "$name" "corpus_ctl_$name" "${SERVER_BIN[$name]}"
done <<< "${CTL_SERVER:-}"

# ---- webs --------------------------------------------------------------------------------------
started=$SECONDS
for tree in "$HEAD_ROOT" "$BASE_ROOT"; do
  (cd "$tree" && bun install --frozen-lockfile) > "$W/bun-install.log" 2>&1 || {
    tail -n 40 "$W/bun-install.log"
    fail "bun install in $tree"
  }
  (cd "$tree/packages/dispatch" && bun run build:contracts && bun run build:web) > "$W/web.log" 2>&1 || {
    tail -n 40 "$W/web.log"
    fail "web of $tree"
  }
done
say "WEBS built seconds=$((SECONDS - started))"
# A web build and the sources it was built from, which the Request changes clock reads together.
declare -A WEB_DIST=([head]="$HEAD_ROOT/packages/dispatch/web/dist" [base]="$BASE_ROOT/packages/dispatch/web/dist")
declare -A WEB_SRC=([head]="$HEAD_ROOT/packages/dispatch/web/src" [base]="$BASE_ROOT/packages/dispatch/web/src")
while read -r name sha; do
  [ -n "$name" ] || continue
  over "$sha" packages/dispatch/web
  (cd "$HEAD_ROOT/packages/dispatch" && bunx vite build --config web/vite.config.ts --outDir "$W/web-ctl-$name" --emptyOutDir) \
    > "$W/web-ctl-$name.log" 2>&1 || {
    tail -n 40 "$W/web-ctl-$name.log"
    fail "web control $name"
  }
  cp -r "$HEAD_ROOT/packages/dispatch/web/src" "$W/web-src-$name" || fail "keep web control $name's sources"
  restore
  WEB_DIST[$name]=$W/web-ctl-$name
  WEB_SRC[$name]=$W/web-src-$name
  say "WEB-CONTROL $name built"
done <<< "${CTL_WEB:-}"

if [ -n "${DIAGNOSTIC_ACCEPT_SHA:-}" ]; then
  over "$DIAGNOSTIC_ACCEPT_SHA" packages/dispatch/e2e/backlink-count-pages-helpers.ts
  say "DIAGNOSTIC-ONLY accept stats helper from $DIAGNOSTIC_ACCEPT_SHA; no acceptance run uses this flag"
fi
if [ -n "${DIAGNOSTIC_SPEC_SHA:-}" ]; then
  over "$DIAGNOSTIC_SPEC_SHA" packages/dispatch/e2e/backlink-count-pages.e2e.ts
  say "DIAGNOSTIC-ONLY pages spec from $DIAGNOSTIC_SPEC_SHA; no acceptance run uses this flag"
fi

# ---- the first-save reader ---------------------------------------------------------------------
# For each run of one side of a pair (warm-ups included), the database connection (backend pid)
# that ran its save, and whether that was the act's first save on that connection. The save's
# window is its access line's (time minus elapsed_ms); its connection is the backend whose logged
# statements in the window number closest to the line's db_calls (INFRA-6776's savepid.py).
cat > "$W/savepid.py" << 'PY'
import collections, datetime as dt, json, re, sys
label, side, pairs_path, dlog_path, pglog_path, prefix = sys.argv[1:7]
windows = open(sys.argv[7], "w") if len(sys.argv) > 7 else None
def iso(s):
    s = s.strip('"')
    try:
        return dt.datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp()
    except ValueError:
        return None
runs = []
for line in open(pairs_path, encoding="utf-8", errors="replace"):
    parts = line.rstrip("\n").split(" | ", 2)
    if len(parts) == 3 and parts[0] == label and parts[1] == side:
        runs.append(json.loads(parts[2]))
runs.sort(key=lambda r: (r.get("turn") is None, r.get("turn") or 0, r.get("run") or 0))
access = []
for line in open(dlog_path, encoding="utf-8", errors="replace"):
    f = dict(re.findall(r'(\w+)=("(?:[^"\\]|\\.)*"|\S+)', line))
    if f.get("msg", "").strip('"') == "dispatch: request" and f.get("method") not in ("GET", "HEAD", "OPTIONS"):
        access.append({"t": iso(f["time"]), "method": f["method"], "path": f["path"], "el": int(f["elapsed_ms"]),
                       "db": int(f.get("db_ms", 0)), "calls": int(f.get("db_calls", 0)), "used": False})
pat = re.compile(r"^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+) UTC \[(\d+)\] LOG:  duration: ([0-9.]+) ms  (\S+)")
stmts = []
for line in open(pglog_path, encoding="utf-8", errors="replace"):
    m = pat.match(line)
    if m:
        end = dt.datetime.fromisoformat(m.group(1) + "+00:00").timestamp()
        stmts.append((end - float(m.group(3)) / 1000, end, m.group(2), m.group(4)))
seen = set()
for r in runs:
    write = next((w for w in r.get("save_writes") or []), "")
    m = re.match(r"(\S+) (\S+) (\d+)ms db=(\d+)ms/(\d+)", write)
    if not m:
        print(f"{prefix}-SAVEPID {label} side={side} run={r.get('run')} set={r.get('set')} | no save write in the record")
        continue
    method, path, el, db, calls = m.group(1), m.group(2), int(m.group(3)), int(m.group(4)), int(m.group(5))
    a = next((x for x in access if not x["used"] and x["method"] == method and x["path"] == path and x["el"] == el and x["db"] == db and x["calls"] == calls), None)
    if a is None:
        print(f"{prefix}-SAVEPID {label} side={side} run={r.get('run')} set={r.get('set')} | no access line of {write}")
        continue
    a["used"] = True
    start, end = a["t"] - el / 1000 - 0.001, a["t"] + 0.001
    counts = collections.Counter(pid for s0, s1, pid, kind in stmts if s1 >= start and s0 <= end and kind in ("execute", "statement:"))
    if not counts:
        print(f"{prefix}-SAVEPID {label} side={side} run={r.get('run')} set={r.get('set')} save={el} | no statement in the window")
        continue
    pid, n = min(counts.items(), key=lambda kv: (abs(kv[1] - calls), -kv[1]))
    first = pid not in seen
    seen.add(pid)
    print(f"{prefix}-SAVEPID {label} side={side} run={r.get('run')} set={r.get('set')} turn={r.get('turn')} save={r.get('save_ms')} "
          f"pid={pid} logged={n} db_calls={calls} first={'yes' if first else 'no'}")
    if windows:
        windows.write(json.dumps({"run": r.get("run"), "set": r.get("set"), "turn": r.get("turn"), "save_ms": r.get("save_ms"),
                                  "pid": pid, "first": first, "start": start, "end": end, "el": el, "db": db, "calls": calls}) + "\n")
PY
# keptsql.py: the pair's statement log as records, and main's kept-count worker (#10660) in it by
# the text of the worker's own SQL (refs/kept_counts_worker.go at f92bfee3), never by backend: the
# worker takes its connections from the server's shared pool, so a backend that ran its SQL also
# serves requests. The log has no database column, so the head's worker and main's are not apart.
cat > "$W/keptsql.py" << 'PY'
import datetime as dt, re
HEAD = re.compile(r"^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+) UTC \[(\d+)\] (\w+):  ")
STMT = re.compile(r"duration: ([0-9.]+) ms  (statement|execute [^:]*|parse [^:]*|bind [^:]*): (.*)", re.S)
# (name, text after whitespace is collapsed, whether the whole text must match or only its start)
WORKER = (
    ("targets", "with targets (to_kind, to_id) as (", False),
    ("pending_read", "select id, kind, key from backlink_pending order by id limit $1", True),
    ("pending_delete", "delete from backlink_pending where id = any($1)", True),
    ("marks_read", "select m.target_id from ( select distinct target_id from backlink_marks where target_kind = 'ask'", False),
    ("lock", "select pg_try_advisory_xact_lock(hashtext('backlink_counts'), 0)", True),
    ("setting", "set local dispatch.backlink_counts_worker = 'on'", True),
)
NAMES = [w[0] for w in WORKER] + ["notify"]
# Other code sends the same notify text on its own channels; only the parameters name the worker's.
NOTIFY = "select pg_notify($1, '')"
NOTIFY_PARAM = re.compile(r"\$1 = 'dispatch_backlink_marks'")
def records(path):
    """[end time, pid, level, text, detail]: each record with its continuation lines, and the
    DETAIL record that follows a statement on its backend (its parameters) taken into it."""
    out = []
    for line in open(path, errors="replace"):
        m = HEAD.match(line)
        if m:
            t = dt.datetime.fromisoformat(m.group(1) + "+00:00").timestamp()
            out.append([t, m.group(2), m.group(3), line[m.end():].rstrip("\n"), ""])
        elif out:
            out[-1][3] += "\n" + line.rstrip("\n")
    joined = []
    for r in out:
        if r[2] == "DETAIL" and joined and joined[-1][1] == r[1] and joined[-1][2] == "LOG" and STMT.match(joined[-1][3]):
            joined[-1][4] = r[3]
            continue
        joined.append(r)
    return joined
def statements(recs):
    """(start, end, pid, ms, step, text, detail) for each logged step: statement, execute, parse, bind."""
    out = []
    for t, pid, level, text, detail in recs:
        m = STMT.match(text) if level == "LOG" else None
        if m:
            ms = float(m.group(1))
            out.append((t - ms / 1000, t, pid, ms, m.group(2).split(" ", 1)[0], " ".join(m.group(3).split()), detail))
    return out
def worker_text(s):
    low = s[5].lower()
    for name, text, whole in WORKER:
        if (low == text) if whole else low.startswith(text):
            return name
    if low == NOTIFY and NOTIFY_PARAM.search(s[6]):
        return "notify"
    return None
# The count's own worker (refs/backlink_worker.go, backlink_fill.go and backlink_sweep.go at
# f92bfee3) names its tables and functions issue_backlink_*, its definitions lock
# dispatch-backlink-definitions and its fill slots ':reserve' and ':gate', and sets
# max_parallel_workers_per_gather; a request that reads a stored count names issue_backlink_counts
# too, so the backend tells the two apart.
COUNT = re.compile(r"issue_backlink_|dispatch-backlink|':reserve'|':gate'|^set local max_parallel_workers_per_gather = 0$")
def kind_of(s):
    name = worker_text(s)
    return f"kept-worker:{name}" if name else ("count" if COUNT.search(s[5].lower()) else "other")
def transactions(stmts, namer=worker_text):
    """(start, end, pid, names namer gives its statements, statements) for each BEGIN to COMMIT or
    ROLLBACK on one backend; with worker_text, a worker transaction is one whose names are not empty."""
    txs, opened = [], {}
    for s in sorted(stmts, key=lambda s: s[1]):
        if s[4] not in ("statement", "execute"):
            continue
        word = s[5].lower()
        if word.startswith("begin") or word.startswith("start transaction"):
            opened[s[2]] = [s[0], set(), 0]
            continue
        cur = opened.get(s[2])
        if cur is None:
            continue
        cur[2] += 1
        name = namer(s)
        if name:
            cur[1].add(name)
        if word.startswith("commit") or word.startswith("rollback"):
            txs.append((cur[0], s[1], s[2], sorted(cur[1]), cur[2]))
            del opened[s[2]]
    return txs
def iso(t):
    return dt.datetime.fromtimestamp(t, dt.timezone.utc).strftime("%H:%M:%S.%f")[:-3]
PY
# keptworker.py <label> <connlog> <prefix> <side>=<windows.jsonl>..., run once after the pair:
# the worker's statements (keptsql.py) in the pair's statement log, both servers together, with
# their calls, mean and max by text (executes and simple statements; the parse and bind steps of
# the same texts apart), and each worker transaction of 100 ms or more with the timed runs (paired
# and spread) whose save window, from savepid.py, it overlaps. No request statement is printed.
cat > "$W/keptworker.py" << 'PY'
import collections, json, sys
from keptsql import NAMES, iso, records, statements, transactions, worker_text
label, pglog_path, prefix = sys.argv[1:4]
stmts = statements(records(pglog_path))
calls, steps = collections.defaultdict(list), []
for s in stmts:
    name = worker_text(s)
    if name:
        (calls[name] if s[4] in ("statement", "execute") else steps).append(s[3])
txs = [t for t in transactions(stmts) if t[3]]
windows = []
for arg in sys.argv[4:]:
    side, path = arg.split("=", 1)
    try:
        lines = open(path, errors="replace").readlines()
    except FileNotFoundError:
        continue
    for line in lines:
        w = json.loads(line)
        if w.get("set") != "warm":
            windows.append((side, w.get("set"), w.get("run"), w["start"], w["end"]))
def stat(v):
    return f"n={len(v)} mean_ms={sum(v) / len(v):.3f} max_ms={max(v):.3f}" if v else "n=0"
every = [ms for v in calls.values() for ms in v]
long = [t for t in txs if (t[1] - t[0]) * 1000 >= 100]
print(f"{prefix}-KEPTW {label} servers=head+main (the statement log has no database column: no split) worker_calls {stat(every)} | "
      + ("; ".join(f"{n} {stat(calls[n])}" for n in NAMES if calls[n]) or "no worker text")
      + f" | parse_bind_steps {stat(steps)} | worker_transactions={len(txs)} "
      f"longest_ms={max(((t[1] - t[0]) * 1000 for t in txs), default=0):.1f} at_least_100ms={len(long)} timed_windows={len(windows)}")
for t in long:
    hit = [f"{w[0]} {w[1]} run={w[2]}" for w in windows if w[3] < t[1] and w[4] > t[0]]
    print(f"{prefix}-KEPTW-TX {label} pid={t[2]} ms={(t[1] - t[0]) * 1000:.1f} begin={iso(t[0])} statements={t[4]} "
          f"worker_texts={','.join(t[3])} timed_windows={'; '.join(hit) or 'none'}")
PY
# slowrun.py <label> <side> <pairs.txt> <windows.jsonl> <connlog> <prefix>, run after the pair:
# for each run of the side whose click, or one of R43's limits, goes over 200 ms (warm-ups
# included), the save's own statements (its backend's steps inside the save's window) with start
# offset and duration, every Postgres line in the run's window that is no statement (lock waits,
# autovacuum, checkpoints, errors), the worker's statements and transactions in it, and for each gap
# of 20 ms or more in the save's own steps every step of any backend that overlaps the gap, labelled
# save, kept-worker, count or other (keptsql.py), and every transaction open across it. The run's
# window starts at the click, placed at the save's server start less the save request's offset from
# the click in the page's record, and runs for the click time; offsets are ms from that start.
cat > "$W/slowrun.py" << 'PY'
import collections, json, re, sys
from keptsql import STMT, iso, kind_of, records, statements, transactions, worker_text
label, side, pairs_path, windows_path, pglog_path, prefix = sys.argv[1:7]
slow = []
for line in open(pairs_path, errors="replace"):
    parts = line.rstrip("\n").split(" | ", 2)
    if len(parts) < 3 or parts[0] != label or parts[1] != side:
        continue
    r = json.loads(parts[2])
    if r.get("limits"):
        over = [f"{k}={v}" for k, v in r["limits"].items() if v is not None and v > 200]
    else:
        over = [f"click={r['elapsed_ms']}"] if r.get("elapsed_ms") is not None and r["elapsed_ms"] > 200 else []
    if over:
        slow.append((r, over))
if not slow:
    sys.exit(0)
wins = {}
try:
    for line in open(windows_path, errors="replace"):
        w = json.loads(line)
        wins[w["run"]] = w
except FileNotFoundError:
    pass
recs = records(pglog_path)
stmts = statements(recs)
txs = [t for t in transactions(stmts) if t[3]]
every_tx = transactions(stmts, namer=lambda s: None if kind_of(s) == "other" else kind_of(s))
for r, over in slow:
    run = r.get("run")
    w = wins.get(run)
    if w is None:
        print(f"{prefix}-SLOWRUN {label} {side} set={r.get('set')} run={run} {' '.join(over)} | no save window (savepid.py named no access line)")
        continue
    m = re.match(r"(\S+) (\S+) ", next(iter(r.get("save_writes") or []), ""))
    off = None
    for q in r.get("requests") or []:
        qm = re.match(r"(\S+) (\S+) \+([0-9.]+)ms", q)
        if m and qm and qm.group(1) == m.group(1) and qm.group(2) == m.group(2):
            off = float(qm.group(3))
            break
    lo = w["start"] - (off or 0) / 1000
    hi = max(lo + float(r.get("elapsed_ms") or 0) / 1000, w["end"])
    def at(t):
        return f"{(t - lo) * 1000:+.1f}"
    print(f"{prefix}-SLOWRUN {label} {side} set={r.get('set')} run={run} turn={r.get('turn')} {' '.join(over)} save_ms={r.get('save_ms')} "
          f"pid={w['pid']} first={'yes' if w.get('first') else 'no'} db_calls={w.get('calls')} click_at={iso(lo)} "
          f"save_window={at(w['start'])}..{at(w['end'])} click_placed={'by the save request offset +%gms' % off if off is not None else 'at the save start'}")
    own = [s for s in stmts if s[2] == str(w["pid"]) and s[1] >= w["start"] and s[0] <= w["end"]]
    for s in own[:400]:
        print(f"{prefix}-SLOWRUN-STMT {label} {side} run={run} {at(s[0])} {s[3]:.3f}ms {s[4]} {s[5][:160]}")
    if len(own) > 400:
        print(f"{prefix}-SLOWRUN-STMT {label} {side} run={run} and {len(own) - 400} more")
    other = [x for x in recs if lo <= x[0] <= hi and not (x[2] == "LOG" and STMT.match(x[3])) and not x[3].startswith("duration: ")]
    for t, pid, level, text, _ in other[:60]:
        print(f"{prefix}-SLOWRUN-PG {label} {side} run={run} {at(t)} pid={pid} {level}: {' '.join(text.split())[:300]}")
    print(f"{prefix}-SLOWRUN-PG {label} {side} run={run} lines={len(other)}")
    for s in stmts:
        if s[0] < hi and s[1] > lo and worker_text(s):
            print(f"{prefix}-SLOWRUN-WORKER {label} {side} run={run} {at(s[0])} {s[3]:.3f}ms pid={s[2]} {s[4]} {worker_text(s)}")
    for t in txs:
        if t[0] < hi and t[1] > lo:
            print(f"{prefix}-SLOWRUN-WORKER-TX {label} {side} run={run} {at(t[0])} {(t[1] - t[0]) * 1000:.1f}ms pid={t[2]} {','.join(t[3])}")
    # Each gap of 20 ms or more in the save's own steps, the window's ends included, with every
    # step of any backend whose run (its end less its duration, to its end) overlaps the gap, and
    # every transaction open across it.
    gaps, edge = [], w["start"]
    for a, b in sorted((s[0], s[1]) for s in own):
        if a - edge >= 0.020:
            gaps.append((edge, a))
        edge = max(edge, b)
    if w["end"] - edge >= 0.020:
        gaps.append((edge, w["end"]))
    for g0, g1 in gaps:
        inside = [s for s in stmts if s[0] < g1 and s[1] > g0]
        held = [t for t in every_tx if t[0] < g1 and t[1] > g0]
        who = lambda s: "save" if s[2] == str(w["pid"]) else kind_of(s)
        kinds = collections.Counter(who(s).split(":")[0] for s in inside)
        print(f"{prefix}-SLOWRUN-GAP {label} {side} run={run} {at(g0)}..{at(g1)} ms={(g1 - g0) * 1000:.1f} "
              f"steps={len(inside)} {dict(sorted(kinds.items()))} transactions_open={len(held)}")
        for s in inside[:150]:
            print(f"{prefix}-SLOWRUN-GAP-STMT {label} {side} run={run} {at(s[0])}..{at(s[1])} {s[3]:.3f}ms pid={s[2]} {s[4]} {who(s)} {s[5][:120]}")
        if len(inside) > 150:
            print(f"{prefix}-SLOWRUN-GAP-STMT {label} {side} run={run} and {len(inside) - 150} more")
        for t in held[:60]:
            print(f"{prefix}-SLOWRUN-GAP-TX {label} {side} run={run} {at(t[0])}..{at(t[1])} {(t[1] - t[0]) * 1000:.1f}ms "
                  f"pid={t[2]} statements={t[4]} texts={','.join(t[3]) or '-'}")
PY
# firstcall.py <label> <side> <windows.jsonl> <connlog> <trigger map> <prefix>, run after the
# pair has ended: for each save that savepid.py names its connection's first (warm-up runs
# included), the mark functions (issue_backlink_mark_*, from the side's catalog: table|function)
# whose tables that connection first writes inside the save's window, those whose tables it wrote
# before it, and main's kept-count worker's statements and open transactions in that window, by
# the worker's SQL text and both servers together (keptsql.py). Only top-level statements are
# logged, so a function counts as called where a logged statement writes its table: that is read
# from the SQL, not observed inside the backend.
cat > "$W/firstcall.py" << 'PY'
import collections, datetime as dt, json, keptsql, re, sys
label, side, windows_path, pglog_path, trig_path, prefix = sys.argv[1:7]
head = re.compile(r"^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+) UTC \[(\d+)\] ")
stmt = re.compile(r"LOG:  duration: ([0-9.]+) ms  (?:statement|execute [^:]*): (.*)", re.S)
records, cur = [], None
for line in open(pglog_path, errors="replace"):
    m = head.match(line)
    if m:
        cur = [m.group(1), m.group(2), line[m.end():]]
        records.append(cur)
    elif cur is not None:
        cur[2] += line
stmts = []
for t, pid, rest in records:
    m = stmt.match(rest)
    if m:
        end = dt.datetime.fromisoformat(t + "+00:00").timestamp()
        stmts.append((end - float(m.group(1)) / 1000, end, pid, float(m.group(1)), m.group(2)))
stmts.sort()
fns = collections.defaultdict(set)
for line in open(trig_path, errors="replace"):
    if "|" in line:
        table, fn = line.strip().split("|", 1)
        fns[table].add(fn)
write = re.compile(r'\b(?:insert\s+into|update|delete\s+from)\s+(?:only\s+)?(?:"?public"?\.)?"?(\w+)"?', re.I)
def fired(s):
    return {fn for table in write.findall(s[4]) for fn in fns.get(table.lower(), ())}
steps = keptsql.statements(keptsql.records(pglog_path))
work = [s for s in steps if s[4] in ("statement", "execute") and keptsql.worker_text(s)]
txs = [t for t in keptsql.transactions(steps) if t[3]]
nfns = len({fn for v in fns.values() for fn in v})
for line in open(windows_path, errors="replace"):
    w = json.loads(line)
    if not w.get("first"):
        continue
    lo, hi, pid = w["start"], w["end"], str(w["pid"])
    mine = [s for s in stmts if s[2] == pid]
    before = set().union(*(fired(s) for s in mine if s[1] < lo))
    inside = set().union(*(fired(s) for s in mine if s[0] <= hi and s[1] >= lo))
    age = lo - mine[0][0] if mine else None
    hits = [s for s in work if s[0] < hi and s[1] > lo]
    held = [t for t in txs if t[0] < hi and t[1] > lo]
    print(f"{prefix}-FIRSTCALL {label} {side} set={w.get('set')} run={w.get('run')} save_ms={w.get('save_ms')} pid={pid} "
          f"connection_age_s={'-' if age is None else f'{age:.2f}'} earlier_statements={sum(1 for s in mine if s[1] < lo)} "
          f"mark_functions={nfns} | first here: {sorted(inside - before) or '-'} | earlier: {sorted(before) or '-'} "
          f"| kept-worker: statements={len(hits)} ms={sum(min(s[1], hi) - max(s[0], lo) for s in hits) * 1000:.2f} "
          f"transactions_open={len(held)}")
PY

# ---- the save trace (diagnostic only) ----------------------------------------------------------
# For each timed save, every statement its backend logged inside the save's window, in order: the
# top-level statements (log_min_duration_statement: parse, bind, execute, simple statements such as
# begin and commit) and each statement auto_explain logged, with its triggers' calls. Times are ms
# from the window's start, each entry's start being its end less its duration. Statement texts,
# whitespace collapsed, are printed once per side as numbered keys. The reader takes the save's own
# calls (the access line's db_calls, ending at its commit) from these, so a statement another
# request ran on the same backend after the save released it stays apart.
# The focus log a failing focusThePage prints (e2e/focus-log.ts), each stack frame mapped to its
# source file and line by the web build's source maps (dist/source-maps/<chunk>.js.map).
cat > "$W/focusmap.py" << 'PY'
import json, os, re, sys
label, pwlog, dist, prefix = sys.argv[1:5]
B64 = {c: i for i, c in enumerate("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/")}
def vlq(seg):
    out, shift, value = [], 0, 0
    for ch in seg:
        d = B64[ch]
        value += (d & 31) << shift
        if d & 32:
            shift += 5
        else:
            out.append(-(value >> 1) if value & 1 else value >> 1)
            shift, value = 0, 0
    return out
maps = {}
def load(chunk):
    if chunk in maps:
        return maps[chunk]
    m = None
    for path in (os.path.join(dist, "source-maps", chunk + ".map"), os.path.join(dist, "assets", chunk + ".map")):
        if os.path.exists(path):
            raw = json.load(open(path))
            lines, src, ol, oc, nm = [], 0, 0, 0, 0
            for line in raw["mappings"].split(";"):
                col, segs = 0, []
                for seg in filter(None, line.split(",")):
                    v = vlq(seg)
                    col += v[0]
                    if len(v) >= 4:
                        src += v[1]; ol += v[2]; oc += v[3]
                        name = None
                        if len(v) >= 5:
                            nm += v[4]; name = nm
                        segs.append((col, src, ol, name))
                lines.append(segs)
            m = (lines, raw.get("sources", []), raw.get("names", []))
            break
    maps[chunk] = m
    return m
frame_re = re.compile(r"(?:at (\S+) \()?[a-z]+://[^/\s]+/assets/([\w.\-]+\.js):(\d+):(\d+)")
def where(frame):
    f = frame_re.search(frame)
    if f is None:
        return None
    fn, chunk, line, col = f.group(1), f.group(2), int(f.group(3)), int(f.group(4))
    m = load(chunk)
    if m is None or line - 1 >= len(m[0]):
        return f"{chunk}:{line}:{col}(no map)"
    best = None
    for seg in m[0][line - 1]:
        if seg[0] <= col - 1:
            best = seg
        else:
            break
    if best is None:
        return f"{chunk}:{line}:{col}(unmapped)"
    name = m[2][best[3]] if best[3] is not None and best[3] < len(m[2]) else (fn or "")
    return f"{m[1][best[1]].replace('packages/dispatch/web/src/', '')}:{best[2] + 1}({name})"
for raw in open(pwlog, encoding="utf-8", errors="replace"):
    if '"check":"focus-log"' not in raw:
        continue
    record = json.loads(raw[raw.index("{"):])
    print(f"{prefix}-FOCUS {label} {record.get('side')} holder={record.get('holder')} href={record.get('href')} events={len(record.get('events', []))}")
    for e in record.get("events", []):
        frames = [w for w in (where(fr) for fr in e.get("stack", "").split(" | ")) if w is not None]
        facts = " ".join(f"{k}={e[k]}" for k in ("target", "related", "active") if e.get(k) is not None)
        print(f"{prefix}-FOCUS-EVENT {label} {record.get('side')} t={e.get('t')} {e.get('type')} {facts} | {' < '.join(frames[:8])}")
PY

cat > "$W/savetrace.py" << 'PY'
import collections, datetime as dt, json, re, sys
label, side, windows_path, pglog_path, prefix = sys.argv[1:6]
saves = [json.loads(line) for line in open(windows_path, encoding="utf-8")]
timed = [s for s in saves if s["set"] == "paired"]
by_pid = collections.defaultdict(list)
for s in timed:
    s["entries"] = []
    by_pid[s["pid"]].append(s)
head = re.compile(r"^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+) UTC \[(\d+)\] (\w+):  (.*)$")
duration = re.compile(r"duration: ([0-9.]+) ms  (.*)$", re.S)
keys = {}
def key(sql):
    text = re.sub(r"\s+", " ", sql).strip()[:300]
    if text not in keys:
        keys[text] = len(keys)
        print(f"{prefix}-TRACE-KEY {label} {side} {keys[text]} {text}")
    return keys[text]
def finish(entry):
    if entry is None:
        return
    stamp, pid, level, text = entry
    if level != "LOG" or pid not in by_pid:
        return
    end = dt.datetime.fromisoformat(stamp + "+00:00").timestamp()
    save = next((s for s in by_pid[pid] if s["start"] <= end <= s["end"]), None)
    m = duration.match(text)
    if save is None or m is None:
        return
    ms, rest = float(m.group(1)), m.group(2)
    t1 = round((end - save["start"]) * 1000, 3)
    if rest.startswith("plan:"):
        try:
            plan = json.loads(rest[len("plan:"):])
        except ValueError:
            save["entries"].append([round(t1 - ms, 3), t1, ms, "plan", "unparsed", None, []])
            return
        fired = [[t.get("Relation"), t.get("Trigger Name"), t.get("Calls")] for t in plan.get("Triggers", [])]
        save["entries"].append([round(t1 - ms, 3), t1, ms, "plan", "plan", key(plan.get("Query Text", "")), fired])
        return
    kind, _, sql = rest.partition(": ")
    save["entries"].append([round(t1 - ms, 3), t1, ms, "top", kind.split(" ", 1)[0], key(sql), []])
entry = None
for line in open(pglog_path, encoding="utf-8", errors="replace"):
    line = line.rstrip("\n")
    m = head.match(line)
    if m:
        finish(entry)
        entry = [m.group(1), m.group(2), m.group(3), m.group(4)]
    elif entry is not None:
        entry[3] += "\n" + (line[1:] if line.startswith("\t") else line)
finish(entry)
for s in timed:
    record = {"run": s["run"], "turn": s["turn"], "pid": s["pid"], "first": s["first"], "save_ms": s["save_ms"],
              "access": {"el": s["el"], "db": s["db"], "calls": s["calls"]}, "entries": s["entries"]}
    print(f"{prefix}-TRACE {label} {side} {json.dumps(record, sort_keys=True)}")
PY

# ---- pairs, groups, rows -----------------------------------------------------------------------
: > "$W/pairs.txt"
schedule() {
  case $1 in
    # c-page's: the head warms up alone (45 runs), main warms up (5), main's two sets against
    # itself each beside 20 more head warm-ups, then head and main in turns, 20 runs each.
    # cpage<N> runs N paired turns instead, for the status move, whose mark time v24 takes over
    # its first 20 paired runs that are not a first save on their connection.
    cpage | cpage[0-9]*)
      local paired=${1#cpage}
      for _ in $(seq 45); do echo "head warm"; done
      for _ in $(seq 5); do echo "main warm"; done
      for s in spread-1 spread-2; do
        for _ in $(seq 20); do
          echo "head warm"
          echo "main $s"
        done
      done
      for _ in $(seq "${paired:-20}"); do
        echo "head paired"
        echo "main paired"
      done
      ;;
    # headonly<N> runs N timed runs instead, for a control that v24 reads over 20 runs that are
    # not a first save on their connection.
    headonly | headonly[0-9]*)
      local timed=${1#headonly}
      for _ in 1 2 3; do echo "head warm"; done
      for _ in $(seq "${timed:-20}"); do echo "head paired"; done
      ;;
    # headwarm<W>_<T> warms the head for W runs and times T paired runs (for complete-sample
    # head-only status-move controls that need 20 non-first-save timed runs in one Job).
    headwarm[0-9]*_[0-9]*)
      local rest=${1#headwarm}
      local w=${rest%%_*} t=${rest#*_}
      for _ in $(seq "$w"); do echo "head warm"; done
      for _ in $(seq "$t"); do echo "head paired"; done
      ;;
    *) fail "no schedule $1" ;;
  esac
}
side() {
  local dir=$1 name=$2 db=$3 project=$4 title=$5
  shift 5
  local logs=$dir/logs-$name
  mkdir -p "$logs"
  (cd "$HEAD_ROOT/packages/dispatch" && frozen_browser_run env DISPATCH_E2E_CORPUS=1 DATABASE_URL="$(PGURL "$db")" \
    DISPATCH_E2E_PROCESSES=1 DISPATCH_E2E_LOG_DIR="$logs" DISPATCH_E2E_SERVER_LOG="$logs/dispatch.log" \
    DISPATCH_E2E_TURNS="$dir" DISPATCH_E2E_TURN_SIDE="$name" CI=1 DISPATCH_E2E_REQUEST_WINDOW_MS="$REQUEST_WINDOW_MS" \
    DISPATCH_E2E_SERVER_TEST_ENV="DISPATCH_TEST_EDIT_NOTICE_QUIET=6h" "$@" \
    bunx playwright test --config e2e/playwright.config.ts "$SPEC_AWAITED" --project="$project" \
    --grep "$title" --workers=1 --retries=0 --reporter=line --output "$dir/pw-$name") > "$logs/pw.log" 2>&1
}
pair() {
  local label=$1 act=$2 project=$3 server=$4 sched=$5 flags=$6 dir db_h db_m hs=0 ms=0 started=$SECONDS
  dir=$W/turns/$label
  mkdir -p "$dir"
  schedule "$sched" > "$dir/schedule"
  echo 0 > "$dir/turn"
  local title
  title="$(rx "$act") @corpus"
  db_h=p_${label}_h
  db_m=p_${label}_m
  clone "${TEMPLATE[$server]}" "$db_h"
  local with_main=0
  if grep -q '^main ' "$dir/schedule"; then
    with_main=1
    clone corpus "$db_m"
  fi
  # Each side's statements with their backends, for the first-save reader.
  q postgres "alter database $db_h set log_min_duration_statement = 0" > /dev/null
  [ "$with_main" = 0 ] || q postgres "alter database $db_m set log_min_duration_statement = 0" > /dev/null
  local head_env=(DISPATCH_E2E_SERVER_BIN="${SERVER_BIN[$server]}") both_env=() flag trace=0
  for flag in $flags; do
    case $flag in
      MARK_STATS)
        q postgres "alter database $db_h set track_functions = 'pl'" > /dev/null
        head_env+=(DISPATCH_E2E_MARK_STATS=1 DISPATCH_E2E_BASE_CATALOG="$W/base-catalog.json")
        ;;
      DIAGNOSTIC_ACCEPT_PRE_DROP)
        head_env+=(DISPATCH_E2E_DIAGNOSTIC_ACCEPT_PRE_DROP=1)
        ;;
      WEB=*) head_env+=(DISPATCH_E2E_SERVER_WEB_DIST="${WEB_DIST[${flag#WEB=}]}" DISPATCH_E2E_SERVER_WEB_SRC="${WEB_SRC[${flag#WEB=}]}") ;;
      # Each statement of each save, nested ones inside the triggers included, in the server log
      # with its backend; the servers keep idle connections, so the statistics waits leave every
      # timed save on a warm connection.
      TRACE)
        local tdb
        for tdb in "$db_h" "$db_m"; do
          q postgres "load 'auto_explain';
            alter database $tdb set session_preload_libraries = 'auto_explain';
            alter database $tdb set auto_explain.log_min_duration = 0;
            alter database $tdb set auto_explain.log_nested_statements = on;
            alter database $tdb set auto_explain.log_analyze = on;
            alter database $tdb set auto_explain.log_timing = off;
            alter database $tdb set auto_explain.log_triggers = on;
            alter database $tdb set auto_explain.log_format = json" > /dev/null || fail "auto_explain settings for $tdb"
        done
        both_env+=(DISPATCH_TEST_POOL_IDLE=)
        trace=1
        ;;
      SETTLE=*) both_env+=(DISPATCH_TEST_SETTLE_DELAY="${flag#SETTLE=}") ;;
      *) fail "no flag $flag" ;;
    esac
  done
  local pgoff
  pgoff=$(stat -c %s "$W/pg.log")
  # Both servers, their workers, this Postgres and the browser run in the test container and share
  # its one CPU limit, so its cgroup's throttling counters around the pair show whether that limit
  # stalled any of them. Reads only.
  cat /sys/fs/cgroup/cpu.stat > "$dir/cpustat-start" 2> /dev/null || : > "$dir/cpustat-start"
  say "PAIR-START $label act=$act project=$project server=$server schedule=$sched flags=$flags"
  side "$dir" head "$db_h" "$project" "$title" "${head_env[@]}" "${both_env[@]}" &
  local hp=$! mp=
  if [ "$with_main" = 1 ]; then
    side "$dir" main "$db_m" "$project" "$title" DISPATCH_E2E_CORPUS_MAIN=1 "${both_env[@]}" \
      DISPATCH_E2E_SERVER_BIN="$W/dispatch-base" DISPATCH_E2E_SERVER_WEB_DIST="${WEB_DIST[base]}" \
      DISPATCH_E2E_SERVER_WEB_SRC="${WEB_SRC[base]}" &
    mp=$!
  fi
  wait "$hp" || hs=$?
  [ -z "$mp" ] || wait "$mp" || ms=$?
  cat /sys/fs/cgroup/cpu.stat > "$dir/cpustat-end" 2> /dev/null || : > "$dir/cpustat-end"
  say "CPUSTAT $label cgroup=/sys/fs/cgroup cpu.max=$(cat /sys/fs/cgroup/cpu.max 2> /dev/null) $(awk 'NR == FNR { a[$1] = $2; next } { printf "%s=%s(+%s) ", $1, $2, $2 - a[$1] }' "$dir/cpustat-start" "$dir/cpustat-end")"
  tail -c +$((pgoff + 1)) "$W/pg.log" > "$W/connlog-$label.txt"
  : > "$W/pg.log"
  local name st sdb
  for name in head main; do
    [ -f "$dir/logs-$name/pw.log" ] || continue
    st=$hs
    [ "$name" = main ] && st=$ms
    say "PAIR $name:$label status=$st seconds=$((SECONDS - started)) [$(grep -E '^\s+[0-9]+ (passed|failed|flaky|skipped|did not run)' "$dir/logs-$name/pw.log" | tr -s ' ' | paste -sd',')]"
    # The harness's own reading after this side's server booted (e2e/kept-settle.ts): the ask kept
    # count's state at the side's first request.
    grep -hE 'e2e/kept-settle\.ts: KEPT-SETTLE' "$dir/logs-$name/pw.log" | cut -c1-600 | sed "s|^|$P-PAIR-KEPT $name:$label \| |"
    if [ "$st" != 0 ]; then
      grep -vE '^\s+at |^\s*$|"check":"c-page' "$dir/logs-$name/pw.log" | head -120 | cut -c1-600 | sed "s|^|$P-G $name:$label \| |"
    fi
    grep -hE '"check":"c-page:awaited-save"' "$dir/logs-$name/pw.log" | sed "s/^/$label | $name | /" >> "$W/pairs.txt"
    grep -hE '"check":"c-page:awaited-save"' "$dir/logs-$name/pw.log" | sed "s/^/$P-PAIRJSON $label | $name | /"
    grep -hE '"check":"c-page:catalog-difference"' "$dir/logs-$name/pw.log" | head -1 | cut -c1-4000 | sed "s/^/$P-DIFF-RECORD $label | /"
    grep -hE '"check":"diagnostic-only:accept-' "$dir/logs-$name/pw.log" \
      | sed "s/^/$P-DIAGNOSTIC-ONLY $label $name /"
    grep 'msg="dispatch: request"' "$dir/logs-$name/dispatch.log" 2> /dev/null | grep -E ' status=(499|5[0-9][0-9]) ' \
      | cut -c1-400 | sed "s|^|$P-FAILED-REQUEST $name:$label \| |"
    python3 "$W/savepid.py" "$label" "$name" "$W/pairs.txt" "$dir/logs-$name/dispatch.log" "$W/connlog-$label.txt" "$P" "$dir/windows-$name.jsonl"
    sdb=$db_h
    [ "$name" = head ] || sdb=$db_m
    q "$sdb" "select c.relname || '|' || p.proname from pg_trigger t join pg_class c on c.oid = t.tgrelid
      join pg_proc p on p.oid = t.tgfoid where not t.tgisinternal and p.proname like 'issue\_backlink\_mark\_%'" \
      > "$W/marktrig-$name.txt" 2>&1 || true
    python3 "$W/firstcall.py" "$label" "$name" "$dir/windows-$name.jsonl" "$W/connlog-$label.txt" "$W/marktrig-$name.txt" "$P"
    python3 "$W/slowrun.py" "$label" "$name" "$W/pairs.txt" "$dir/windows-$name.jsonl" "$W/connlog-$label.txt" "$P"
    if [ "$name" = main ] || [[ " $flags " == *" WEB=base "* ]]; then fdist=${WEB_DIST[base]}; else fdist=${WEB_DIST[head]}; fi
    python3 "$W/focusmap.py" "$label" "$dir/logs-$name/pw.log" "$fdist" "$P"
    [ "$trace" = 0 ] || python3 "$W/savetrace.py" "$label" "$name" "$dir/windows-$name.jsonl" "$W/connlog-$label.txt" "$P"
  done
  python3 "$W/keptworker.py" "$label" "$W/connlog-$label.txt" "$P" "head=$dir/windows-head.jsonl" "main=$dir/windows-main.jsonl"
  case "$label" in
    *ctl10*) grep -a "zz_ctl10 first call" "$W/connlog-$label.txt" | sed "s/^/$P-CTL10-PAID $label /" ;;
  esac
  rm -f "$W/connlog-$label.txt"
  drains after-runs "$db_h"
  [ "$with_main" = 0 ] || drains after-runs "$db_m"
  for db in "$db_h" "$db_m"; do dropdb_ "$db"; done
}
# group <label> <spec> <title> <project> <template> <server> [VAR=value...]: one Playwright
# invocation of the spec's rows matching the title over a fresh clone of the template.
group() {
  local label=$1 spec=$2 title=$3 project=$4 tmpl=$5 server=$6 db logs started=$SECONDS status=0
  shift 6
  db=g_${label}
  logs=$W/glogs/$label
  mkdir -p "$logs"
  clone "$tmpl" "$db"
  kept_settled "group-$label" "$db" 600
  local web=()
  [ "$server" = base ] && web=(DISPATCH_E2E_SERVER_WEB_DIST="${WEB_DIST[base]}")
  (cd "$HEAD_ROOT/packages/dispatch" && frozen_browser_run env DISPATCH_E2E_CORPUS=1 DATABASE_URL="$(PGURL "$db")" \
    DISPATCH_E2E_PROCESSES=1 DISPATCH_E2E_LOG_DIR="$logs" DISPATCH_E2E_SERVER_LOG="$logs/dispatch.log" \
    DISPATCH_E2E_SERVER_BIN="${SERVER_BIN[$server]}" CI=1 "${web[@]}" "$@" \
    bunx playwright test --config e2e/playwright.config.ts "$spec" --project="$project" \
    --grep "$(rx "$title")" --workers=1 --retries=0 --reporter=line --output "$logs/out") > "$logs/pw.log" 2>&1 || status=$?
  say "GROUP $label status=$status seconds=$((SECONDS - started)) project=$project server=$server template=$tmpl title=\"$title\" [$(grep -E '^\s+[0-9]+ (passed|failed|flaky|skipped|did not run)' "$logs/pw.log" | tr -s ' ' | paste -sd',')]"
  grep -hE 'e2e/kept-settle\.ts: KEPT-SETTLE' "$logs/pw.log" | cut -c1-600 | sed "s|^|$P-GROUP-KEPT $label \| |"
  grep -E '✓|✘|^\s+[0-9]+\) |Error|expect\(' "$logs/pw.log" | head -60 | cut -c1-500 | sed "s|^|$P-G $label \| |"
  grep -hE '"check":"c-page' "$logs/pw.log" | head -80 | cut -c1-4000 | sed "s|^|$P-R $label \| |"
  if [ "$status" != 0 ]; then
    grep -vE '^\s+at |^\s*$' "$logs/pw.log" | head -160 | cut -c1-500 | sed "s|^|$P-GF $label \| |"
  fi
  drains after-runs "$db"
  dropdb_ "$db"
}
# row <label> <web>: task 3's browser row in an invocation of its own over an empty database of its
# own, which the row's file resets before it.
row() {
  local label=$1 web=$2 logs=$W/glogs/$1 started=$SECONDS status=0
  mkdir -p "$logs"
  q postgres "create database r_$label" > /dev/null && q "r_$label" "create extension if not exists vector" > /dev/null || fail "row database"
  kept_settled "row-$label" "r_$label" 600
  (cd "$HEAD_ROOT/packages/dispatch" && frozen_browser_run env DATABASE_URL="$(PGURL "r_$label")" DISPATCH_E2E_LOG_DIR="$logs" CI=1 \
    DISPATCH_E2E_SERVER_BIN="$W/dispatch-head" DISPATCH_E2E_SERVER_WEB_DIST="${WEB_DIST[$web]}" \
    bunx playwright test --config e2e/playwright.config.ts e2e/backlink-count-first-drawing.e2e.ts --project=chromium \
    --workers=1 --retries=0 --reporter=line --output "$logs/out") > "$logs/pw.log" 2>&1 || status=$?
  say "ROW $label web=$web status=$status seconds=$((SECONDS - started)) [$(grep -E '^\s+[0-9]+ (passed|failed|flaky|skipped|did not run)' "$logs/pw.log" | tr -s ' ' | paste -sd',')]"
  grep -vE '^\s+at |^\s*$' "$logs/pw.log" | head -80 | cut -c1-500 | sed "s|^|$P-RW $label \| |"
  drains after-runs "r_$label"
  dropdb_ "r_$label"
}

while IFS='|' read -r kind a b c d e f g; do
  case $kind in
    pair) pair "$a" "$b" "$c" "$d" "$e" "$f" ;;
    group)
      # shellcheck disable=SC2086
      group "$a" "$b" "$c" "$d" "$e" "$f" $g
      ;;
    row) row "$a" "$b" ;;
    '') ;;
    *) fail "no plan kind $kind" ;;
  esac
done <<< "$PLAN"
say DONE
