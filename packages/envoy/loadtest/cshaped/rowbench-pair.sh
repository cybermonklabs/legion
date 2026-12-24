# rowbench-pair.sh (after lib.sh, corpus.sh, copy.sh, gcs.sh, copy-restore.sh, copy-tools-h6.sh,
# copy-restore-serial.sh, kept-settle.sh, copy-templates-h6.sh and evidence.sh; prepare-attribution.sh
# rowbench-pair writes the run script): rowbench.py's pair study, the issue row statement of each
# build, as each of two readers reads it, timed with pgbench -M prepared on the attribution Job's
# saved copy, in two states of its stored count. A diagnostic, not a reading.
#
# The builds: the fixed head (SOURCE), the base (BASE) and, where PREV is given, the head before the
# fix. The readers: A, alice, who sees every row; B, SCOPED_READER. One Postgres, with the
# attribution Job's settings. The copy is restored as the attribution Job restores it (rb), reader B
# is added to it, and it is cloned before any server migrates it: rb_base, and rb_prev where PREV is
# given, since PREV cannot boot on a database SOURCE migrated (the fix changes a migration PREV
# applied). SOURCE's server, its worker off, warms rb as rowbench.sh warms it, and the base's server
# rb_base; rb is then put back in a cutover's state (reset.sql). With every statement logged, one
# start of each build, its worker off, reads each of the three issues in each form once as each
# reader: SOURCE's over rb, the base's over rb_base, and PREV's over rb_prev, which that start
# migrates. rowbench.py capture takes each build's row statement for each reader and its parameters
# from the log, rb_prev is dropped at once, and rowbench.py build writes each as its unit (head,
# prev, base; reader B's head_scoped, prev_scoped, base_scoped), with no variant and no function
# copy. head and prev run on rb, prev bound with head's definition id as $2; base runs on rb_base.
# Then, for each state in turn, rowbench.py gate, run and judge:
#   miss  before any fill, no stored count: the state c-shaped's timed reads are in;
#   hit   after SOURCE's own server, its worker on, filled the whole copy, until its definition
#         records fill_ended_at and nothing is owed (c-shaped's settle copy_head fill), at most
#         ROWBENCH_FILL_SECONDS, then ANALYZE issue_backlink_counts.
# The functions below are rowbench.sh's, repeated so that rowbench.sh, which the other studies' run
# scripts carry, stays as it is. Lines start with $P-.
: "${ROWBENCH_STUDY:?ROWBENCH_STUDY names the study: pair}"
[ "$ROWBENCH_STUDY" = pair ] || fail "ROWBENCH_STUDY=$ROWBENCH_STUDY: rowbench-pair.sh runs the pair study alone"
: "${ROWBENCH_SEED:?ROWBENCH_SEED draws the order of each block}"
# PREV is optional: without it the study times the base and head alone.
PREV=${PREV:-}
# Reader B: a restricted member whom the three issues' projects list, so viewerSeesEveryRow is
# false for it and every build reads its row through its statement for a viewer.
SCOPED_READER=rowbench-scoped
: "${CSHAPED_SCRIPT_COMMIT:?prepare-attribution.sh names the commit this script came from}"
[ "$HARNESS" = "$CSHAPED_SCRIPT_COMMIT" ] ||
  fail "HARNESS $HARNESS is not $CSHAPED_SCRIPT_COMMIT, the commit this script came from: its rowbench.py and SQL would not be this script's"
export ROWBENCH_STUDY ROWBENCH_SEED
CSHAPED_DIR=/work/harness/packages/envoy/loadtest/cshaped
FORMS="stored_or_live noform"
DB=rb
BASE_DB=rb_base
PREV_DB=rb_prev
KEPT_SETTLE_SECONDS=${KEPT_SETTLE_SECONDS:-1800}
# c-shaped's bound of a whole fill of the copy, which took 52 to 81 s there.
ROWBENCH_FILL_SECONDS=${ROWBENCH_FILL_SECONDS:-1800}
say "RUN rowbench study=pair seed=$ROWBENCH_SEED harness=$HARNESS head=$SOURCE prev=${PREV:-none} base=$BASE readers=alice,$SCOPED_READER blocks=${ROWBENCH_BLOCKS:-30} steady_tx=${ROWBENCH_STEADY_TX:-5000} steady_drop=${ROWBENCH_STEADY_DROP:-500} fresh_conns=${ROWBENCH_FRESH_CONNS:-40} fill_seconds=$ROWBENCH_FILL_SECONDS (a diagnostic, not a reading)"

