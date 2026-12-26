# copy-templates-h6.sh (after copy-restore-serial.sh, replacing its build_copy_templates, and after
# kept-settle.sh): the copy restored from a dump that the server of an older base (DUMP_BASE)
# drained, at that base's newest migration (DUMP_SCHEMA), so each server applies its own pending
# migrations at its first start. Before any timed read the record shows main's change from
# DUMP_BASE to BASE in the paths that write what the copy holds or owes, the copy's gate, and for
# each server's first start the migrations it applied, the rows it and its settle wrote, every read
# of what the copy owed until it settled, the drain tables at the settle's start and end, and the ask
# kept count once settled. Lines start MAIN-CHANGE, BOOT, DRAIN and KEPT-SETTLED.
: "${DUMP_BASE:?DUMP_BASE names the base whose server drained the dump}"
: "${DUMP_SCHEMA:?DUMP_SCHEMA names the dump's newest migration}"
: "${BASE_NEWEST:?BASE_NEWEST names the base's newest migration}"

# Each path with why it is in the record: the code that writes the copy's derived state or decides
# what a server owes it, and what a server runs at its start.
MAIN_CHANGE_PATHS=(
  'packages/envoy/internal/dispatch/refs/|the count, the grammar and forms re-index, the excerpts, the block and comment windows, the item blocks'
  'packages/envoy/internal/dispatch/docs/block_index.go|the block-index worker of documents and the block grammar queue'
  'packages/envoy/internal/dispatch/docs/block_index_roll.go|the block index roll of document versions'
  'packages/envoy/internal/dispatch/docs/settlement.go|the settlement of document versions into the block index'
  'packages/envoy/internal/dispatch/docs/refs_forms.go|the forms re-index of documents'
  'packages/envoy/internal/dispatch/docs/reference_excerpts.go|the excerpts of mentions in documents'
  'packages/envoy/internal/dispatch/docs/ask_text.go|the text of asks taken from documents'
  'packages/envoy/internal/dispatch/docs/copied_asks.go|the asks copied between documents'
  'packages/envoy/internal/dispatch/pmdoc/question_blocks.go|the question blocks that refs.QuestionMap reads'
  'packages/envoy/internal/dispatch/pmdoc/manifest.go|the block types that wait on a person'
  'packages/envoy/internal/dispatch/store/search_items.go|the search queue and search fill'
  'packages/envoy/internal/dispatch/api/search_items.go|the search queue worker'
  'packages/envoy/internal/dispatch/api/search_bm25.go|the search index writes'
  'packages/envoy/internal/dispatch/api/leased_fill.go|the leased search and priority fills'
  'packages/envoy/internal/dispatch/store/priority_members_fill.go|the priority fill'
  'packages/envoy/cmd/dispatch/startup_store_loops.go|the loops that run these workers'
  'packages/envoy/cmd/dispatch/startup_database.go|the start: migrations and the start-up fills'
  'packages/envoy/internal/dispatch/store/migrations/|the migrations a first start applies'
  ':(glob)packages/envoy/internal/dispatch/store/*.go|the store code the workers and fills call (tests left out)'
)

main_change() {
  local entry paths=()
  git -C /work/base fetch -q --depth 1 https://github.com/cybermonklabs/legion "$DUMP_BASE" || fail "fetch $DUMP_BASE"
  for entry in "${MAIN_CHANGE_PATHS[@]}"; do
    paths+=("${entry%%|*}")
    say "MAIN-CHANGE path ${entry%%|*} why='${entry#*|}'"
  done
  paths+=(':(exclude,glob)**/*_test.go')
  say "MAIN-CHANGE git diff --stat $DUMP_BASE $BASE -- (the paths above, tests left out)"
  git -C /work/base diff --stat=200 "$DUMP_BASE" "$BASE" -- "${paths[@]}" | sed "s/^/$P-MAIN-CHANGE | /"
  [ "${PIPESTATUS[0]}" = 0 ] || fail "diff $DUMP_BASE $BASE"
}

# newest_migration <tree>: the newest migration of that tree's store.
newest_migration() {
  ls "$1/packages/envoy/internal/dispatch/store/migrations/" | sed -n 's/^\([0-9]\{14\}\)_.*\.up\.sql$/\1/p' | sort | tail -n 1
}

# table_writes <db>: each table's rows inserted, updated and deleted since the stats began.
table_writes() {
  q "$1" "select relname || ' ' || (n_tup_ins + n_tup_upd + n_tup_del) from pg_stat_user_tables order by relname"
}

