# rowbench.sh (after lib.sh, corpus.sh, copy.sh, gcs.sh, copy-restore.sh, copy-tools-h6.sh,
# copy-restore-serial.sh, kept-settle.sh, copy-templates-h6.sh and evidence.sh; prepare-attribution.sh
# rowbench writes the run script): the issue row statement's variants timed with pgbench -M prepared
# on the attribution Job's saved copy, the head's at the head's schema and the base's at its own.
# A diagnostic, not a reading.
#
# One Postgres, with the attribution Job's settings. The copy is restored as the attribution Job
# restores it (rb), cloned before any server migrates it (rb_base), and gated; the head's server, its
# worker off, warms rb as the attribution Job warms the head's database (its migrations, five reads
# of each issue in each form, settle, the ask kept count settled, vacuum analyze), and the base's
# server warms rb_base alike. rb is then put back in a cutover's state (reset.sql), as before each
# of the attribution Job's head starts. With every statement logged on the database, one start of
# the head over rb, its worker off, reads each of the three issues in each form once, and one start
# of the base over rb_base the same; each read's one row statement bind gives its text and its
# parameters (rowbench.py capture). rowbench.py then builds the variants from the head's own text,
# checks ROWBENCH_STUDY's variants on the copy's rows and on fixtures in a clone of rb, times those
# that pass on this one Postgres, and judges them: the base's statement on rb_base, at the base
# build's schema, is the reference of every comparison against the base; every other variant runs on
# rb. The variants study times the candidate rewrites, steady and fresh, against the base and full;
# the parts study times one_lookup_and_g2_function with one part of its stored count taken out at a
# time on fresh connections, and the same statement calling a copy of the fingerprint function that
# has a SET clause steady and fresh, against the base and one_lookup_and_g2_function. G2's function
# and that copy exist in rb alone. Lines start with $P-.
: "${ROWBENCH_STUDY:?ROWBENCH_STUDY names the study: variants or parts}"
: "${ROWBENCH_SEED:?ROWBENCH_SEED draws the order of each block}"
: "${CSHAPED_SCRIPT_COMMIT:?prepare-attribution.sh names the commit this script came from}"
[ "$HARNESS" = "$CSHAPED_SCRIPT_COMMIT" ] ||
  fail "HARNESS $HARNESS is not $CSHAPED_SCRIPT_COMMIT, the commit this script came from: its rowbench.py and SQL would not be this script's"
export ROWBENCH_STUDY ROWBENCH_SEED
CSHAPED_DIR=/work/harness/packages/envoy/loadtest/cshaped
FORMS="stored_or_live noform"
DB=rb
BASE_DB=rb_base
CHECK_DB=rb_check
KEPT_SETTLE_SECONDS=${KEPT_SETTLE_SECONDS:-1800}
say "RUN rowbench study=$ROWBENCH_STUDY seed=$ROWBENCH_SEED harness=$HARNESS blocks=${ROWBENCH_BLOCKS:-30} steady_tx=${ROWBENCH_STEADY_TX:-5000} steady_drop=${ROWBENCH_STEADY_DROP:-500} fresh_conns=${ROWBENCH_FRESH_CONNS:-40} (a diagnostic, not a reading)"

# rowbench_small_evidence: rowbench.py's records, uploaded on their own before the evidence archive,
# as the attribution Job uploads its small archive: its EVIDENCE-SMALL line names the object, its
# generation and its sha256.
rowbench_small_evidence() {
  local archive=/work/rowbench-small.tar.gz object=$SHAPED_OUTPUT/rowbench-small.tar.gz answer f
  local -a files=()
  for f in /work/rowbench-*.sql /work/rowbench-*.json /work/rowbench-*.txt /work/rowbench-*.tsv /work/rowbench-plans-raw.log; do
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
build_server /work/base /work/dispatch-base
build_server /work/head /work/dispatch-head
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
  [ "$3" = base ] || [ "$5" = noform ] || query="?referenced_by_count=$5"
  out=$(curl -sS -A "rowbench-$1-$4-$5-$6" -H 'X-Dispatch-User: alice' -H 'Dispatch-Trees: 1' -o /dev/null -w '%{http_code} %{time_total}' \
    "http://127.0.0.1:$2/api/v1/issues/$4$query" 2> /dev/null)
  printf '%s\t%s\t%s\t%s\t%s\n' "$4" "$5" "$6" "${out%% *}" "${out#* }" >> "/work/client-$1.tsv"
  echo "${out%% *}"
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
      from=$(stat -c %s /work/pg.log)
      status=$(rowbench_read "$name" "$port" "$side" "$k" "$f" capture)
      to=$(stat -c %s /work/pg.log)
      printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$side" "$k" "$f" "$db" "$from" "$to" "$status" >> /work/rowbench-capture-reads.tsv
      [ "$status" = 200 ] || fail "capture: $name read $k|$f answered $status"
    done
  done
  stop_server "$name"
  q "$db" "alter database $db reset log_min_duration_statement" > /dev/null || fail "stop logging every statement on $db"
}

# ---- the copy, at the head's schema in rb and the base's in rb_base
restore_copy "$DB"
schema=$(q "$DB" 'select max(version) from schema_migrations')
[ "$schema" = "$DUMP_SCHEMA" ] || fail "the restored $DB is at schema $schema, not DUMP_SCHEMA $DUMP_SCHEMA"
# The attribution Job routes the three to a session that claims them (route_issues), so the rows its
# reads read are these.
q "$DB" "update issues set route = 'session:00000000-0000-4000-8000-0000000c5aed',
  claimed_by = '{\"kind\":\"session\",\"id\":\"00000000-0000-4000-8000-0000000c5aed\"}', claimed_at = now()
  where key in ($(printf "'%s'," $THREE | sed 's/,$//'))" > /dev/null || fail "route the issues in $DB"
clone "$DB" "$BASE_DB"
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
say "STATE $DB after the capture start $(psql -X -q -tA -h 127.0.0.1 -U postgres -d "$DB" -f "$CSHAPED_DIR/reset-state.sql")"
python3 "$CSHAPED_DIR/rowbench.py" capture /work/pg.log /work/rowbench-capture-reads.tsv /work || fail "capture the row statements"
python3 "$CSHAPED_DIR/rowbench.py" build /work || fail "build the variants"

# ---- the gate, then the timed blocks
psql -X -q -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -d "$DB" -f /work/rowbench-function.sql > /dev/null || fail "create G2's function and the fingerprint function's copy in $DB"
clone "$DB" "$CHECK_DB"
python3 "$CSHAPED_DIR/rowbench.py" check /work "$DB" "$BASE_DB" "$CHECK_DB" || fail "the variants' check"
q postgres "drop database $CHECK_DB" > /dev/null || fail "drop $CHECK_DB"
q postgres checkpoint > /dev/null || fail "checkpoint"
python3 "$CSHAPED_DIR/rowbench.py" run /work || fail "the timed blocks"
python3 "$CSHAPED_DIR/rowbench.py" judge /work || fail "the judgement"
say "DONE"