# rowbench_small_evidence: rowbench.py's records, uploaded on their own before the evidence archive,
# as the attribution Job uploads its small archive: its EVIDENCE-SMALL line names the object, its
# generation and its sha256.
rowbench_small_evidence() {
  local archive=/work/rowbench-small.tar.gz object=$SHAPED_OUTPUT/rowbench-small.tar.gz answer f
  local -a files=()
  for f in /work/rowbench-*.sql /work/rowbench-*.json /work/rowbench-*.txt /work/rowbench-*.tsv /work/rowbench-*plans-raw.log; do
    [ ! -f "$f" ] || files+=("${f#/work/}")
  done
  [ "${#files[@]}" -gt 0 ] || return 0
  tar -czf "$archive" -C /work/ "${files[@]}" || { say "EVIDENCE-SMALL FAILED archive"; return 0; }
  answer=$(gcs_curl -X POST -H 'Content-Type: application/octet-stream' -T "$archive" \
    "https://storage.googleapis.com/upload/storage/v1/b/$COPY_BUCKET/o?uploadType=media&name=$(jq -rn --arg s "$object" '$s | @uri')") ||
    { say "EVIDENCE-SMALL FAILED upload"; return 0; }
  say "EVIDENCE-SMALL gs://$COPY_BUCKET/$object generation=$(jq -r .generation <<< "$answer") sha256=$(sha256sum "$archive" | cut -d' ' -f1) bytes=$(stat -c %s "$archive") files=${files[*]}"
}
# The trap clears -e and -u first, so nothing in it stops the evidence archive after the small one.
trap 'small_status=$?; set +eu; rowbench_small_evidence; (exit "$small_status"); preserve_shaped_evidence' EXIT

# The attribution Job's Postgres settings (cshaped-v26.sh), its log's prefix the one rowbench.py
# reads.
PG_EXTRA_OPTS="${PG_EXTRA_OPTS:-} -c log_line_prefix='%m [%p] %d %e ' -c log_parameter_max_length_on_error=-1"
start_postgres
q postgres "select name || '=' || setting from pg_settings where source not in ('default', 'override') and name not in ('port', 'data_directory', 'config_file', 'hba_file', 'ident_file') order by name" \
  > /work/rowbench-pg-settings.txt || fail "read Postgres's settings"
say "POSTGRES settings: $(paste -sd' ' /work/rowbench-pg-settings.txt)"
say "MACHINE type=$(curl -fsS -m 5 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/machine-type 2> /dev/null | sed 's|.*/||' || echo unknown) node=${NODE_NAME:-?} nproc=$(nproc) cpu.max=$(cat /sys/fs/cgroup/cpu.max 2> /dev/null) cpu='$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//')' pgbench=$(pgbench --version)"
checkout /work/head "$SOURCE"
checkout /work/base "$BASE"
[ -z "$PREV" ] || checkout /work/prev "$PREV"
build_server /work/base /work/dispatch-base
build_server /work/head /work/dispatch-head
[ -z "$PREV" ] || build_server /work/prev /work/dispatch-prev
build_copy_tools
for f in reset.sql reset-state.sql rowbench.py; do
  [ -f "$CSHAPED_DIR/$f" ] || fail "no $f at $HARNESS"
  say "FILE $f sha256=$(sha256sum "$CSHAPED_DIR/$f" | cut -d' ' -f1)"
done
q postgres 'create extension if not exists pg_stat_statements' > /dev/null || fail "pg_stat_statements"

# rowbench_read <name> <port> <side> <issue> <form> <tag>: one read as the attribution Job's
# live_read sends it, printed as its HTTP status; the base refuses the count form, so its read
# names none.
rowbench_read() {
  local query='' out
  [ "${3%_scoped}" = base ] || [ "$5" = noform ] || query="?referenced_by_count=$5"
  out=$(curl -sS -A "rowbench-$1-$4-$5-$6" -H "X-Dispatch-User: ${7:-alice}" -H 'Dispatch-Trees: 1' -o /dev/null -w '%{http_code} %{time_total}' \
    "http://127.0.0.1:$2/api/v1/issues/$4$query" 2> /dev/null)
  printf '%s\t%s\t%s\t%s\t%s\n' "$4" "$5" "$6" "${out%% *}" "${out#* }" >> "/work/client-$1.tsv"
  echo "${out%% *}"
}

# owed <db>: corpus.sh's owed, with the block index counted only over documents that hold a version.
# The copy's seed wrote documents with blocks and no version, and a migration of main owes a block
# index to each document with a block of no position, those included; the block index skips a
# document whose newest document version is 0 and leaves it owed (docs.Service.indexOwedDocument),
# so no build drains them. Dispatch writes a document's blocks from one of its versions, so a
# database it wrote holds none.
owed() {
  q "$1" "select 'grammar=' || (select count(*) from refs_grammar_owed) || ' forms=' || (select count(*) from refs_forms_owed)
    || ' block_grammar=' || (select count(*) from block_grammar_owed)
    || ' excerpts=' || (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null)
    || ' search_queue=' || (select count(*) from search_items_queue) || ' search_fill=' || (select count(*) from search_items_fill where not done)
    || ' priority_fill=' || (select count(*) from priority_members_fill where not done)
    || ' document_index=' || (select count(*) from document_block_versions b where (b.version is null or b.store_owed_at is not null)
      and exists (select from artifact_versions v where v.artifact_id = b.artifact_id))
    || ' windows=' || ($(window_owed documents) + $(window_owed comments) + $(window_owed messages) + $(window_owed asks))"
}