# settle_traced <db> [fill]: settle's wait, with each read of what db owed written to
# /work/settle-<db>.trace and each read that found work printed (at most one a minute), so a start
# that drains real work is named with its time; reads owed_unversioned and the drain tables
# (drains) at its start and its end.
settle_traced() {
  local db=$1 calm=0 started=$SECONDS now ended last=-60 first_owing=none last_owing=none unversioned
  : > "/work/settle-$db.trace"
  owed_unversioned "$db" start
  unversioned=$OWED_UNVERSIONED
  drains settle-start "$db"
  for _ in $(seq 1 "${SETTLE_TRIES:-2400}"); do
    ended=1
    now=$(owed "$db") || fail "read what $db is owed"
    if [ "${2:-}" = fill ]; then
      ended=$(q "$db" "select count(*) from issue_backlink_count_definitions where fill_ended_at is not null")
    fi
    printf '%s %s %s fill_ended=%s\n' "$(date -u +%FT%T.%3NZ)" "$((SECONDS - started))" "$now" "$ended" >> "/work/settle-$db.trace"
    if ! owed_zero "$now"; then
      last_owing=$(date -u +%FT%T.%3NZ)
      [ "$first_owing" = none ] && first_owing=$last_owing
      [ $((SECONDS - last)) -lt 60 ] || { say "BOOT-OWED $db at=$last_owing seconds=$((SECONDS - started)) $now"; last=$SECONDS; }
    fi
    if owed_zero "$now" && [ "${ended:-0}" -ge 1 ]; then calm=$((calm + 1)); else calm=0; fi
    [ "$calm" -ge 3 ] && {
      owed_unversioned "$db" end "$unversioned"
      drains settle-end "$db"
      say "SETTLED $db seconds=$((SECONDS - started)) reads=$(wc -l < "/work/settle-$db.trace") first_owing=$first_owing last_owing=$last_owing"
      return 0
    }
    [ "${2:-}" = fill ] && [ $((SECONDS - started)) -ge 60 ] && [ $(((SECONDS - started) % 60)) -lt 5 ] &&
      say "SETTLE $db seconds=$((SECONDS - started)) $now fill_ended=$ended"
    sleep 5
  done
  owed_unversioned "$db" end "$unversioned"
  drains settle-end "$db"
  fail "settle $db ($(owed "$db"))"
}

# boot_settle <name> <binary> <db> <port> <want schema> [fill]: the server's first start on db and
# its settle, then its stay until the ask kept count is settled (kept_settle, kept-settle.sh), so
# every clone of db starts on a settled count; the migrations the start applied, held to the newest
# the server's tree holds; the tables the start and the settle wrote, read after the server's
# sessions ended; and the start-up fills and migration waits its log names.
boot_settle() {
  local name=$1 binary=$2 db=$3 port=$4 want=$5 fill=${6:-} before schema
  before=$(q "$db" 'select max(version) from schema_migrations')
  table_writes "$db" > "/work/boot-$name.before"
  say "BOOT $name db=$db schema_before=$before at=$(date -u +%FT%T.%3NZ) owed_before='$(owed "$db" every)' (owed_before's document_index: every owed row, read before this start migrates db)"
  start_server "$name" "$binary" "$db" "$port"
  schema=$(q "$db" 'select max(version) from schema_migrations')
  say "BOOT $name applied=$(q "$db" "select coalesce(string_agg(version::text, ',' order by version), 'none') from schema_migrations where version > '$before'") schema=$schema owed_at_up='$(owed "$db")'"
  [ "$schema" = "$want" ] || fail "$name left $db at schema $schema, not its tree's newest $want"
  settle_traced "$db" $fill
  kept_settle "$name" "${KEPT_SETTLE_SECONDS:-1800}" -h 127.0.0.1 -U postgres -d "$db" ||
    fail "the ask kept count of $db did not settle in $name"
  stop_server "$name"
  for _ in $(seq 1 60); do
    [ "$(q postgres "select count(*) from pg_stat_activity where datname = '$db'")" = 0 ] && break
    sleep 1
  done
  table_writes "$db" > "/work/boot-$name.after"
  awk 'NR == FNR { before[$1] = $2; next } { d = $2 - before[$1]; if (d != 0) { n++; total += d; print d, $1 } }
    END { print "TOTAL", n + 0, total + 0 }' "/work/boot-$name.before" "/work/boot-$name.after" | sort -k1,1nr > "/work/boot-$name.writes"
  say "BOOT $name writes $(grep '^TOTAL ' "/work/boot-$name.writes" | awk '{print "tables=" $2 " rows=" $3}') $(grep -v '^TOTAL ' "/work/boot-$name.writes" | head -n 12 | awk '{printf "%s=%s ", $2, $1}')"
  grep -a -E 'msg="(dispatch: (filled|moved|another runner holds|.* was granted after a wait)|pgmigrate: )' "/work/server-$name.log" |
    cut -c1-300 | sed "s/^/$P-BOOT $name log | /"
}

build_copy_templates() {
  local base_newest head_newest schema
  main_change
  base_newest=$(newest_migration /work/base)
  head_newest=$(newest_migration /work/head)
  [ "$base_newest" = "$BASE_NEWEST" ] || fail "the base's newest migration is $base_newest, not BASE_NEWEST $BASE_NEWEST"
  say "BOOT plan dump_base=$DUMP_BASE dump_schema=$DUMP_SCHEMA base_newest=$base_newest head_newest=$head_newest"
  restore_copy copy
  schema=$(q copy 'select max(version) from schema_migrations')
  [ "$schema" = "$DUMP_SCHEMA" ] || fail "the restored copy is at schema $schema, not DUMP_SCHEMA $DUMP_SCHEMA"
  # A dry run's dump holds no planner statistics and restores in seconds, before autovacuum has
  # analyzed it, and census.sql's issue part, planned without them over the dry copy's few heavily
  # linked issues, outruns its 30 s statement timeout.
  [ "${DRY_RUN:-0}" = 0 ] || q copy 'analyze' > /dev/null || fail "analyze the dry run's restored copy"
  copy_gate copy
  boot_settle settle-base /work/dispatch-base copy 8801 "$base_newest"
  q copy 'vacuum analyze' > /dev/null || fail "vacuum analyze copy"
  df -B1 /work > /work/disk-restored.txt
  clone copy copy_head
  boot_settle settle-head /work/dispatch-head copy_head 8802 "$head_newest" fill
  say "FILL template $(q copy_head "select id || ' fill_started_at=' || fill_started_at || ' fill_ended_at=' || fill_ended_at from issue_backlink_count_definitions")"
}