# owed_unversioned <db>: the block index owed to documents that hold no version, which owed leaves out.
owed_unversioned() {
  q "$1" "select count(*) from document_block_versions b where (b.version is null or b.store_owed_at is not null)
    and not exists (select from artifact_versions v where v.artifact_id = b.artifact_id)"
}

# rowbench_warmup <name> <binary> <db> <port> <side> [VAR=value...]: the attribution Job's warm-up
# (live_warmup): the server's start applies its migrations, five reads of each issue in each form,
# settle, the ask kept count settled, stop, vacuum analyze.
rowbench_warmup() {
  local name=$1 binary=$2 db=$3 port=$4 side=$5 before k f n
  shift 5
  before=$(q "$db" 'select max(version) from schema_migrations')
  start_server "$name" "$binary" "$db" "$port" "$@"
  say "WARMUP $name applied=$(q "$db" "select coalesce(string_agg(version::text, ',' order by version), 'none') from schema_migrations where version > '$before'")"
  say "OWED-UNVERSIONED $db document_index=$(owed_unversioned "$db") (documents with blocks and no version, which no build's block index indexes: the settle leaves them out)"
  for k in $THREE; do
    for f in $FORMS; do
      for n in 1 2 3 4 5; do rowbench_read "$name" "$port" "$side" "$k" "$f" "$n" > /dev/null; done
    done
  done
  settle_traced "$db"
  kept_settle "$name" "$KEPT_SETTLE_SECONDS" -h 127.0.0.1 -U postgres -d "$db" || fail "the ask kept count of $db did not settle in $name"
  stop_server "$name"
  q "$db" 'vacuum analyze' > /dev/null || fail "vacuum analyze $db"
}

# rowbench_capture <name> <binary> <db> <port> <side> [VAR=value...]: one start with every statement
# on db logged, and one read of each issue in each form; each read's line in
# /work/rowbench-capture-reads.tsv names the bytes of Postgres's log its statements went to. The
# harness's own sessions opt out (PGOPTIONS).
rowbench_capture() {
  local name=$1 binary=$2 db=$3 port=$4 side=$5 k f from to status
  shift 5
  q "$db" "alter database $db set log_min_duration_statement = 0" > /dev/null || fail "log every statement on $db"
  start_server "$name" "$binary" "$db" "$port" "$@"
  for k in $THREE; do
    for f in $FORMS; do
      for reader in "$side alice" "${side}_scoped $SCOPED_READER"; do
        set -- $reader
        from=$(stat -c %s /work/pg.log)
        status=$(rowbench_read "$name" "$port" "$1" "$k" "$f" capture "$2")
        to=$(stat -c %s /work/pg.log)
        printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$1" "$k" "$f" "$db" "$from" "$to" "$status" >> /work/rowbench-capture-reads.tsv
        [ "$status" = 200 ] || fail "capture: $name read $k|$f as $2 answered $status"
      done
    done
  done
  stop_server "$name"
  q "$db" "alter database $db reset log_min_duration_statement" > /dev/null || fail "stop logging every statement on $db"
}

# rowbench_fill <name> <binary> <db> <port>: the server's start with its worker on, up until its
# definition records its fill's end and nothing is owed (settle_traced <db> fill, which c-shaped's
# settle copy_head fill is), at most ROWBENCH_FILL_SECONDS; then the counts are analyzed.
rowbench_fill() {
  local name=$1 binary=$2 db=$3 port=$4 definition
  definition="select coalesce(string_agg(d.id || ' fill_started_at=' || coalesce(d.fill_started_at::text, 'none')
    || ' fill_ended_at=' || coalesce(d.fill_ended_at::text, 'none')
    || ' length_s=' || coalesce(round(extract(epoch from d.fill_ended_at - d.fill_started_at)::numeric, 3)::text, 'none'), '; '), 'no definition')
    || ' issues_counted=' || (select count(distinct issue_key) from public.issue_backlink_counts where part = '')
    || ' of ' || (select count(*) from public.issues) || ' count_rows=' || (select count(*) from public.issue_backlink_counts)
    from public.issue_backlink_count_definitions d"
  [ ! -f "/work/settle-$db.trace" ] || mv "/work/settle-$db.trace" "/work/settle-$db-warmup.trace"
  start_server "$name" "$binary" "$db" "$port"
  if ! (SETTLE_TRIES=$((ROWBENCH_FILL_SECONDS / 5)) settle_traced "$db" fill); then
    say "FILL $name not settled: $(q "$db" "$definition")"
    stop_server "$name"
    fail "the fill of $db by $name did not end and settle within ROWBENCH_FILL_SECONDS=$ROWBENCH_FILL_SECONDS s (the lines above give its definition and what was still owed), so the hit state is not timed"
  fi
  stop_server "$name"
  say "FILL $name $(q "$db" "$definition")"
  q "$db" 'analyze public.issue_backlink_counts' > /dev/null || fail "analyze issue_backlink_counts in $db"
}

# ---- the copy: the head's schema in rb, the base's in rb_base, and rb_prev for PREV's capture
restore_copy "$DB"
schema=$(q "$DB" 'select max(version) from schema_migrations')
[ "$schema" = "$DUMP_SCHEMA" ] || fail "the restored $DB is at schema $schema, not DUMP_SCHEMA $DUMP_SCHEMA"
# The attribution Job routes the three to a session that claims them (route_issues), so the rows its
# reads read are these.
q "$DB" "update issues set route = 'session:00000000-0000-4000-8000-0000000c5aed',
  claimed_by = '{\"kind\":\"session\",\"id\":\"00000000-0000-4000-8000-0000000c5aed\"}', claimed_at = now()
  where key in ($(printf "'%s'," $THREE | sed 's/,$//'))" > /dev/null || fail "route the issues in $DB"
# Reader B, in the copy before any clone, so every build's database holds it alike.
q "$DB" "insert into people (email, member_kind) values ('$SCOPED_READER', 'restricted');
  insert into project_access (project_key, principal_kind, principal, added_by)
  select distinct i.project_key, 'person', '$SCOPED_READER', jsonb_build_object('kind', 'user', 'id', 'rowbench') from issues i where i.key in ($(printf "'%s'," $THREE | sed 's/,$//'))" > /dev/null ||
  fail "make reader B, the restricted member $SCOPED_READER, in $DB"
clone "$DB" "$BASE_DB"
[ -z "$PREV" ] || clone "$DB" "$PREV_DB"
copy_gate "$DB"
rowbench_warmup h-warmup /work/dispatch-head "$DB" 8875 head DISPATCH_TEST_BACKLINK_WORKER=0
rowbench_warmup b-warmup /work/dispatch-base "$BASE_DB" 8876 base
say "RESET $DB found $(psql -X -q -tA -h 127.0.0.1 -U postgres -d "$DB" -f "$CSHAPED_DIR/reset-state.sql")"
psql -X -q -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -d "$DB" -f "$CSHAPED_DIR/reset.sql" > /work/reset-rb.out 2>&1 ||
  { cat /work/reset-rb.out; fail "the reset of $DB"; }
say "RESET $DB state $(psql -X -q -tA -h 127.0.0.1 -U postgres -d "$DB" -f "$CSHAPED_DIR/reset-state.sql")"

# ---- the texts and parameters
export PGOPTIONS='-c log_min_duration_statement=-1'
: > /work/rowbench-capture-reads.tsv
rowbench_capture h-capture /work/dispatch-head "$DB" 8873 head DISPATCH_TEST_BACKLINK_WORKER=0
rowbench_capture b-capture /work/dispatch-base "$BASE_DB" 8874 base
[ -z "$PREV" ] || rowbench_capture p-capture /work/dispatch-prev "$PREV_DB" 8872 prev DISPATCH_TEST_BACKLINK_WORKER=0
say "STATE $DB after the capture start $(psql -X -q -tA -h 127.0.0.1 -U postgres -d "$DB" -f "$CSHAPED_DIR/reset-state.sql")"
python3 "$CSHAPED_DIR/rowbench.py" capture /work/pg.log /work/rowbench-capture-reads.tsv /work || fail "capture the row statements"
[ -z "$PREV" ] || q postgres "drop database $PREV_DB" > /dev/null || fail "drop $PREV_DB"
python3 "$CSHAPED_DIR/rowbench.py" build /work || fail "build the units"

# ---- each state: the fill before the hit state, the gate, the timed blocks, the judgement
for state in miss hit; do
  [ "$state" = miss ] || rowbench_fill h-fill /work/dispatch-head "$DB" 8877
  export ROWBENCH_STATE=$state
  python3 "$CSHAPED_DIR/rowbench.py" gate /work "$DB" "$BASE_DB" || fail "the $state state's gate"
  q postgres checkpoint > /dev/null || fail "checkpoint"
  python3 "$CSHAPED_DIR/rowbench.py" run /work || fail "the $state state's timed blocks"
  python3 "$CSHAPED_DIR/rowbench.py" judge /work || fail "the $state state's judgement"
done
say "DONE"
