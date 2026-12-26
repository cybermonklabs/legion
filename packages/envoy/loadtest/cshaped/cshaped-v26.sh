# cshaped-v26.sh (after lib.sh, corpus.sh, copy.sh, gcs.sh, copy-restore.sh, copy-tools-h6.sh,
# copy-restore-serial.sh, copy-templates-h6.sh and evidence.sh): c-shaped over the copy of R7.
# The live sets run in pairs of head and base instances whose order comes from SEED (loadgen
# cshaped-plan); loadgen cshaped-start records each server start and loadgen cshaped-judge judges
# every set. ROLE record also runs the sets with the counts stored, the new page's reads with none,
# the fill from a cutover's state to its end, the sweep and the controls the record Job carries (in
# a split, the part marked stored alone); rerun runs only the live kinds of LIVE_KINDS, control the
# live sets against the second control's build, and calibration the live sets with the base on both
# sides. ATTRIBUTION_BLOCKS=<n> makes a rerun of the minute kind the attribution Job, judged by
# loadgen cshaped-attribution. Lines start with $P-.
: "${ROLE:?ROLE is record, rerun, control or calibration}"
: "${SEED:?SEED is the seed of the live sets, fixed before the run}"
: "${CSHAPED_SCRIPT_COMMIT:?make-run-v26.sh names the commit this script came from}"
[ "$HARNESS" = "$CSHAPED_SCRIPT_COMMIT" ] ||
  fail "HARNESS $HARNESS is not $CSHAPED_SCRIPT_COMMIT, the commit this script came from: its loadgen and SQL would not be this script's"
say "RUN role=$ROLE seed=$SEED harness=$HARNESS (this script, loadgen and the SQL files) dry_run=${DRY_RUN:-0}"
# SPLIT (the check's split, cshaped/split.json's form) with SPLIT_PART makes this Job one part of
# the record, the second control or the calibration, whose parts run as Jobs at once: the part's
# kinds alone, each kind's order the whole plan's (cshaped-plan -split -part), and in the record the
# sets with the counts stored, the fill, the sweep and the controls only where the part is marked
# stored. loadgen cshaped-judge-split judges the check over every part's Job.
SPLIT_FILE=/work/split.json
RECORD_STORED=0
[ "$ROLE" != record ] || RECORD_STORED=1
split_part() {
  case $ROLE in
    record | control | calibration) ;;
    *) fail "ROLE $ROLE does not split: SPLIT_PART is the record's, the second control's or the calibration's" ;;
  esac
  [ -z "${LIVE_KINDS:-}" ] || fail "SPLIT_PART $SPLIT_PART names its kinds, and LIVE_KINDS is set to $LIVE_KINDS"
  [ "${ATTRIBUTION_BLOCKS:-0}" = 0 ] || fail "the attribution Job is no part of a split"
  printf '%s\n' "${SPLIT:?SPLIT_PART needs SPLIT, the split of the check}" > "$SPLIT_FILE"
  LIVE_KINDS=$(jq -er --arg p "$SPLIT_PART" '[.parts[] | select(.name == $p)] | if length == 1 then .[0].kinds | join(" ") else error("no one part") end' "$SPLIT_FILE") ||
    fail "SPLIT holds no one part named $SPLIT_PART"
  [ "$ROLE" != record ] || RECORD_STORED=$(jq -r --arg p "$SPLIT_PART" '.parts[] | select(.name == $p) | if .stored then 1 else 0 end' "$SPLIT_FILE")
  say "SPLIT part=$SPLIT_PART kinds=$LIVE_KINDS record_stored=$RECORD_STORED split=$(jq -c . "$SPLIT_FILE") sha256=$(sha256sum "$SPLIT_FILE" | cut -d' ' -f1)"
}
[ -z "${SPLIT_PART:-}" ] || split_part
# PLACE_CPU names the CPU platform (the model name /proc/cpuinfo gives) that every Job of the record,
# the second control and the calibration runs on, named before its Jobs start. A Job on another
# platform stops here, before any build or read, with a PLACEMENT line and exit 75, and is placed
# again; that is no end of a Job. The submitter checks the node's machine type the same way.
CPUINFO=/proc/cpuinfo
place_cpu() {
  local cpu
  cpu=$(grep -m1 'model name' "$CPUINFO" | cut -d: -f2- | sed 's/^ *//')
  if [ "$cpu" != "$PLACE_CPU" ]; then
    say "PLACEMENT wrong cpu='$cpu' named='$PLACE_CPU' node=${NODE_NAME:-?}: no read ran; this Job is placed again"
    exit 75
  fi
  say "PLACEMENT cpu='$cpu' as named node=${NODE_NAME:-?}"
}
[ -z "${PLACE_CPU:-}" ] || place_cpu
# The diagnostic role runs the first and comment kinds alone (the first reads, the reads until the
# count, the reads after a comment), samples every start of both sides alike, then times a fill.
if [ "$ROLE" = diagnostic ]; then LIVE_KINDS=${LIVE_KINDS:-first comment}; else LIVE_KINDS=${LIVE_KINDS:-first comment warm minute}; fi
# DIAG_HEAD_WORKER=off (the diagnostic role alone) starts each of the head's timed starts with its
# worker off (DISPATCH_TEST_BACKLINK_WORKER=0): the head's own read cost with no count work beside it.
DIAG_HEAD_WORKER=${DIAG_HEAD_WORKER:-on}
case $DIAG_HEAD_WORKER in
  on) ;;
  off) [ "$ROLE" = diagnostic ] || fail "DIAG_HEAD_WORKER=off is the diagnostic role's" ;;
  *) fail "DIAG_HEAD_WORKER $DIAG_HEAD_WORKER is neither on nor off" ;;
esac
# DIAG_HEAD_FILL_PASSES=<n> (the diagnostic role alone) starts every start of the head, the timed
# fill start's too, with DISPATCH_BACKLINK_COUNT_PASSES=<n>; empty leaves the build's default.
HEAD_PASSES_ENV=()
if [ -n "${DIAG_HEAD_FILL_PASSES:-}" ]; then
  [ "$ROLE" = diagnostic ] || fail "DIAG_HEAD_FILL_PASSES is the diagnostic role's"
  [[ $DIAG_HEAD_FILL_PASSES =~ ^[1-9][0-9]*$ ]] || fail "DIAG_HEAD_FILL_PASSES $DIAG_HEAD_FILL_PASSES is no positive whole number"
  HEAD_PASSES_ENV=(DISPATCH_BACKLINK_COUNT_PASSES="$DIAG_HEAD_FILL_PASSES")
fi
[ "$ROLE" != diagnostic ] || say "DIAG head_worker=$DIAG_HEAD_WORKER head_fill_passes=${DIAG_HEAD_FILL_PASSES:-default} kinds=$LIVE_KINDS (not a reading)"
# COMMENT_PER_START=one gives each start of the reads after a comment one comment, citing one
# issue, and that issue's one instance, the issue and form of each start drawn from the seed; all
# (the default) has each start cite the three in turn.
COMMENT_PER_START=${COMMENT_PER_START:-all}
case $COMMENT_PER_START in
  all | one) ;;
  *) fail "COMMENT_PER_START $COMMENT_PER_START is neither all nor one" ;;
esac
DRY_RUN=${DRY_RUN:-0}
FILL_SECONDS=${FILL_SECONDS:-3600}
# The bound of each wait for a settled ask kept count (#10660, kept-settle.sh): a server's first start
# over a restored copy counts every ask, about 2.3 minutes on the lnzqp copy.
KEPT_SETTLE_SECONDS=${KEPT_SETTLE_SECONDS:-1800}
SWEEP_STOP_AFTER=${SWEEP_STOP_AFTER:-100}
FORMS="stored stored_or_live noform"
LIVE_FORMS="stored_or_live noform"
LIVE_HEAD_DB=live
LIVE_BASE_DB=live_b
PG_B_PORT=5433
# ALTERNATE_SLOTS=1 gives the head the second Postgres (/work/pg-b) and the base the first
# (/work/pg) in half the pairs of each kind, the pairs drawn from the seed (cshaped-plan
# -alternate-slots), so neither instance's own speed sides with the head. Slot a is the record's
# assignment: the head over live on the first instance, the base over live_b on the second. Slot b
# is the head over head_b on the second and the base over base_a on the first, each a clone of its
# instance's restore made before any server migrates it. A held kind (warm, minute) then starts its
# servers again for each pair, on that pair's slot.
ALTERNATE_SLOTS=${ALTERNATE_SLOTS:-0}
case $ALTERNATE_SLOTS in
  0 | 1) ;;
  *) fail "ALTERNATE_SLOTS $ALTERNATE_SLOTS is neither 0 nor 1" ;;
esac
# ATTRIBUTION_BLOCKS=<n> runs the attribution Job: n blocks of three minute pairs, each block one
# pair of each assignment in an order drawn from the seed (cshaped-plan -attribution-blocks), on the
# alternation's four databases, one start a side for each pair: H1 is slot a (the head over live on
# the first instance, P1, against the base over live_b on the second, P2), H2 slot b (the head over
# head_b on P2 against the base over base_a on P1), and BB slot bb (the base over base_a on P1, in
# the plan's head side, against the base over live_b on P2). After the warm-ups both Postgres
# servers log every statement on the four databases (log_min_duration_statement = 0), the time
# loadgen cshaped-attribution judges. Each pair boundary checkpoints both instances and waits until
# neither has run an autovacuum worker for 10 s in a row; a pair that waits more than 1,800 s starts
# anyway and is lost (its BOUNDARY line says quiet=no, and the judge drops its block in every set).
ATTRIBUTION_BLOCKS=${ATTRIBUTION_BLOCKS:-0}
[[ $ATTRIBUTION_BLOCKS =~ ^[0-9]+$ ]] || fail "ATTRIBUTION_BLOCKS $ATTRIBUTION_BLOCKS is no whole number"
if [ "$ATTRIBUTION_BLOCKS" != 0 ]; then
  [ "$ROLE" = rerun ] && [ "$LIVE_KINDS" = minute ] && [ "$ALTERNATE_SLOTS" = 0 ] ||
    fail "the attribution Job is ROLE=rerun with LIVE_KINDS=minute and no ALTERNATE_SLOTS"
  ALTERNATE_SLOTS=1
fi
# HEAD_SIDE_BASE=1 in a BB pair: the base runs the plan's head side, over P1's base database.
HEAD_SIDE_BASE=0
ALT_HEAD_DB=head_b
ALT_BASE_DB=base_a
# live_slot <a|b|bb>: the databases each side reads in a pair of that slot.
live_slot() {
  HEAD_SIDE_BASE=0
  case $1 in
    a) LIVE_HEAD_DB=live LIVE_BASE_DB=live_b ;;
    b) LIVE_HEAD_DB=$ALT_HEAD_DB LIVE_BASE_DB=$ALT_BASE_DB ;;
    bb) LIVE_HEAD_DB=$ALT_BASE_DB LIVE_BASE_DB=live_b HEAD_SIDE_BASE=1 ;;
    *) fail "slot $1 is none of a, b and bb" ;;
  esac
}
# live_port <db> <port on the first instance>: a server's port by the instance its database is on,
# the next port on the second, so a port names its instance in either slot.
live_port() {
  if [ "$(pg_port "$1")" = 5432 ]; then echo "$2"; else echo $(($2 + 1)); fi
}
# issue_query <form> <head|base>: ISSUE_QUERY, the query of GET /api/v1/issues/{key} that the form's
# page sends at that build (packages/dispatch/web/src/api/queries.ts). Today's page (stored_or_live)
# reads the issue's documents at their latest version at both builds and the new page (stored) the
# whole issue; each names its count's form at the head alone, since the base refuses both forms.
issue_query() {
  ISSUE_QUERY=''
  [ "$1" != stored_or_live ] || ISSUE_QUERY='artifacts=documents&versions=latest'
  [ "$1" = noform ] || [ "$2" = base ] || ISSUE_QUERY="${ISSUE_QUERY:+$ISSUE_QUERY&}referenced_by_count=$1"
  ISSUE_QUERY=${ISSUE_QUERY:+?$ISSUE_QUERY}
}
CSHAPED_DIR=/work/harness/packages/envoy/loadtest/cshaped
case $ROLE in
  record | rerun | control | calibration | diagnostic) ;;
  *) fail "ROLE $ROLE is none of record, rerun, control, calibration or diagnostic" ;;
esac
# A dry run seeds its own small copy and its verdicts mean nothing, so it takes no pinned dump or
# filler, and a Job given a pinned dump is never a dry run. A dry run of the record role unserves
# the day before the stored start DRY_SERVE_DAY names (minute by default) and forces one sweep into
# the stored start DRY_OVERLAP names (warm by default).
case $DRY_RUN in
  0)
    [ "$COPY_DUMP" != dry ] || fail "COPY_DUMP=dry is the dry run's, and DRY_RUN is 0"
    [ -z "${DRY_OVERLAP:-}${DRY_SERVE_DAY:-}" ] || fail "DRY_OVERLAP and DRY_SERVE_DAY are the dry run's, and DRY_RUN is 0"
    ;;
  1)
    [ "$COPY_DUMP" = dry ] && [ "${COPY_FILLER:-dry}" = dry ] || fail "a dry run takes no pinned dump or filler: COPY_DUMP and COPY_FILLER must be dry"
    DRY_OVERLAP=${DRY_OVERLAP:-warm}
    DRY_SERVE_DAY=${DRY_SERVE_DAY:-minute}
    ;;
  *) fail "DRY_RUN $DRY_RUN is neither 0 nor 1" ;;
esac

# The base's databases are in a Postgres of their own, named with the suffix _b, so the head's
# fill never evicts the base's pages from a shared buffer pool. These replace corpus.sh's.
pg_port() { case $1 in *_b) echo "$PG_B_PORT" ;; *) echo "${PGPORT:-5432}" ;; esac; }
PGURL() { echo "postgres://postgres@127.0.0.1:$(pg_port "$1")/$1?sslmode=disable"; }
q() { psql -X -q -tA -h 127.0.0.1 -p "$(pg_port "$1")" -U postgres -d "$1" -c "$2"; }

start_postgres_b() {
  "$PGBIN/initdb" -D /work/pg-b -U postgres --auth=trust -E UTF8 --locale-provider=icu --icu-locale=en-US --locale=C.UTF-8 --no-sync \
    > /work/initdb-b.log 2>&1 || { cat /work/initdb-b.log; fail "initdb of the base's Postgres"; }
  "$PGBIN/pg_ctl" -D /work/pg-b -l /work/pg-b.log -w -t 120 -o "${PG_START_OPTS/-p 5432/-p $PG_B_PORT}" start > /dev/null ||
    { cat /work/pg-b.log; fail "the base's Postgres"; }
  psql -X -q -h 127.0.0.1 -p "$PG_B_PORT" -U postgres -d postgres -c 'create database admin_b' || fail "create admin_b"
  local settings="select name || '=' || setting from pg_settings where source not in ('default', 'override') and name not in ('port', 'data_directory', 'config_file', 'hba_file', 'ident_file') order by name"
  q postgres "$settings" > /work/pg-settings-head.txt
  q admin_b "$settings" > /work/pg-settings-base.txt
  cmp -s /work/pg-settings-head.txt /work/pg-settings-base.txt ||
    { diff /work/pg-settings-head.txt /work/pg-settings-base.txt | sed "s/^/$P-POSTGRES differs | /"; fail "the two Postgres servers' settings differ"; }
  say "POSTGRES base port=$PG_B_PORT settings equal to the head's: $(paste -sd' ' /work/pg-settings-head.txt)"
}

# Each Postgres error names its database and SQLSTATE and its statement's parameters, so a count the
# worker rolled back after its calls, which its server's log does not name, is in Postgres's log
# (stored_end, STORED-TRACE-ERROR lines). Both servers take the settings, which they compare.
PG_EXTRA_OPTS="${PG_EXTRA_OPTS:-} -c log_line_prefix='%m [%p] %d %e ' -c log_parameter_max_length_on_error=-1"
start_postgres
start_postgres_b
checkout /work/head "$SOURCE" "${OVERLAY:-}"
checkout /work/base "$BASE"
build_server /work/base /work/dispatch-base
build_server /work/head /work/dispatch-head

# dry_tools: build_copy_tools for a dry run, which seeds a small copy rather than fetching the
# pinned filler record.
dry_tools() {
  checkout /work/harness "$HARNESS"
  (cd /work/harness/packages/envoy && go build -o /work/loadgen ./loadtest) > /work/loadgen-build.log 2>&1 ||
    { tail -n 40 /work/loadgen-build.log; fail "build loadgen at $HARNESS"; }
  (cd /work/head/packages/envoy && go test -c -o /work/seed.test ./internal/dispatch/cmd/seed-issue-shape) > /work/seed-build.log 2>&1 ||
    { tail -n 40 /work/seed-build.log; fail "build the seed"; }
  CENSUS_SQL=/work/harness/packages/envoy/loadtest/testdata/issue-reads/census.sql
}
if [ "$DRY_RUN" = 0 ]; then build_copy_tools; else dry_tools; fi
for f in reset.sql reset-state.sql autovacuum.sql sweep-lease.sql readers_sql_test.go.txt $([ "$ATTRIBUTION_BLOCKS" = 0 ] || echo attribution-statements.txt); do
  [ -f "$CSHAPED_DIR/$f" ] || fail "no $f at $HARNESS"
  say "SQL $f sha256=$(sha256sum "$CSHAPED_DIR/$f" | cut -d' ' -f1)"
done

# control_build <name>: /work/dispatch-<name>, the head's worktree with the control's one change,
# taken back after its build (WORKTREE lines).
control_build() {
  python3 - "$1" "$SWEEP_STOP_AFTER" << 'PYEOF' || fail "patch the control $1"
import sys
name, stop_after = sys.argv[1], sys.argv[2]
root = "/work/head/packages/envoy/internal/dispatch/"
def change(path, old, new):
    s = open(root + path).read()
    assert s.count(old) == 1, f"{path}: the text the control {name} changes is not there once"
    open(root + path, "w").write(s.replace(old, new))
note = "\taccesslog.NoteCountSource(ctx, countSource)\n"
delay = "\t\ttime.Sleep(300 * time.Millisecond)\n"
read = "\tread, err := s.readIssue(r.Context(), who, r.PathValue(\"key\"), trees, parts)\n"
if name == "stored-delay":
    change("api/issue_queries.go", note, note + "\tif countSource == accesslog.CountSourceStored && parts.countForm == backlinkCountStored {\n" + delay + "\t}\n")
elif name == "live-delay-per-read":
    change("api/issue_queries.go", read,
           "\tctx := r.Context()\n\tif ms, err := strconv.Atoi(r.Header.Get(\"X-Cshaped-Delay-Ms\")); err == nil && ms > 0 {\n"
           "\t\tctx = context.WithValue(ctx, cShapedSecondControl{}, time.Duration(ms)*time.Millisecond)\n\t}\n"
           "\tread, err := s.readIssue(ctx, who, r.PathValue(\"key\"), trees, parts)\n")
    change("api/issue_queries.go", note, note + "\tif d, ok := ctx.Value(cShapedSecondControl{}).(time.Duration); ok && countSource == accesslog.CountSourceLive {\n\t\ttime.Sleep(d)\n\t}\n")
    with open(root + "api/issue_queries.go", "a") as f:
        f.write("\ntype cShapedSecondControl struct{}\n")
elif name == "fill-wait":
    change("refs/backlink_fill.go", "\tif _, err := w.Pool.Exec(ctx, `\n\t\tupdate public.issue_backlink_count_definitions set fill_started_at",
           "\tif started, err := w.Pool.Exec(ctx, `\n\t\tupdate public.issue_backlink_count_definitions set fill_started_at")
    change("refs/backlink_fill.go", "\t\treturn round, fmt.Errorf(\"start the fill of backlink count definition %s: %w\", w.Definition, err)\n\t}\n",
           "\t\treturn round, fmt.Errorf(\"start the fill of backlink count definition %s: %w\", w.Definition, err)\n\t} else if started.RowsAffected() == 1 {\n\t\ttime.Sleep(4 * time.Minute)\n\t}\n")
elif name == "sweep-stop":
    ranked = "\t\tissues, err := w.sweepRank(ctx)\n\t\tif err != nil {\n\t\t\treturn swept, err\n\t\t}\n"
    change("refs/backlink_sweep.go", ranked + "\t\tprogress.remaining = issues\n",
           ranked + "\t\tprogress.remaining = issues[:min(len(issues), " + stop_after + ")]\n")
elif name == "noform-delay":
    change("api/issue_queries.go", read,
           "\tctx := r.Context()\n\tif len(r.URL.Query()[\"referenced_by_count\"]) == 0 {\n\t\tctx = context.WithValue(ctx, cShapedSixthControl{}, true)\n\t}\n"
           "\tread, err := s.readIssue(ctx, who, r.PathValue(\"key\"), trees, parts)\n")
    change("api/issue_queries.go", "\tcase stored.Stored:\n", "\tcase stored.Stored:\n\t\tif ctx.Value(cShapedSixthControl{}) != nil {\n\t" + delay + "\t\t}\n")
    with open(root + "api/issue_queries.go", "a") as f:
        f.write("\ntype cShapedSixthControl struct{}\n")
else:
    sys.exit("no control " + name)
PYEOF
  head_diff "ctl-$1"
  build_server /work/head "/work/dispatch-$1"
  head_restore
}
if [ "$RECORD_STORED" = 1 ]; then
  for control in stored-delay fill-wait sweep-stop noform-delay; do control_build "$control"; done
fi
[ "$ROLE" != control ] || control_build live-delay-per-read
# readers.sql: the head's own statement of an issue's candidate readers (backlinkReadersSQL, which
# the head renders from its registry), counted, and the node kinds it binds, for each stored start's
# trace rule. The test opens no database, and with no DISPATCH_TEST_DATABASE_URL its TestMain makes
# no template on the Job's Postgres.
if [ "$RECORD_STORED" = 1 ]; then
  cp "$CSHAPED_DIR/readers_sql_test.go.txt" /work/head/packages/envoy/internal/dispatch/refs/zz_cshaped_readers_sql_test.go
  (cd /work/head/packages/envoy && env -u DISPATCH_TEST_DATABASE_URL -u BROKER_TEST_DATABASE_URL CSHAPED_READERS_OUT=/work \
    go test ./internal/dispatch/refs -run '^TestCshapedWriteReadersSQL$' -count=1) \
    > /work/readers-sql.log 2>&1 || { tail -n 40 /work/readers-sql.log; fail "write the head's candidate readers statement"; }
  head_restore
  say "READERS readers.sql sha256=$(sha256sum /work/readers.sql | cut -d' ' -f1) node-kinds=$(cat /work/node-kinds.txt)"
fi
# The landing (#6299): the harness holds no landing read, so a head that serves the route stops the
# Job rather than leave out the third form.
if ls /work/head/packages/envoy/internal/dispatch/api/route_api_v1_landing*+get.go > /dev/null 2>&1; then
  fail "the tested head serves GET /api/v1/landing (#6299): this harness holds no landing read"
fi
say "LANDING #6299 is not in the tested head (no GET /api/v1/landing route): the run's forms are today's page's and the read with no form, m = 30"

HEAD_BIN=/work/dispatch-head
BASE_BIN=/work/dispatch-base
case $ROLE in
  control) HEAD_BIN=/work/dispatch-live-delay-per-read ;;
  calibration) HEAD_BIN=/work/dispatch-base ;;
esac
cat > /work/stub-envoy.py << 'PYEOF'
STUB_ENVOY_SOURCE
PYEOF

q postgres 'create extension if not exists pg_stat_statements' > /dev/null || fail "pg_stat_statements on the head's Postgres"
q admin_b 'create extension if not exists pg_stat_statements' > /dev/null || fail "pg_stat_statements on the base's Postgres"
ISSUE_UNIONS=$(grep -oE 'union[[:space:]]+all' "$ORACLE" | wc -l)
THREE_RE=$(tr ' ' '|' <<< "$THREE")
read -ra THREE_LIST <<< "$THREE"

# route_issues <db>: each of the three routed to a session and claimed by it, so its read reads the
# roster.
route_issues() {
  q "$1" "update issues set route = 'session:00000000-0000-4000-8000-0000000c5aed',
    claimed_by = '{\"kind\":\"session\",\"id\":\"00000000-0000-4000-8000-0000000c5aed\"}', claimed_at = now()
    where key in ($(printf "'%s'," $THREE | sed 's/,$//'))" > /dev/null || fail "route the issues in $1"
}

# dry_copy: a small copy of the dry run's read, seeded, gated, settled by the base's server and
# dumped where restore_copy fetches the pinned dump.
dry_copy() {
  seed_copy dry_seed
  copy_gate dry_seed
  start_server dry-settle /work/dispatch-base dry_seed 8801
  settle dry_seed
  stop_server dry-settle
  pg_dump -Fc -h 127.0.0.1 -p 5432 -U postgres -d dry_seed -f /work/copy.dump || fail "dump the dry run's copy"
  fetch_object() { [ "$2" = /work/copy.dump ] && [ -s /work/copy.dump ] || fail "a dry run fetches nothing but its own dump"; }
  say "DRY copy dumped bytes=$(stat -c %s /work/copy.dump)"
}

# restore_live <db>: the pinned dump restored as restore_copy restores it, into the head's Postgres
# or, for a name ending _b, the base's; its restore files kept under the database's name.
restore_live() {
  local f schema
  if [[ $1 == *_b ]]; then
    (export PGPORT=$PG_B_PORT && restore_copy "$1") || fail "restore $1"
  else
    restore_copy "$1"
  fi
  # Each side's server applies its own migrations from the dump's at the Job's own commit: pgmigrate
  # records each applied file's name and sha256, and refuses at boot a copy migrated at another
  # commit whose migration files differ, so no copy may hold a migration newer than DUMP_SCHEMA.
  schema=$(q "$1" 'select max(version) from schema_migrations')
  [ "$schema" = "$DUMP_SCHEMA" ] || fail "the restored $1 is at schema $schema, not DUMP_SCHEMA $DUMP_SCHEMA"
  for f in restore.stdout restore.stderr restore.exit restore-catalog.json restore-inventory-result.json restore-server-settings.json restore-session-settings.json; do
    [ -f "/work/$f" ] && cp "/work/$f" "/work/$1-$f"
  done
  route_issues "$1"
}

# ---- the copy
[ "$DRY_RUN" = 0 ] || dry_copy
[ "$RECORD_STORED" = 0 ] || build_copy_templates
# run_live_sets: the live sets, from their databases' restores to the judgement. It runs after the
# record's other sets, so the record's sets with the counts stored come soon after copy_head's boot.
run_live_sets() {
restore_live "$LIVE_HEAD_DB"
restore_live "$LIVE_BASE_DB"
if [ "$ALTERNATE_SLOTS" = 1 ]; then
  q postgres "create database $ALT_BASE_DB template $LIVE_HEAD_DB" > /dev/null || fail "clone $LIVE_HEAD_DB as $ALT_BASE_DB"
  q admin_b "create database $ALT_HEAD_DB template $LIVE_BASE_DB" > /dev/null || fail "clone $LIVE_BASE_DB as $ALT_HEAD_DB"
  say "SLOTS alternate: slot a head over $LIVE_HEAD_DB (port 5432), base over $LIVE_BASE_DB (port $PG_B_PORT); slot b head over $ALT_HEAD_DB (port $PG_B_PORT), base over $ALT_BASE_DB (port 5432)"
fi
[ "$RECORD_STORED" = 1 ] || [ "$DRY_RUN" = 1 ] || copy_gate "$LIVE_HEAD_DB"
COMMENTED=$(q "$LIVE_HEAD_DB" "select key from public.issues where key not in ($(printf "'%s'," $THREE | sed 's/,$//')) order by key limit 1")
[ -n "$COMMENTED" ] || fail "the copy holds no issue but the three to comment on"
[ "$COMMENTED" = "$(q "$LIVE_BASE_DB" "select key from public.issues where key not in ($(printf "'%s'," $THREE | sed 's/,$//')) order by key limit 1")" ] ||
  fail "the head's and the base's copies name another issue to comment on"

# ---- the plan
plan_args=(-seed "$SEED" -role "$ROLE" -issues "$THREE" -forms "$LIVE_FORMS" -comment-per-start "$COMMENT_PER_START" -out /work/plan.json)
if [ -n "${SPLIT_PART:-}" ]; then plan_args+=(-split "$SPLIT_FILE" -part "$SPLIT_PART"); else plan_args+=(-kinds "$LIVE_KINDS"); fi
[ "$DRY_RUN" = 0 ] || plan_args+=(-dry-run)
if [ "$ATTRIBUTION_BLOCKS" != 0 ]; then
  plan_args+=(-attribution-blocks "$ATTRIBUTION_BLOCKS")
elif [ "$ALTERNATE_SLOTS" = 1 ]; then
  plan_args+=(-alternate-slots)
fi
if [ "$ROLE" = control ]; then
  : "${CONTROL_DELAYS:?the control role needs CONTROL_DELAYS, the delay table of the second control}"
  printf '%s\n' "$CONTROL_DELAYS" > /work/control-delays.json
  plan_args+=(-delays /work/control-delays.json)
fi
/work/loadgen cshaped-plan "${plan_args[@]}" | sed "s/^/$P-/"
[ "${PIPESTATUS[0]}" = 0 ] || fail "the plan"
say "PLAN sha256=$(sha256sum /work/plan.json | cut -d' ' -f1) commented=$COMMENTED"
IFS=$'\t' read -r SZ_WARMUP_START SZ_COMMENT SZ_BASE_FIRST SZ_WARM_UPS SZ_WARM SZ_MINUTE_READS SZ_MINUTE_SECONDS < <(jq -r '.sizes |
  [.warm_up_start_reads, .comment_reads, .base_first_seconds, .warm_ups, .warm_reads, .minute_reads, .minute_seconds] | @tsv' /work/plan.json)
declare -A DELAY=()
while IFS=$'\t' read -r kind issue ms; do DELAY["$kind|$issue"]=$ms; done < <(jq -r '(.delays // {}) | to_entries[] | .key as $k | .value | to_entries[] | [$k, .key, .value] | @tsv' /work/plan.json)

# ---- the live sets
now_ms() { local t=${EPOCHREALTIME/[.,]/}; NOW_MS=$((t / 1000)); }
LIVE_SEQ=0

# live_start <name> <binary> <db> <port> [VAR=value...]: start_server's server, its /healthz tried
# every 10 ms, so LIVE_HEALTHZ, the epoch ms of its first answer, is the moment each start's times
# count from.
live_start() {
  local name=$1 binary=$2 db=$3 port=$4 pid started
  shift 4
  mkdir -p "/work/home-$name" /work/web
  [ -f /work/web/index.html ] || echo '<!doctype html><title>corpus</title>' > /work/web/index.html
  env -i PATH="$PATH" HOME="/work/home-$name" TMPDIR=/work/tmp \
    DATABASE_URL="$(PGURL "$db")" DISPATCH_AGENT_TOKEN="corpus-$name" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$port" DISPATCH_SERVER_URL="http://127.0.0.1:$port" \
    DISPATCH_WEB_DIST=/work/web DISPATCH_NATS_DISABLED=1 DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_EMBEDDER_OFF=1 \
    ENVOY_URL=http://127.0.0.1:9 "$@" "$binary" > "/work/server-$name.log" 2>&1 &
  pid=$!
  echo "$pid" > "/work/pid-$name"
  eval "SERVER_${name//-/_}=$pid"
  started=$SECONDS
  while [ $((SECONDS - started)) -lt "${SERVER_BOOT_SECONDS:-1200}" ]; do
    if curl -fsS -o /dev/null "http://127.0.0.1:$port/healthz" 2> /dev/null; then
      now_ms
      LIVE_HEALTHZ=$NOW_MS
      say "SERVER $name up port=$port db=$db healthz_ms=$LIVE_HEALTHZ after=$((SECONDS - started))s $*"
      return 0
    fi
    kill -0 "$pid" 2> /dev/null || break
    sleep 0.01
  done
  tail -n 60 "/work/server-$name.log"
  fail "server $name"
}

# live_read <name> <port> <kind> <pair> <issue> <form> <delay> <seq>: one read as its page sends it
# (issue_query), its start and end on the client, the count it answered and curl's time_total in
# microseconds in the server's client file. In calibration and in a BB pair the base runs in the
# head's place, so its reads there are the base page's too. The second control's build reads its
# delay from X-Cshaped-Delay-Ms, which both sides are sent alike.
live_read() {
  local ua="cs26-$1-$3-$4-$5-$6-$8" body="/work/tmp/body-$1-$8" build=base out status total us=0 answer start t
  local -a delay=()
  if [[ $1 == h-* ]] && [ "$ROLE" != calibration ] && [ "$HEAD_SIDE_BASE" = 0 ]; then build=head; fi
  issue_query "$6" "$build"
  [ "$ROLE" != control ] || delay=(-H "X-Cshaped-Delay-Ms: $7")
  t=${EPOCHREALTIME/[.,]/}
  start=$((t / 1000))
  out=$(curl -sS -A "$ua" -H 'X-Dispatch-User: alice' -H 'Dispatch-Trees: 1' "${delay[@]}" -o "$body" -w '%{http_code} %{time_total}' \
    "http://127.0.0.1:$2/api/v1/issues/$5$ISSUE_QUERY" 2> /dev/null)
  t=${EPOCHREALTIME/[.,]/}
  status=${out%% *} total=${out#* }
  # curl writes time_total in seconds with six decimals.
  [[ $total =~ ^[0-9]+\.[0-9]{6}$ ]] && us=$((10#${total/./}))
  answer=$(jq -c '.referenced_by_count' "$body" 2> /dev/null)
  rm -f "$body"
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$ua" "$3" "$4" "$5" "$6" "$8" "$start" "$((t / 1000))" "${status:-0}" "$answer" "$7" "$us" \
    >> "/work/client-$1.tsv"
}

# live_done <name> <side> <healthz ms> <deadline ms>: whether a start's reads end, LIVE_ENDED whether
# they ended as planned. The head's end once its log names a committed count of each of the three
# (or, past FILL_SECONDS, unplanned); the base's, and the base's in the head's place, once the
# deadline after /healthz has passed. Both sides read the log and the clock after every read, so
# neither reads at another pace.
live_done() {
  local counted t
  counted=$(grep -E 'msg="dispatch: backlink count (stored|unchanged)"' "/work/server-$1.log" | grep -oE " issue=($THREE_RE)( |$)" | sort -u | wc -l)
  t=${EPOCHREALTIME/[.,]/}
  t=$((t / 1000 - $3))
  if [ "$2" = head ] && [ "$ROLE" != calibration ]; then
    if [ "$counted" -ge "${#THREE_LIST[@]}" ]; then LIVE_ENDED=true && return 0; fi
    if [ "$t" -ge $((FILL_SECONDS * 1000)) ]; then LIVE_ENDED=false && return 0; fi
    return 1
  fi
  if [ "$t" -ge "$4" ]; then LIVE_ENDED=true && return 0; fi
  return 1
}

# live_reset <name>: the head's database put back in a cutover's state in place (reset.sql), its
# state before and after printed.
live_reset() {
  say "RESET $1 found $(psql -X -q -tA -h 127.0.0.1 -p "$(pg_port "$LIVE_HEAD_DB")" -U postgres -d "$LIVE_HEAD_DB" -f "$CSHAPED_DIR/reset-state.sql")"
  psql -X -q -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$(pg_port "$LIVE_HEAD_DB")" -U postgres -d "$LIVE_HEAD_DB" -f "$CSHAPED_DIR/reset.sql" > "/work/reset-$1.out" 2>&1 ||
    { cat "/work/reset-$1.out"; fail "the reset before $1"; }
  say "RESET $1 state $(psql -X -q -tA -h 127.0.0.1 -p "$(pg_port "$LIVE_HEAD_DB")" -U postgres -d "$LIVE_HEAD_DB" -f "$CSHAPED_DIR/reset-state.sql")"
}

# live_autovacuum <name> <before|after>: the head Postgres's autovacuum workers and the reset tables'
# autovacuum and autoanalyze counts and times. After, an overlap is named where a worker held a
# reset table of the head's database at either reading or a count moved between them.
live_autovacuum() {
  local line before workers
  line=$(psql -X -q -tA -h 127.0.0.1 -p "$(pg_port "$LIVE_HEAD_DB")" -U postgres -d "$LIVE_HEAD_DB" -f "$CSHAPED_DIR/autovacuum.sql")
  printf '%s\n' "$line" > "/work/autovacuum-$1-$2.txt"
  say "AUTOVACUUM $1 $2 $line"
  [ "$2" = after ] || return 0
  before=$(cat "/work/autovacuum-$1-before.txt")
  workers=$(grep -ohE 'worker=[^ ]+' "/work/autovacuum-$1-before.txt" "/work/autovacuum-$1-after.txt" | grep -E ":$LIVE_HEAD_DB:.*issue_backlink|:$LIVE_HEAD_DB:.*duty_passes" | sort -u | paste -sd' ')
  if [ "${before##* counts=}" != "${line##* counts=}" ] || [ -n "$workers" ]; then
    say "AUTOVACUUM $1 overlap=yes reset-table workers: ${workers:-none}; counts before: ${before##* counts=}; after: ${line##* counts=}"
  else
    say "AUTOVACUUM $1 overlap=no"
  fi
}

# live_av_workers: the autovacuum workers running on either instance, each P1:<pid>:<database> or
# P2:<pid>:<database>, empty where none runs.
live_av_workers() {
  local p1 p2
  p1=$(q postgres "select string_agg('P1:' || pid || ':' || coalesce(datname, '-'), ' ' order by pid) from pg_catalog.pg_stat_activity where backend_type = 'autovacuum worker'") ||
    fail "read P1's autovacuum workers"
  p2=$(q admin_b "select string_agg('P2:' || pid || ':' || coalesce(datname, '-'), ' ' order by pid) from pg_catalog.pg_stat_activity where backend_type = 'autovacuum worker'") ||
    fail "read P2's autovacuum workers"
  echo $p1 $p2
}

# live_boundary <pair>: the attribution Job's boundary before a pair, after its reset. Both instances
# take a CHECKPOINT; the pair's servers then start once neither instance has run an autovacuum
# worker for 10 s in a row, or after more than 1,800 s of waiting, which loses the pair: its BOUNDARY
# line, which /work/attribution-boundaries.log keeps for the judge, says quiet=no. Where a worker
# ran, both take one more CHECKPOINT, so that worker's writes are flushed before the pair too.
live_boundary() {
  local seen='' workers t0 quiet_since='' quiet=yes line
  q postgres checkpoint > /dev/null && q admin_b checkpoint > /dev/null || fail "the checkpoint before pair $1"
  now_ms
  t0=$NOW_MS
  while :; do
    workers=$(live_av_workers) || fail "read the autovacuum workers before pair $1: $workers"
    now_ms
    if [ -n "$workers" ]; then
      seen="$seen $workers"
      quiet_since=''
    else
      [ -n "$quiet_since" ] || quiet_since=$NOW_MS
      [ $((NOW_MS - quiet_since)) -lt 10000 ] || break
    fi
    if [ $((NOW_MS - t0)) -gt 1800000 ]; then
      quiet=no
      break
    fi
    sleep 1
  done
  if [ -n "$seen" ]; then
    q postgres checkpoint > /dev/null && q admin_b checkpoint > /dev/null || fail "the second checkpoint before pair $1"
  fi
  line="BOUNDARY pair=$1 checkpoint=P1,P2 autovacuum_workers_seen=[$(tr ' ' '\n' <<< "$seen" | sed '/^$/d' | sort -u | paste -sd' ')] waited=$(((NOW_MS - t0) / 1000))s quiet=$quiet"
  printf '%s\n' "$line" >> /work/attribution-boundaries.log
  say "$line"
}

# live_log_statements: from here every session on the four databases that does not opt out has
# each statement logged with its duration (log_min_duration_statement = 0). The harness's own
# sessions opt out (PGOPTIONS), since its reset's deletes would read as the count loops' writes.
live_log_statements() {
  local db admin
  export PGOPTIONS='-c log_min_duration_statement=-1'
  for db in "$LIVE_HEAD_DB" "$ALT_BASE_DB" "$LIVE_BASE_DB" "$ALT_HEAD_DB"; do
    admin=postgres
    [ "$(pg_port "$db")" = 5432 ] || admin=admin_b
    q "$admin" "alter database $db set log_min_duration_statement = 0" > /dev/null || fail "log every statement on $db"
    say "STATEMENT-LOG db=$db port=$(pg_port "$db") settings=$(q "$admin" "select array_to_string(s.setconfig, ',') from pg_catalog.pg_db_role_setting s
      join pg_catalog.pg_database d on d.oid = s.setdatabase where d.datname = '$db' and s.setrole = 0")"
  done
}

# live_admin <side>: the admin database of the instance the side's database is on, whose
# pg_stat_statements the side's traces read.
live_admin() { if [ "$(pg_port "$(live_db "$1")")" = 5432 ]; then echo postgres; else echo admin_b; fi; }
live_db() { if [ "$1" = head ]; then echo "$LIVE_HEAD_DB"; else echo "$LIVE_BASE_DB"; fi; }
live_trace_reset() { q "$(live_admin "$1")" 'select pg_stat_statements_reset()' > /dev/null || fail "reset the $1's statements"; }

# live_trace <side> <name>: the statements the side's database ran since its reset, by total time,
# in /work/trace-<name>.txt, and the calls of the issue's count statement.
live_trace() {
  local admin db
  admin=$(live_admin "$1") db=$(live_db "$1")
  q "$admin" "select s.calls || ' ' || round(s.total_exec_time::numeric, 1) || ' ' || round(s.mean_exec_time::numeric, 2) || ' ' ||
      left(regexp_replace(s.query, '\s+', ' ', 'g'), 200)
    from pg_stat_statements s join pg_database d on d.oid = s.dbid where d.datname = '$db' order by s.total_exec_time desc limit 20" > "/work/trace-$2.txt"
  say "TRACE $2 issue-count-statement calls=$(q "$admin" "select coalesce(sum(s.calls), 0) from pg_stat_statements s join pg_database d on d.oid = s.dbid
    where d.datname = '$db' and s.query like '%) edge (to_id) group by to_id%' and regexp_count(s.query, 'union\s+all') = $ISSUE_UNIONS") statements=$(wc -l < "/work/trace-$2.txt")"
}

# live_qnull <db>: each of the three's Q(NULL) as a JSON object.
live_qnull() {
  local k parts=()
  for k in $THREE; do parts+=("\"$k\":$(qnull "$1" "$k")"); done
  printf '{%s}' "$(IFS=,; echo "${parts[*]}")"
}

# live_record <name> <meta json>: the start's client reads joined to its server's log.
live_record() {
  printf '%s\n' "$2" > "/work/meta-$1.json"
  /work/loadgen cshaped-start -meta "/work/meta-$1.json" -client "/work/client-$1.tsv" -log "/work/server-$1.log" -issues "$THREE" \
    -starts /work/live-starts.jsonl -reads /work/live-reads.jsonl | sed "s/^/$P-/"
  [ "${PIPESTATUS[0]}" = 0 ] || fail "record the start $1"
}

# live_meta <kind> <pair> <side> <form> <name> <healthz> <first end> <comments json> <qnull json>
# <cuts from> <plan cuts json> <deadline> <ended> [comment wait json]
live_meta() {
  jq -cn --arg kind "$1" --argjson pair "$2" --arg side "$3" --arg form "$4" --arg name "$5" --argjson healthz "$6" \
    --argjson first_end "$7" --argjson comments "$8" --argjson qnull "$9" --arg cuts_from "${10}" --argjson plan_cuts "${11}" \
    --argjson deadline "${12}" --argjson ended "${13}" --argjson waits "${14:-null}" \
    '{kind: $kind, pair: $pair, side: $side, form: $form, name: $name, healthz_ms: $healthz, first_end_ms: $first_end,
      comment_sent_ms: $comments, qnull: $qnull, cuts_from: $cuts_from, plan_cuts: $plan_cuts, deadline_ms: $deadline, ended: $ended,
      comment_wait: $waits}'
}

# live_warmup <side> [slot]: before the side's first timed start, a server of that side, the head's
# with its worker off, starts once on its restored copy (the head's applies its own migrations, the
# base's its migration and its start-up refresh), reads each issue in each form, settles, reads the
# block-index loop's version of every document once (version_read, corpus.sh), stays up until the ask
# kept count is settled (kept_settle), stops; then the database is vacuumed and analyzed. Every timed
# start after it begins on that settled count. With ALTERNATE_SLOTS=1 each side is warmed on slot b's
# database too (h-warmup-b, b-warmup-a).
live_warmup() {
  local side=$1 slot=${2:-a} name binary db port before hz k f n suffix=''
  local -a env=()
  live_slot "$slot"
  if [ "$slot" = b ]; then
    suffix=-b
    [ "$side" = head ] || suffix=-a
  fi
  if [ "$side" = head ]; then
    name=h-warmup$suffix binary=$HEAD_BIN db=$LIVE_HEAD_DB env=(DISPATCH_TEST_BACKLINK_WORKER=0 "${HEAD_PASSES_ENV[@]}")
  else
    name=b-warmup$suffix binary=$BASE_BIN db=$LIVE_BASE_DB
  fi
  port=$(live_port "$db" 8875)
  before=$(q "$db" 'select max(version) from schema_migrations')
  : > "/work/client-$name.tsv"
  live_start "$name" "$binary" "$db" "$port" "${env[@]}"
  hz=$LIVE_HEALTHZ
  say "WARMUP $name applied=$(q "$db" "select coalesce(string_agg(version::text, ',' order by version), 'none') from schema_migrations where version > '$before'")"
  for k in $THREE; do
    for f in $LIVE_FORMS; do
      for n in $(seq 1 "$SZ_WARMUP_START"); do
        LIVE_SEQ=$((LIVE_SEQ + 1))
        live_read "$name" "$port" warmstart -1 "$k" "$f" 0 "$LIVE_SEQ"
      done
    done
  done
  settle_traced "$db"
  version_read "$name" "$db"
  kept_settle "$name" "$KEPT_SETTLE_SECONDS" -h 127.0.0.1 -p "$(pg_port "$db")" -U postgres -d "$db" ||
    fail "the ask kept count of $db did not settle in the $side's warm-up start"
  stop_server "$name"
  q "$db" 'vacuum analyze' > /dev/null || fail "vacuum analyze $db"
  live_record "$name" "$(live_meta warmstart -1 "$side" '' "$name" "$hz" 0 '{}' "$(live_qnull "$db")" none '[]' 0 true)"
}

# live_cuts_from <side> <kind>: where a start's cuts come from. The head's own count log gives them,
# except in the calibration role, whose base in the head's place logs no count: there the head's
# first reads take the recorded cuts the plan drew, and its comment starts take none, as the base's
# starts do. TestCshapedScriptCutsFrom runs this function.
live_cuts_from() {
  if [ "$1" != head ]; then
    echo none
  elif [ "$ROLE" != calibration ]; then
    echo log
  elif [ "$2" = first ]; then
    echo plan
  else
    echo none
  fi
}

# diag_sample_start <name>: in the diagnostic role, loadgen cshaped-sample for the start, begun
# before the server and ready (its first line written) before it starts, so its connects fall in
# no read; it samples both Postgres servers whichever side starts. diag_sample_stop ends it.
diag_sample_start() {
  local waited=0
  [ "$ROLE" = diagnostic ] || return 0
  /work/loadgen cshaped-sample -out "/work/sample-$1.jsonl" -interval 100ms -server-pid-file "/work/pid-$1" \
    -pg "head=/work/pg/postmaster.pid=$(PGURL postgres)" -pg "base=/work/pg-b/postmaster.pid=$(PGURL admin_b)" 2> "/work/sample-$1.err" &
  DIAG_SAMPLER=$!
  until [ -s "/work/sample-$1.jsonl" ]; do
    kill -0 "$DIAG_SAMPLER" 2> /dev/null || { cat "/work/sample-$1.err"; fail "the sampler of $1"; }
    [ "$waited" -lt 100 ] || fail "the sampler of $1 wrote no sample in 10 s"
    sleep 0.1
    waited=$((waited + 1))
  done
}
diag_sample_stop() {
  [ -n "${DIAG_SAMPLER:-}" ] || return 0
  kill "$DIAG_SAMPLER" 2> /dev/null
  wait "$DIAG_SAMPLER" 2> /dev/null
  DIAG_SAMPLER=
}

# live_await_count <name> <issue> <sent epoch ms>: after a head comment start's reads, waits until
# the start's log names a count of the issue committed after its comment, or 2 s, and prints how
# the wait ended: committed or none-in-2s.
live_await_count() {
  local log=/work/server-$1.log issue=$2 sent=$3 deadline at
  now_ms
  deadline=$((NOW_MS + 2000))
  while :; do
    for at in $(grep -E 'msg="dispatch: backlink count (stored|unchanged)"' "$log" | grep -F " issue=$issue " | grep -oE 'committed_at=[^ ]+' | cut -d= -f2); do
      [ "$(date -u -d "$at" +%s%3N)" -le "$sent" ] || { echo committed; return; }
    done
    now_ms
    [ "$NOW_MS" -lt "$deadline" ] || { echo none-in-2s; return; }
    sleep 0.02
  done
}

# live_side_start <side> <kind> <pair> <form> <deadline ms> [plan cuts json] [issue]: one side's
# start of the first reads or of the reads after a comment, whose comment cites the one issue given
# or else the three in turn. A head start begins in a cutover's state. With one comment a start, a
# head start stays up after its reads until its issue's count commits, or 2 s (live_await_count).
live_side_start() {
  local side=$1 kind=$2 pair=$3 form=$4 deadline=$5 plan_cuts=${6:-[]} cited=${7:-$THREE} name binary db port hz first_end=0 cuts_from k f n status
  local comments='{}' sent=() waits=null sent_ms
  local -a pids=() env=()
  cuts_from=$(live_cuts_from "$side" "$kind")
  if [ "$side" = head ]; then
    name="h-$kind-$pair" binary=$HEAD_BIN db=$LIVE_HEAD_DB
    env=("${HEAD_PASSES_ENV[@]}")
    [ "$DIAG_HEAD_WORKER" = on ] || env+=(DISPATCH_TEST_BACKLINK_WORKER=0)
  else
    name="b-$kind-$pair" binary=$BASE_BIN db=$LIVE_BASE_DB
  fi
  port=$(live_port "$db" 8871)
  [ "$cuts_from" = plan ] || plan_cuts='[]'
  if [ "$side" = head ] && [ "$ROLE" != calibration ]; then
    live_reset "$name"
    live_autovacuum "$name" before
  fi
  live_trace_reset "$side"
  : > "/work/client-$name.tsv"
  LIVE_ENDED=false
  diag_sample_start "$name"
  live_start "$name" "$binary" "$db" "$port" "${env[@]}"
  hz=$LIVE_HEALTHZ
  if [ "$kind" = first ]; then
    for k in $THREE; do
      LIVE_SEQ=$((LIVE_SEQ + 1))
      live_read "$name" "$port" first "$pair" "$k" "$form" "${DELAY["first|$k"]:-0}" "$LIVE_SEQ"
    done
    now_ms
    first_end=$NOW_MS
    # With the head's worker off no count commits, so no start has a cut: both sides end after the
    # first reads, and the until sets get no pair.
    [ "$DIAG_HEAD_WORKER" = on ] || LIVE_ENDED=true
    while [ "$DIAG_HEAD_WORKER" = on ]; do
      for k in $THREE; do
        for f in $LIVE_FORMS; do
          LIVE_SEQ=$((LIVE_SEQ + 1))
          live_read "$name" "$port" loop "$pair" "$k" "$f" "${DELAY["until|$k"]:-0}" "$LIVE_SEQ"
          live_done "$name" "$side" "$hz" "$deadline" && break 3
        done
      done
    done
  else
    for k in $cited; do
      now_ms
      sent_ms=$NOW_MS
      sent+=("\"$k\":$sent_ms")
      status=$(curl -sS --max-time 300 -o /dev/null -w '%{http_code}' -A "cs26-$name-write-$k" -H 'X-Dispatch-User: alice' -H 'Content-Type: application/json' \
        -X POST --data-binary "{\"body\":\"c-shaped cites dispatch://$k.\"}" "http://127.0.0.1:$port/api/v1/issues/$COMMENTED/comments")
      [ "$status" = 201 ] || say "WRITE $name $k answered $status"
      pids=()
      for n in $(seq 1 "$SZ_COMMENT"); do
        LIVE_SEQ=$((LIVE_SEQ + 1))
        live_read "$name" "$port" comment "$pair" "$k" "$form" "${DELAY["comment|$k"]:-0}" "$LIVE_SEQ" &
        pids+=($!)
      done
      wait "${pids[@]}"
      if [ "$side" = head ] && [ "$COMMENT_PER_START" = one ]; then
        waits=$(jq -c --arg k "$k" --arg w "$(live_await_count "$name" "$k" "$sent_ms")" '. + {($k): $w}' <<< "$waits")
      fi
    done
    comments=$(printf '{%s}' "$(IFS=,; echo "${sent[*]}")")
    LIVE_ENDED=true
  fi
  diag_sample_stop
  [ "$side" != head ] || [ "$ROLE" = calibration ] || live_autovacuum "$name" after
  stop_server "$name"
  live_trace "$side" "$name"
  live_record "$name" "$(live_meta "$kind" "$pair" "$side" "$form" "$name" "$hz" "$first_end" "$comments" "$(live_qnull "$db")" "$cuts_from" "$plan_cuts" "$deadline" "$LIVE_ENDED" "$waits")"
}

# live_last_cut <pair>: the last of the head start's three cuts, in ms after its /healthz.
live_last_cut() {
  jq -s --argjson pair "$1" '[.[] | select(.kind == "first" and .side == "head" and .pair == $pair)] | last | .cuts // {} | [.[]] | max // empty' /work/live-starts.jsonl
}

# live_first_kind and live_comment_kind: each pair's two starts in the seed's order, on the pair's
# slot (a where the plan does not alternate).
live_first_kind() {
  local pair form head_first slot cuts plan_cuts deadline
  while IFS=$'\t' read -r pair form head_first slot cuts; do
    live_slot "$slot"
    plan_cuts="[${cuts}]"
    deadline=$((SZ_BASE_FIRST * 1000))
    if [ "$head_first" = true ]; then
      if [ "$ROLE" = calibration ]; then
        live_side_start head first "$pair" "$form" "$(jq 'max' <<< "$plan_cuts")" "$plan_cuts"
      else
        live_side_start head first "$pair" "$form" 0
      fi
      deadline=$(live_last_cut "$pair")
      [ -n "$deadline" ] || deadline=$((SZ_BASE_FIRST * 1000))
      live_side_start base first "$pair" "$form" "$deadline"
    else
      live_side_start base first "$pair" "$form" "$deadline"
      if [ "$ROLE" = calibration ]; then
        live_side_start head first "$pair" "$form" "$(jq 'max' <<< "$plan_cuts")" "$plan_cuts"
      else
        live_side_start head first "$pair" "$form" 0
      fi
    fi
  done < <(jq -r '.first[] | [.pair, .form, .head_first, (.head_slot // "a"), ((.cuts // []) | map(tostring) | join(","))] | @tsv' /work/plan.json)
  live_slot a
}

live_comment_kind() {
  local pair form head_first slot issue
  while IFS=$'\t' read -r pair form head_first slot issue; do
    live_slot "$slot"
    if [ "$head_first" = true ]; then
      live_side_start head comment "$pair" "$form" 0 '[]' "$issue"
      live_side_start base comment "$pair" "$form" 0 '[]' "$issue"
    else
      live_side_start base comment "$pair" "$form" 0 '[]' "$issue"
      live_side_start head comment "$pair" "$form" 0 '[]' "$issue"
    fi
  done < <(jq -r '.comment[] | [.pair, .form, .head_first, (.head_slot // "a"), (.issue // "")] | @tsv' /work/plan.json)
  live_slot a
}

# live_held <warm|minute>: the held kinds, with the head's worker off over a cutover's state, so no
# count of its definition is stored, a head and a base server up at once: one start a side for the
# whole kind (start pair -1), or, with ALTERNATE_SLOTS=1, one start a side for each pair on the pair's
# slot. The minute reads keep one schedule from the kind's first start either way, so a pair's
# restart falls in the minute after its previous pair's last read.
live_held() {
  local kind=$1 pair slot
  HELD_T0=
  if [ "$ALTERNATE_SLOTS" = 1 ]; then
    while IFS=$'\t' read -r pair slot; do
      live_slot "$slot"
      live_held_start "$kind" "$pair"
    done < <(jq -r --arg kind "$kind" '[.[$kind][] | {pair, head_slot}] | unique_by(.pair) | .[] | [.pair, .head_slot] | @tsv' /work/plan.json)
    live_slot a
  else
    live_held_start "$kind" -1
  fi
}

# live_held_start <warm|minute> <start pair>: one held start a side, for every pair of the kind
# (start pair -1) or for that pair alone, each server on its database's instance's port.
live_held_start() {
  local kind=$1 start=$2 sfx='' hz_h hz_b pair issue form head_first minute at side order n port hport bport head_bin=$HEAD_BIN
  local -a head_env=(DISPATCH_TEST_BACKLINK_WORKER=0)
  [ "$start" = -1 ] || sfx="-$start"
  [ "$HEAD_SIDE_BASE" = 0 ] || { head_bin=$BASE_BIN; head_env=(); }
  hport=$(live_port "$LIVE_HEAD_DB" 8873) bport=$(live_port "$LIVE_BASE_DB" 8873)
  [ "$ROLE" = calibration ] || [ "$HEAD_SIDE_BASE" = 1 ] || live_reset "h-$kind$sfx"
  [ "$ATTRIBUTION_BLOCKS" = 0 ] || live_boundary "$start"
  [ "$ROLE" = calibration ] || [ "$HEAD_SIDE_BASE" = 1 ] || live_autovacuum "h-$kind$sfx" before
  live_trace_reset head
  live_trace_reset base
  : > "/work/client-h-$kind$sfx.tsv"
  : > "/work/client-b-$kind$sfx.tsv"
  live_start "h-$kind$sfx" "$head_bin" "$LIVE_HEAD_DB" "$hport" "${head_env[@]}"
  hz_h=$LIVE_HEALTHZ
  live_start "b-$kind$sfx" "$BASE_BIN" "$LIVE_BASE_DB" "$bport"
  hz_b=$LIVE_HEALTHZ
  if [ "$kind" = warm ]; then
    while IFS=$'\t' read -r pair issue form head_first; do
      order="head base"
      [ "$head_first" = true ] || order="base head"
      for side in $order; do
        port=$hport
        [ "$side" = head ] || port=$bport
        for n in $(seq 1 "$SZ_WARM_UPS"); do
          LIVE_SEQ=$((LIVE_SEQ + 1))
          live_read "${side:0:1}-warm$sfx" "$port" warmup "$pair" "$issue" "$form" "${DELAY["warm|$issue"]:-0}" "$LIVE_SEQ"
        done
        for n in $(seq 1 "$SZ_WARM"); do
          LIVE_SEQ=$((LIVE_SEQ + 1))
          live_read "${side:0:1}-warm$sfx" "$port" warm "$pair" "$issue" "$form" "${DELAY["warm|$issue"]:-0}" "$LIVE_SEQ"
        done
      done
    done < <(jq -r --argjson p "$start" '.warm[] | select($p < 0 or .pair == $p) | [.pair, .issue, .form, .head_first] | @tsv' /work/plan.json)
  else
    [ -n "$HELD_T0" ] || { now_ms; HELD_T0=$NOW_MS; }
    # A pair's minutes stay a minute apart: a boundary that ends after the pair's first read was due
    # moves the rest of the schedule later by its overrun.
    if [ "$ATTRIBUTION_BLOCKS" != 0 ]; then
      now_ms
      at=$((HELD_T0 + start * SZ_MINUTE_READS * SZ_MINUTE_SECONDS * 1000))
      if [ "$NOW_MS" -gt "$at" ]; then
        say "SCHEDULE pair=$start its boundary ended $((NOW_MS - at)) ms after its first read was due: the schedule moves that much later"
        HELD_T0=$((HELD_T0 + NOW_MS - at))
      fi
    fi
    while IFS=$'\t' read -r pair minute issue form head_first; do
      at=$((HELD_T0 + (pair * SZ_MINUTE_READS + minute) * SZ_MINUTE_SECONDS * 1000))
      now_ms
      [ "$NOW_MS" -ge "$at" ] || sleep "$(printf '%d.%03d' $(((at - NOW_MS) / 1000)) $(((at - NOW_MS) % 1000)))"
      order="head base"
      [ "$head_first" = true ] || order="base head"
      for side in $order; do
        port=$hport
        [ "$side" = head ] || port=$bport
        LIVE_SEQ=$((LIVE_SEQ + 1))
        live_read "${side:0:1}-minute$sfx" "$port" minute "$pair" "$issue" "$form" "${DELAY["minute|$issue"]:-0}" "$LIVE_SEQ"
      done
    done < <(jq -r --argjson p "$start" '.minute[] | select($p < 0 or .pair == $p) | .pair as $q | .minute as $m | .reads[] | [$q, $m, .issue, .form, .head_first] | @tsv' /work/plan.json)
  fi
  [ "$ROLE" = calibration ] || [ "$HEAD_SIDE_BASE" = 1 ] || live_autovacuum "h-$kind$sfx" after
  stop_server "h-$kind$sfx"
  stop_server "b-$kind$sfx"
  live_trace head "h-$kind$sfx"
  live_trace base "b-$kind$sfx"
  live_record "h-$kind$sfx" "$(live_meta "$kind" "$start" head '' "h-$kind$sfx" "$hz_h" 0 '{}' "$(live_qnull "$LIVE_HEAD_DB")" none '[]' 0 true)"
  live_record "b-$kind$sfx" "$(live_meta "$kind" "$start" base '' "b-$kind$sfx" "$hz_b" 0 '{}' "$(live_qnull "$LIVE_BASE_DB")" none '[]' 0 true)"
}

: > /work/live-starts.jsonl
: > /work/live-reads.jsonl
[ "$ATTRIBUTION_BLOCKS" = 0 ] || : > /work/attribution-boundaries.log
live_warmup head
live_warmup base
if [ "$ALTERNATE_SLOTS" = 1 ]; then
  live_warmup head b
  live_warmup base b
  live_slot a
fi
[ "$ATTRIBUTION_BLOCKS" = 0 ] || live_log_statements
for kind in $LIVE_KINDS; do
  say "LIVE kind=$kind started"
  case $kind in
    first) live_first_kind ;;
    comment) live_comment_kind ;;
    warm | minute) live_held "$kind" ;;
    *) fail "no kind $kind" ;;
  esac
  say "LIVE kind=$kind ended"
done
for db in live live_b $([ "$ALTERNATE_SLOTS" = 0 ] || echo "$ALT_HEAD_DB $ALT_BASE_DB"); do drains after-runs "$db"; done
if [ "$ATTRIBUTION_BLOCKS" = 0 ]; then
  /work/loadgen cshaped-judge -plan /work/plan.json -starts /work/live-starts.jsonl -reads /work/live-reads.jsonl -out /work/live-judgement.json |
    sed "s/^/$P-/"
  [ "${PIPESTATUS[0]}" = 0 ] || fail "the judgement of the live sets"
else
  /work/loadgen cshaped-attribution -plan /work/plan.json -reads /work/live-reads.jsonl -statements "$CSHAPED_DIR/attribution-statements.txt" \
    -pg-log /work/pg.log -pg-log /work/pg-b.log -p1-head live -p1-base "$ALT_BASE_DB" -p2-head "$ALT_HEAD_DB" -p2-base live_b \
    -boundaries /work/attribution-boundaries.log -out /work/attribution.json | sed "s/^/$P-/"
  [ "${PIPESTATUS[0]}" = 0 ] || fail "the attribution judgement"
  say "ATTRIBUTION-LOGS pg.log bytes=$(stat -c %s /work/pg.log) pg-b.log bytes=$(stat -c %s /work/pg-b.log) (both in the evidence)"
fi
}

# fill_run <name> <binary> <db> <port> [VAR=value...]: the server started (with the settings given),
# the slot samples in /work/locks-<name>.txt, until the fill's end (or FILL_SECONDS): each sample's
# time, the fill slots held and the backends holding them, which are the count transactions at
# once, since one count may hold several slots.
fill_run() {
  local name=$1 binary=$2 db=$3 port=$4 t0 sampler ended=0
  printf '%s\n' "select (extract(epoch from clock_timestamp()) * 1000)::bigint, count(*), count(distinct pid) from pg_catalog.pg_locks where locktype = 'advisory' and classid = $FILL_CLASSID and objsubid = 2 and granted" '\watch 0.1' |
    psql -X -q -tA -F ' ' -h 127.0.0.1 -p 5432 -U postgres -d postgres > "/work/locks-$name.txt" 2>&1 &
  sampler=$!
  start_server "$name" "$binary" "$db" "$port" "${@:5}"
  t0=$SECONDS
  while [ $((SECONDS - t0)) -lt "$FILL_SECONDS" ]; do
    ended=$(q "$db" "select count(*) from public.issue_backlink_count_definitions where fill_ended_at is not null" 2> /dev/null)
    [ "${ended:-0}" -ge 1 ] && break
    sleep 1
  done
  kill "$sampler" 2> /dev/null
  wait "$sampler" 2> /dev/null
  say "FILL $name ended=${ended:-0} $(q "$db" "select 'fill_started_at=' || fill_started_at || ' fill_ended_at=' || coalesce(fill_ended_at::text, 'none')
    || ' length_s=' || coalesce(round(extract(epoch from fill_ended_at - fill_started_at)::numeric, 3)::text, 'none')
    || ' first_sweep_started_at=' || coalesce(first_sweep_started_at::text, 'none') from public.issue_backlink_count_definitions")"
}
# fill_times <name> <db>: the time from the fill's start until it counted each of the three and every
# issue, against 3 and 30 minutes; sets T_THREE, the latest of the three.
fill_times() {
  local name=$1 db=$2 k t
  T_THREE=0
  for k in $THREE; do
    t=$(q "$db" "select coalesce(round(extract(epoch from c.first_counted_at - d.fill_started_at)::numeric, 3)::text, 'none') from public.issue_backlink_count_definitions d left join public.issue_backlink_counts c on c.definition_id = d.id and c.part = '' and c.issue_key = '$k'")
    say "FILL $name $k counted_after_s=$t bound=180 $([ "$t" != none ] && python3 -c "import sys; sys.exit(0 if $t <= 180 else 1)" && echo pass || echo FAIL)"
    [ "$t" = none ] && T_THREE=none
    [ "$T_THREE" = none ] || T_THREE=$(python3 -c "print(max($T_THREE, $t))")
  done
  t=$(q "$db" "select coalesce(round(extract(epoch from fill_ended_at - fill_started_at)::numeric, 3)::text, 'none') from public.issue_backlink_count_definitions")
  say "FILL $name every-issue length_s=$t bound=1800 $([ "$t" != none ] && python3 -c "import sys; sys.exit(0 if $t <= 1800 else 1)" && echo pass || echo FAIL) issues_counted=$(q "$db" "select count(distinct issue_key) from public.issue_backlink_counts where part = ''") of $(q "$db" 'select count(*) from public.issues') links_all=$(awk '{s += $3} END {print s + 0}' /work/ranked.txt)"
}
# The sets the record Job carries beside the live sets run first, soon after copy_head's boot, as H6
# ran them: a server over copy_head's counts sweeps every issue at its start on a UTC day the template
# has not served (refs.RunBacklinkSweep), which would put the sweep's count statements beside these
# sets' reads.
if [ "$RECORD_STORED" = 1 ]; then
# ---- The head with the counts stored. Every set of it is traced: no read may send the count
# statement, but the worker's own counts after a comment, which the calibration measures.
DEFAULT_PASSES=$(sed -n 's/^\tbacklinkCountPassesShipped *= *\([0-9]*\)$/\1/p' /work/head/packages/envoy/cmd/dispatch/settings_backlink_count.go)
[ -n "$DEFAULT_PASSES" ] || fail "read the build's default passes (backlinkCountPassesShipped)"
say "PASSES the build's default DISPATCH_BACKLINK_COUNT_PASSES=$DEFAULT_PASSES (cmd/dispatch/settings_backlink_count.go)"
# read_issue <port> <form> <ua> <key>: one read of the head as the form's page sends it
# (issue_query); prints the status and the answered referenced_by_count.
read_issue() {
  local out status
  issue_query "$2" head
  out=$(mktemp /work/tmp/answer.XXXXXX)
  status=$(curl -sS -A "$3" -H 'X-Dispatch-User: alice' -H 'Dispatch-Trees: 1' -o "$out" -w '%{http_code}' \
    "http://127.0.0.1:$1/api/v1/issues/$4$ISSUE_QUERY")
  echo "$status $(jq -c '.referenced_by_count' "$out" 2> /dev/null)"
  rm -f "$out"
}
reset_trace() { q postgres 'select pg_stat_statements_reset()' > /dev/null; }
# The issue's count statement is the oracle's ISSUE_UNIONS unions: the head's live statement is the
# base's.
issue_calls() {
  q postgres "select coalesce(sum(s.calls), 0) from pg_stat_statements s join pg_database d on d.oid = s.dbid
    where d.datname = '$1' and s.query like '%) edge (to_id) group by to_id%' and regexp_count(s.query, 'union\s+all') = $ISSUE_UNIONS"
}
trace() { # trace <db> <label>
  q postgres "select s.calls, round(s.total_exec_time::numeric, 1), round(s.mean_exec_time::numeric, 2),
      left(regexp_replace(s.query, '\s+', ' ', 'g'), 140)
    from pg_stat_statements s join pg_database d on d.oid = s.dbid
    where d.datname = '$1' order by s.total_exec_time desc limit 12" | sed "s/^/$P-TRACE $2 /"
  issue_calls "$1" > "/work/trace-$2.calls"
  say "TRACE $2 issue-count-statement calls=$(cat "/work/trace-$2.calls")"
}
# trace_verdict <label>: no read of the set sent the issue's count statement.
trace_verdict() {
  local calls
  calls=$(cat "/work/trace-$1.calls")
  say "VERDICT trace $1 issue-count-statement calls=$calls want=0 $([ "$calls" = 0 ] && echo pass || echo FAIL)"
}
stored_lines() { grep -c 'msg="dispatch: backlink count stored"' "/work/server-$1.log"; }
# worker_still <server>: waits (at most 60 s) until its worker stored no count for 3 s.
worker_still() {
  local last now still=0
  last=$(stored_lines "$1")
  for _ in $(seq 1 120); do
    sleep 0.5
    now=$(stored_lines "$1")
    if [ "$now" = "$last" ]; then still=$((still + 1)); else last=$now still=0; fi
    [ "$still" -ge 6 ] && return 0
  done
}
# set_result <server> <ua prefix> <label>: the set's reads, p50, p90 and max, its answers other than
# 200, each read's count source and roster wait, and each read above 200 ms with its parts;
# /work/set-<label>.all keeps "<elapsed> <status> <source> <ua>".
set_result() {
  elapsed_src "$1" "$2" > "/work/set-$3.all"
  awk '$2 == 200 {print $1}' "/work/set-$3.all" > "/work/set-$3.txt"
  say "SET $3 reads=$(wc -l < "/work/set-$3.all") ok=$(wc -l < "/work/set-$3.txt") p50=$(p 50 < "/work/set-$3.txt") p90=$(p 90 < "/work/set-$3.txt") max=$(p 100 < "/work/set-$3.txt") non200=$(awk '$2 != 200' "/work/set-$3.all" | wc -l) elapsed_ms=[$(awk '{print $1}' "/work/set-$3.all" | paste -sd,)]"
  say "SOURCES $3 $(awk '{c[$3]++} END {for (s in c) printf "%s:%s ", s, c[s]}' "/work/set-$3.all")"
  grep 'msg="dispatch: request"' "/work/server-$1.log" | grep -E "user_agent=\"?$2" | grep -oE 'roster_wait_ms=[0-9]+' | cut -d= -f2 > "/work/set-$3.roster"
  say "ROSTER $3 reads_with_a_roster_wait=$(wc -l < "/work/set-$3.roster") p50=$(p 50 < "/work/set-$3.roster") p90=$(p 90 < "/work/set-$3.roster") max=$(p 100 < "/work/set-$3.roster")"
  grep 'msg="dispatch: request"' "/work/server-$1.log" | grep -E "user_agent=\"?$2" | while IFS= read -r line; do
    ms=$(grep -oE 'elapsed_ms=[0-9]+' <<< "$line" | cut -d= -f2)
    [ "${ms:-0}" -gt 200 ] || continue
    echo "$P-OVER200 $3 $(grep -oE '(elapsed_ms|db_ms|db_calls|db_wait_ms|roster_wait_ms|count_source)=[^ ]+|user_agent=("[^"]*"|[^ ]*)' <<< "$line" | paste -sd' ')"
  done | head -40
}
# within200 <label>: VERDICT line of an instance against 200 ms at its p90, every read answering 200.
within200() {
  local p90
  p90=$(p 90 < "/work/set-$1.txt")
  if [ "$p90" != - ] && [ "$p90" -le 200 ] && [ "$(awk '$2 != 200' "/work/set-$1.all" | wc -l)" = 0 ]; then
    say "VERDICT $1 p90=$p90 bound=200 pass"
  else
    say "VERDICT $1 p90=$p90 bound=200 FAIL"
  fi
}
# source_verdict <label> <source>: every read of the set names that count source on its line.
source_verdict() {
  local other
  other=$(awk -v s="$2" '$3 != s' "/work/set-$1.all" | wc -l)
  say "VERDICT source $1 want=$2 reads=$(wc -l < "/work/set-$1.all") other=$other $([ "$other" = 0 ] && [ -s "/work/set-$1.all" ] && echo pass || echo FAIL)"
}
# instances <server> <ua prefix> <label>: one set_result for each of the three, an instance being one
# issue's reads of the set in one form.
instances() {
  local k
  for k in $THREE; do set_result "$1" "$2$k#" "$3-$k"; done
}
sweep_lease() { psql -X -q -tA -h 127.0.0.1 -p 5432 -U postgres -d "$1" -f "$CSHAPED_DIR/sweep-lease.sql"; }
# sweep_passes <server> <ran|ended>: the server's leased passes of the sweep lease that ran, which
# the duty logs after it recorded the day, or that ended (ran, or incomplete and so recording
# nothing).
sweep_passes() {
  local what='ran'
  [ "$2" = ran ] || what='(ran|incomplete; its period is left unserved)'
  grep -cE "msg=\"dispatch duty: leased pass $what\" lease=backlink-count-sweep(/[0-9]+)?( |$)" "/work/server-$1.log"
}
# wait_sweep_ended <server>: waits (at most FILL_SECONDS) until each sweep the server started has
# ended its leased pass, so a stop cannot land between a sweep's end line and its day's record.
wait_sweep_ended() {
  local started=$SECONDS
  while [ $((SECONDS - started)) -lt "$FILL_SECONDS" ]; do
    [ "$(sweep_passes "$1" ended)" -ge "$(grep -c 'msg="dispatch: backlink count sweep started"' "/work/server-$1.log")" ] && return 0
    sleep 1
  done
  return 1
}
# serve_day <db>: where the sweep lease serves no part of today's UTC day over db, one start of the
# head with its worker on, until the duty logs that the sweep's leased pass ran (at most
# FILL_SECONDS); a later start over db then finds the day served, and its sweep loop starts no sweep
# for a day.
serve_day() {
  local lease started=$SECONDS
  lease=$(sweep_lease "$1")
  [[ $lease == *" served_today=false" ]] || return 0
  say "SWEEP-LEASE serve-day db=$1 $lease"
  start_server "serve-day-$1" "$HEAD_BIN" "$1" 8840
  until [ "$(sweep_passes "serve-day-$1" ran)" -ge 1 ]; do
    [ $((SECONDS - started)) -lt "$FILL_SECONDS" ] || fail "the sweep lease's pass over $1 did not run within $FILL_SECONDS s"
    sleep 1
  done
  stop_server "serve-day-$1"
  lease=$(sweep_lease "$1")
  say "SWEEP-LEASE served db=$1 $lease $(grep 'msg="dispatch: backlink count sweep ended"' "/work/server-serve-day-$1.log" | grep -oE '(length|issues|parts|marked)=[^ ]+' | paste -sd' ')"
  say "SWEEP-LEASE stopped on: $(grep -E 'msg="dispatch duty: leased pass ran" lease=backlink-count-sweep(/[0-9]+)?( |$)' "/work/server-serve-day-$1.log" | head -n 1)"
  [[ $lease == *" served_today=true" ]] || fail "the sweep lease's pass over $1 ran and the lease serves no part of today"
}
# stored_start <name> <binary> <db> <port> [VAR=value...]: start_server over a database of the head's
# Postgres with the counts stored, the day served first, after a SWEEP-LEASE line, its statements
# counted from its start and the head's Postgres log read from its start (PG_LOG_FROM). A dry run
# deletes the sweep lease's rows once before the start DRY_SERVE_DAY names, so serve_day runs, and
# once after the SWEEP-LEASE line of the start DRY_OVERLAP names, so that start sweeps and its set
# runs again.
stored_start() {
  if [ "$DRY_RUN" = 1 ] && [ "$1" = "$DRY_SERVE_DAY" ] && [ -z "${DRY_UNSERVED:-}" ]; then
    DRY_UNSERVED=1
    say "DRY day unserved: before start $1 over $3 deleted $(dry_unserve "$3") rows of the sweep lease"
  fi
  serve_day "$3"
  say "SWEEP-LEASE $1 db=$3 $(sweep_lease "$3")"
  if [ "$DRY_RUN" = 1 ] && [ "$1" = "$DRY_OVERLAP" ] && [ -z "${DRY_OVERLAPPED:-}" ]; then
    DRY_OVERLAPPED=1
    say "DRY overlap forced: start $1 over $3 deleted $(dry_unserve "$3") rows of the sweep lease"
  fi
  reset_trace
  PG_LOG_FROM=$(stat -c %s /work/pg.log)
  start_server "$@"
}
dry_unserve() {
  q "$1" "with gone as (delete from public.duty_passes where lease = 'backlink-count-sweep' or lease like 'backlink-count-sweep/%' returning 1) select count(*) from gone"
}
# readers_of <db> <issue>: the issue's candidate readers by the head's own statement (readers.sql).
readers_of() {
  { cat /work/readers.sql; printf '\\bind %s %s\n\\g\n' "'$2'" "'$(cat /work/node-kinds.txt)'"; } |
    psql -X -q -tA -v ON_ERROR_STOP=1 -h 127.0.0.1 -p 5432 -U postgres -d "$1"
}
# stored_end <name> <db>: after a stored start's reads and before its stop, once its worker has
# stored nothing for 3 s, its calls of the count statement against its limit, 1 + R for each count
# logged before the calls were read (loadgen cshaped-stored-trace: a STORED-TRACE line with calls,
# limit and gap, a STORED-TRACE-COUNT line for each logged count). A later count is named late and
# raises nothing. The worker's error lines and each Postgres error of db since the start (a count
# the worker retried after its calls among them) are named (STORED-TRACE-ERROR lines). Answers 1
# where a sweep ran in the start: it is not judged, and once the sweep's leased pass has ended its
# set runs again.
stored_end() {
  local name=$1 db=$2 issue status log_bytes swept
  worker_still "$name"
  log_bytes=$(stat -c %s "/work/server-$name.log")
  trace "$db" "$name"
  tail -c "+$((PG_LOG_FROM + 1))" /work/pg.log > "/work/pg-$name.log"
  : > "/work/readers-$name.tsv"
  for issue in $(grep -E 'msg="dispatch: backlink count (stored|unchanged)"' "/work/server-$name.log" | grep -oE ' issue=[^ ]+' | cut -d= -f2 | sort -u); do
    echo "$issue $(readers_of "$db" "$issue")" >> "/work/readers-$name.tsv"
  done
  /work/loadgen cshaped-stored-trace -name "$name" -db "$db" -log "/work/server-$name.log" -log-bytes "$log_bytes" \
    -calls "$(cat "/work/trace-$name.calls")" -readers "/work/readers-$name.tsv" -pg-log "/work/pg-$name.log" | sed "s/^/$P-/"
  status=${PIPESTATUS[0]}
  case $status in
    0) stop_server "$name" ;;
    3)
      wait_sweep_ended "$name" || fail "the sweep in $name did not end its leased pass within $FILL_SECONDS s"
      stop_server "$name"
      swept=$(date -u +%H%M%S)
      mv "/work/server-$name.log" "/work/server-$name.swept-$swept.log"
      mv "/work/pg-$name.log" "/work/pg-$name.swept-$swept.log"
      STORED_SWEPT=1
      return 1
      ;;
    *) fail "judge the stored start $name" ;;
  esac
}
# stored_set <set>: the set's starts until a run of them meets no sweep (stored_end sets
# STORED_SWEPT, and the set returns at once). After three runs that each met one the Job stops, and
# the set goes to INFRA-7172's architect.
stored_set() {
  local run
  for run in 1 2 3; do
    STORED_SWEPT=0
    "$1"
    [ "$STORED_SWEPT" = 1 ] || return 0
    say "STORED-SET $1 run $run met a sweep, so it is not judged$([ "$run" -lt 3 ] && echo ' and runs again')"
  done
  fail "the stored set $1 met a sweep in each of 3 runs: it goes to INFRA-7172's architect"
}

clone copy_head cs_stored
route_issues cs_stored
set_first_reads() {
  local form k
  for form in $FORMS; do
    for k in $THREE; do
      stored_start "first-$form-$k" "$HEAD_BIN" cs_stored 8821
      read_issue 8821 "$form" "cs-first-$form-$k#1" "$k" > /dev/null
      stored_end "first-$form-$k" cs_stored || return 1
      set_result "first-$form-$k" "cs-first-$form-$k#" "first-$form-$k"
      say "FIRST $form $k other-requests=$(($(grep -c 'msg="dispatch: request"' "/work/server-first-$form-$k.log") - 1))"
    done
  done
}
stored_set set_first_reads
set_warm() {
  local form k n ua
  stored_start warm "$HEAD_BIN" cs_stored 8823
  for form in $FORMS; do
    for k in $THREE; do
      for n in $(seq -4 30); do
        ua="cs-warm-$form-$k#$n"
        [ "$n" -le 0 ] && ua="cs-warmup-$form-$k#$n"
        read_issue 8823 "$form" "$ua" "$k" > /dev/null
      done
    done
  done
  stored_end warm cs_stored || return 1
  for form in $FORMS; do instances warm "cs-warm-$form-" "warm-$form"; done
}
stored_set set_warm
# One read in each form each minute, ten minutes, on a process no warm-up read; a dry run's reads
# are 5 s apart.
set_minute() {
  local round k form started wait_s gap=60
  [ "$DRY_RUN" = 0 ] || gap=5
  stored_start minute "$HEAD_BIN" cs_stored 8822
  for round in $(seq 1 10); do
    started=$SECONDS
    for k in $THREE; do for form in $FORMS; do read_issue 8822 "$form" "cs-minute-$form-$k#$round" "$k" > /dev/null; done; done
    wait_s=$((gap - (SECONDS - started)))
    [ "$round" = 10 ] || [ "$wait_s" -le 0 ] || sleep "$wait_s"
  done
  stored_end minute cs_stored || return 1
  for form in $FORMS; do instances minute "cs-minute-$form-" "minute-$form"; done
}
stored_set set_minute
# The worker counts each issue a comment marks with the count statement the live read sends. The
# STORED-TRACE line of the start judges it; the TRACE calibration and after-write lines keep H6's
# cross-check: one comment that nothing reads first measures the statement's calls per count stored.
COMMENTED_STORED=$(q cs_stored "select key from public.issues where key not in ($(printf "'%s'," $THREE | sed 's/,$//')) order by key limit 1")
set_afterwrite() {
  local before calls_before cal_counts cal_calls counts k form n status
  local -a pids
  stored_start afterwrite "$HEAD_BIN" cs_stored 8823
  worker_still afterwrite
  before=$(stored_lines afterwrite) calls_before=$(issue_calls cs_stored)
  status=$(curl -sS --max-time 300 -o /dev/null -w '%{http_code}' -A cs-calibrate -H 'X-Dispatch-User: alice' -H 'Content-Type: application/json' -X POST \
    --data-binary "{\"body\":\"c-shaped calibrates on dispatch://$LAST.\"}" "http://127.0.0.1:8823/api/v1/issues/$COMMENTED_STORED/comments")
  [ "$status" = 201 ] || say "WRITE calibration answered $status"
  worker_still afterwrite
  cal_counts=$(($(stored_lines afterwrite) - before)) cal_calls=$(($(issue_calls cs_stored) - calls_before))
  say "TRACE calibration worker-counts=$cal_counts issue-count-statement calls=$cal_calls (no read sent)"
  before=$(stored_lines afterwrite) calls_before=$(issue_calls cs_stored)
  for k in $THREE; do
    status=$(curl -sS --max-time 300 -o /dev/null -w '%{http_code}' -A "cs-write-$k" -H 'X-Dispatch-User: alice' -H 'Content-Type: application/json' -X POST \
      --data-binary "{\"body\":\"c-shaped cites dispatch://$k.\"}" "http://127.0.0.1:8823/api/v1/issues/$COMMENTED_STORED/comments")
    [ "$status" = 201 ] || say "WRITE $k answered $status"
    pids=()
    for form in $FORMS; do
      for n in 1 2 3 4 5; do
        read_issue 8823 "$form" "cs-afterwrite-$form-$k#$n" "$k" > /dev/null &
        pids+=($!)
      done
    done
    wait "${pids[@]}"
  done
  worker_still afterwrite
  counts=$(($(stored_lines afterwrite) - before))
  say "TRACE after-write-sets worker-counts=$counts issue-count-statement calls=$(($(issue_calls cs_stored) - calls_before)) worker-calls-at-the-calibration-rate=$((cal_counts > 0 ? counts * cal_calls / cal_counts : -1))"
  stored_end afterwrite cs_stored || return 1
  for form in $FORMS; do instances afterwrite "cs-afterwrite-$form-" "afterwrite-$form"; done
}
stored_set set_afterwrite
python3 /work/stub-envoy.py 8899 150 > /work/stub.log 2>&1 &
stub=$!
roster_reads=$((${#THREE_LIST[@]} * 10))
set_roster() {
  local k n before
  before=$(grep -c 'answered /v1/sessions' /work/stub.log)
  stored_start roster "$HEAD_BIN" cs_stored 8824 ENVOY_URL=http://127.0.0.1:8899 DISPATCH_TEST_ROSTER_UNCACHED=1
  for k in $THREE; do for n in $(seq 1 10); do read_issue 8824 stored "cs-roster-stored-$k#$n" "$k" > /dev/null; done; done
  stored_end roster cs_stored || return 1
  instances roster "cs-roster-stored-" "roster-stored"
  ROSTER_ANSWERS=$(($(grep -c 'answered /v1/sessions' /work/stub.log) - before))
}
stored_set set_roster
say "STUB roster answers=$ROSTER_ANSWERS of $roster_reads reads"
# A set the stub answered no roster read of measured no roster wait, so the Job stops rather than
# record it.
[ "$ROSTER_ANSWERS" -ge "$roster_reads" ] || fail "the roster stub answered $ROSTER_ANSWERS roster reads of the $roster_reads the roster set sent"

# ---- No stored counts, counting held (DISPATCH_TEST_BACKLINK_WORKER=0), on a clone of the copy at
# the base's schema that the head migrates: the new page's form with the roster answered after
# 150 ms, without that wait, and in the first read of a process.
clone copy cs_unfilled
route_issues cs_unfilled
answers=$(grep -c 'answered /v1/sessions' /work/stub.log)
start_server unfilled-roster "$HEAD_BIN" cs_unfilled 8825 ENVOY_URL=http://127.0.0.1:8899 DISPATCH_TEST_ROSTER_UNCACHED=1 DISPATCH_TEST_BACKLINK_WORKER=0
reset_trace
for k in $THREE; do
  for n in $(seq 1 10); do
    r=$(read_issue 8825 stored "cs-unfilled-roster-stored-$k#$n" "$k")
    [ "${r#* }" = null ] || say "UNFILLED $k stored form answered ${r#* }, want null"
  done
done
stop_server unfilled-roster
trace cs_unfilled unfilled-roster-stored
instances unfilled-roster "cs-unfilled-roster-stored-" "unfilled-roster-stored"
unfilled_answers=$(($(grep -c 'answered /v1/sessions' /work/stub.log) - answers))
say "STUB unfilled roster answers=$unfilled_answers of $roster_reads reads"
[ "$unfilled_answers" -ge "$roster_reads" ] || fail "the roster stub answered $unfilled_answers roster reads of the $roster_reads the unfilled roster set sent"
start_server unfilled "$HEAD_BIN" cs_unfilled 8851 DISPATCH_TEST_BACKLINK_WORKER=0
reset_trace
for k in $THREE; do
  for n in $(seq 1 10); do
    r=$(read_issue 8851 stored "cs-unfilled-stored-$k#$n" "$k")
    [ "${r#* }" = null ] || say "UNFILLED $k stored form answered ${r#* }, want null"
  done
done
stop_server unfilled
trace cs_unfilled unfilled-stored
instances unfilled "cs-unfilled-stored-" "unfilled-stored"
# The new page's first read of each of the three on a process that has just started: first-stored's
# starts and reads with no count to answer. The trace is reset before each start, not after it as
# above, so that nothing stands between the process's /healthz and its read.
set_unfilled_first() {
  local k r name
  for k in $THREE; do
    name=unfilled-first-$k
    reset_trace
    start_server "$name" "$HEAD_BIN" cs_unfilled 8852 DISPATCH_TEST_BACKLINK_WORKER=0
    r=$(read_issue 8852 stored "cs-unfilled-first-stored-$k#1" "$k")
    [ "${r#* }" = null ] || say "UNFILLED $k stored form answered ${r#* }, want null"
    stop_server "$name"
    trace cs_unfilled "unfilled-first-stored-$k"
    set_result "$name" "cs-unfilled-first-stored-$k#" "unfilled-first-stored-$k"
    say "FIRST unfilled-stored $k other-requests=$(($(grep -c 'msg="dispatch: request"' "/work/server-$name.log") - 1))"
  done
}
set_unfilled_first
say "STORED unfilled rows=$(q cs_unfilled "select count(*) from issue_backlink_counts")"

# ---- A start from a cutover's state whose fill runs to its end, at the build's default passes, on
# a clone of the copy at the base's schema, with no read beside it: the time from the fill's start
# until it counted each of the three and every issue, the fill slots held at once sampled from
# pg_locks every 100 ms, then one sweep through the test hook.
clone copy cs_fill
fill_run fill "$HEAD_BIN" cs_fill 8827
fill_times fill cs_fill
logged=$(grep 'msg="dispatch: backlink count fill passes"' /work/server-fill.log | grep -oE '(^| )passes=[0-9]+' | head -1 | cut -d= -f2)
grep -E '^[0-9]+ [0-9]+ [0-9]+$' /work/locks-fill.txt > /work/locks-fill.clean
peak=$(awk 'BEGIN {m = 0} $2 > m {m = $2} END {print m}' /work/locks-fill.clean)
void=""
[ "${logged:-0}" -ge "$DEFAULT_PASSES" ] || void="the process logged ${logged:-no} passes, below the default $DEFAULT_PASSES"
[ "$peak" -ge "$DEFAULT_PASSES" ] || void="${void:+$void; }the most fill passes holding a slot at once was $peak, below the default $DEFAULT_PASSES"
say "SLOTS fill default=$DEFAULT_PASSES logged_passes=${logged:-none} samples=$(wc -l < /work/locks-fill.clean) peak=$peak counts_at_once_peak=$(awk 'BEGIN {m = 0} $3 > m {m = $3} END {print m}' /work/locks-fill.clean) held:samples=[$(awk '{c[$2]++} END {for (v in c) printf "%s:%s ", v, c[v]}' /work/locks-fill.clean)] ${void:+VOID: $void}"
# sweep_line <line>: what the sweep's end line says: SWEPT, the issues it compared, and SWEEP_CUT,
# the issues whose comparison its statement bound cut, which it did not compare. A line that names
# no cut is refused: the tested head logs it.
sweep_line() {
  [ -z "$1" ] || [[ $1 =~ (^|\ )cut=[0-9]+(\ |$) ]] ||
    fail "the sweep's end line names no cut (the issues whose comparison its statement bound cut), which the tested head logs: $1"
  SWEPT=$(grep -oE '(^| )issues=[0-9]+' <<< "$1" | cut -d= -f2)
  SWEEP_CUT=$(grep -oE '(^| )cut=[0-9]+' <<< "$1" | cut -d= -f2)
}

# sweep_run <name> <db> <port> <label>: one whole sweep through the test hook, its length and what
# it compared, against every counted issue of the copy and 24 hours.
sweep_run() {
  local status line counted
  status=$(curl -sS --max-time 86400 -o "/work/sweep-$1.out" -w '%{http_code}' -H 'X-Dispatch-User: alice' -X POST "http://127.0.0.1:$3/api/v1/_test/backlink-sweep")
  line=$(grep 'msg="dispatch: backlink count sweep ended"' "/work/server-$1.log" | tail -1)
  counted=$(q "$2" "select count(distinct issue_key) from public.issue_backlink_counts c join public.issue_backlink_count_definitions d on d.id = c.definition_id")
  sweep_line "$line"
  say "SWEEP $4 hook_status=$status $(q "$2" "select 'last_sweep_started_at=' || coalesce(last_sweep_started_at::text, 'none') || ' last_sweep_ended_at=' || coalesce(last_sweep_ended_at::text, 'none')
    || ' length_s=' || coalesce(round(extract(epoch from last_sweep_ended_at - last_sweep_started_at)::numeric, 3)::text, 'none') from public.issue_backlink_count_definitions")"
  say "SWEEP $4 line: $(grep -oE '(length|issues|parts|marked|cut)=[^ ]+' <<< "$line" | paste -sd' ') counted_issues=$counted"
  SWEEP_COUNTED=$counted
}

# sweep_verdict <within>: pass where the sweep compared every counted issue, cut none, and ended
# within 24 hours (<within> t); an issue whose comparison was cut was not compared.
sweep_verdict() {
  local ok=FAIL why=''
  [ "${SWEEP_CUT:-0}" = 0 ] || why=" (the statement bound cut the comparison of $SWEEP_CUT issues, so they were not compared)"
  [ -n "${SWEPT:-}" ] && [ -z "$why" ] && [ "$SWEPT" -ge "$SWEEP_COUNTED" ] && [ "$1" = t ] && ok=pass
  say "VERDICT sweep compared=${SWEPT:-none} cut=${SWEEP_CUT:-none} counted=$SWEEP_COUNTED within=24h $ok$why"
}
sweep_run fill cs_fill 8827 run
sweep_verdict "$(q cs_fill "select (last_sweep_ended_at - last_sweep_started_at) <= interval '24 hours' from public.issue_backlink_count_definitions")"
stop_server fill

# ---- The controls the record Job carries; the second runs as a Job of its own (ROLE control).
# First: the new page's read of a stored count delayed 300 ms.
set_control_stored_delay() {
  local k n ua
  stored_start control-stored-delay /work/dispatch-stored-delay cs_stored 8831
  for k in $THREE; do for n in $(seq -4 30); do
    ua="cs-control-stored-$k#$n"
    [ "$n" -le 0 ] && ua="cs-control-warmup-$k#$n"
    read_issue 8831 stored "$ua" "$k" > /dev/null
  done; done
  stored_end control-stored-delay cs_stored || return 1
  set_result control-stored-delay "cs-control-stored-" "control-stored-delay"
}
stored_set set_control_stored_delay
c=$(p 90 < /work/set-control-stored-delay.txt)
say "CONTROL first stored-delay p90=$c bound=200 $([ "$c" != - ] && [ "$c" -gt 200 ] && echo 'fails the bound, as it must' || echo 'PASSES the bound, so the check cannot see it')"
say "CONTROL second runs in a Job of its own (ROLE=control)"
# Third: the fill waits 4 minutes before its first count.
clone copy cs_ctl_fill
fill_run control-fill /work/dispatch-fill-wait cs_ctl_fill 8830
fill_times control-fill cs_ctl_fill
say "CONTROL third fill-wait the three counted after t_three_s=$T_THREE bound=180 $([ "$T_THREE" = none ] || python3 -c "import sys; sys.exit(0 if $T_THREE > 180 else 1)" && echo 'fails the bound, as it must' || echo 'PASSES the bound, so the check cannot see it')"
stop_server control-fill
# Fourth: the sweep stops after SWEEP_STOP_AFTER issues. Its clone is first given a served day, so
# its start's own sweep loop holds no lease the test hook's sweep would wait on.
clone copy_head cs_ctl_sweep
serve_day cs_ctl_sweep
say "SWEEP-LEASE control-sweep db=cs_ctl_sweep $(sweep_lease cs_ctl_sweep)"
start_server control-sweep /work/dispatch-sweep-stop cs_ctl_sweep 8832
sweep_run control-sweep cs_ctl_sweep 8832 control
stop_server control-sweep
say "CONTROL fourth sweep-stop after=$SWEEP_STOP_AFTER compared=${SWEPT:-none} counted=$SWEEP_COUNTED $([ "${SWEPT:-0}" -lt "$SWEEP_COUNTED" ] && echo 'short of the counted issues, so it fails, as it must' || echo 'compared every counted issue, so the check cannot see it')"
say "CONTROL fifth not run: #6299 is not in the tested head"
# Sixth: the read with no form's read of a stored count delayed 300 ms.
set_control_noform_delay() {
  local k n ua
  stored_start control-noform-delay /work/dispatch-noform-delay cs_stored 8833
  for k in $THREE; do for n in $(seq -4 30); do
    ua="cs-control-noform-$k#$n"
    [ "$n" -le 0 ] && ua="cs-control-noformwarm-$k#$n"
    read_issue 8833 noform "$ua" "$k" > /dev/null
  done; done
  stored_end control-noform-delay cs_stored || return 1
  set_result control-noform-delay "cs-control-noform-" "control-noform-delay"
}
stored_set set_control_noform_delay
c=$(p 90 < /work/set-control-noform-delay.txt)
say "CONTROL sixth noform-delay p90=$c bound=200 $([ "$c" != - ] && [ "$c" -gt 200 ] && echo 'fails the bound, as it must' || echo 'PASSES the bound, so the check cannot see it')"
kill "$stub" 2> /dev/null
for db in cs_stored cs_unfilled cs_fill; do drains after-runs "$db"; done

# ---- The verdicts of the sets above; the live sets' are the LIVE- lines that follow.
for form in $FORMS; do
  for k in $THREE; do
    for set in first warm minute afterwrite; do
      within200 "$set-$form-$k"
      source_verdict "$set-$form-$k" stored
    done
  done
done
for k in $THREE; do
  within200 "roster-stored-$k"
  source_verdict "roster-stored-$k" stored
  within200 "unfilled-roster-stored-$k"
  source_verdict "unfilled-roster-stored-$k" none
  within200 "unfilled-stored-$k"
  source_verdict "unfilled-stored-$k" none
  within200 "unfilled-first-stored-$k"
  source_verdict "unfilled-first-stored-$k" none
done
# The starts over the counts stored are judged by their STORED-TRACE lines; these sets have no
# stored count and their worker off, so any call of the count statement is a read's.
for set in unfilled-roster-stored unfilled-stored $(printf 'unfilled-first-stored-%s ' $THREE); do trace_verdict "$set"; done
say "VERDICT fill passes default=$DEFAULT_PASSES logged=${logged:-none} peak=$peak ${void:+VOID: $void}"
fi
run_live_sets
# diag_fill_sweep <name> <db>: waits (at most FILL_SECONDS) until the start's log holds a sweep that
# ended and the duty's line that the sweep lease's pass ran, then prints its held attempts, its
# start and end against the fill's end, and what it compared.
diag_fill_sweep() {
  local log=/work/server-$1.log waited=$SECONDS started ended fill_end
  until [ "$(grep -c 'msg="dispatch: backlink count sweep ended"' "$log")" -ge 1 ] &&
    [ "$(grep -cE 'msg="dispatch duty: leased pass ran" lease=backlink-count-sweep(/[0-9]+)?( |$)' "$log")" -ge 1 ]; do
    if [ $((SECONDS - waited)) -ge "$FILL_SECONDS" ]; then
      say "DIAG-FILL-SWEEP $1 no sweep ended within $FILL_SECONDS s after the fill: held=$(grep -c 'msg="dispatch: backlink count sweep held' "$log") started=$(grep -c 'msg="dispatch: backlink count sweep started"' "$log")"
      return 0
    fi
    sleep 1
  done
  started=$(grep -m1 'msg="dispatch: backlink count sweep started"' "$log" | grep -oE '^time=[^ ]+' | cut -d= -f2)
  ended=$(grep -m1 'msg="dispatch: backlink count sweep ended"' "$log")
  fill_end=$(q "$2" "select to_char(fill_ended_at at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"') from public.issue_backlink_count_definitions")
  say "DIAG-FILL-SWEEP $1 held=$(grep -c 'msg="dispatch: backlink count sweep held' "$log") sweeps=$(grep -c 'msg="dispatch: backlink count sweep started"' "$log") fill_ended_at=$fill_end sweep_started_at=$started sweep_ended_at=$(grep -oE '^time=[^ ]+' <<< "$ended" | cut -d= -f2) started_after_fill_end_s=$(python3 -c "from datetime import datetime as d; f = lambda s: d.fromisoformat(s.replace('Z', '+00:00')); print(round((f('$started') - f('$fill_end')).total_seconds(), 3))") $(grep -oE '(length|issues|parts|marked)=[^ ]+' <<< "$ended" | paste -sd' ')"
}

if [ "$ROLE" = diagnostic ]; then
  # ---- Each start's sweeps and each head comment's lag to its issue's count commit, then, with the
  # head's worker on, a start from a cutover's state over the head's live database whose fill runs
  # to its end with no read beside it: the fill's times, then its sweep. A head that sweeps only
  # after its fill holds the sweep until then (`sweep held`, no day served), so the start stays up
  # until a sweep has ended and the duty has logged its leased pass ran (at most FILL_SECONDS).
  /work/loadgen cshaped-diag -starts /work/live-starts.jsonl -logs /work | sed "s/^/$P-/"
  [ "${PIPESTATUS[0]}" = 0 ] || fail "the diagnostic's sweeps and comment lags"
  if [ "$DIAG_HEAD_WORKER" = on ]; then
    live_reset diag-fill
    fill_run diag-fill "$HEAD_BIN" "$LIVE_HEAD_DB" 8830 "${HEAD_PASSES_ENV[@]}"
    grep -E '^[0-9]+ [0-9]+ [0-9]+$' /work/locks-diag-fill.txt > /work/locks-diag-fill.clean
    say "DIAG-FILL-PASSES diag-fill $(grep -m1 'msg="dispatch: backlink count fill passes"' /work/server-diag-fill.log | grep -oE '(passes|setting|value)=[^ ]+' | paste -sd' ') slots_held_at_once_peak=$(awk 'BEGIN {m = 0} $2 > m {m = $2} END {print m}' /work/locks-diag-fill.clean) counts_at_once_peak=$(awk 'BEGIN {m = 0} $3 > m {m = $3} END {print m}' /work/locks-diag-fill.clean) slots/counts:samples=[$(awk '{c[$2 "/" $3]++} END {for (v in c) printf "%s:%s ", v, c[v]}' /work/locks-diag-fill.clean)]"
    fill_times diag-fill "$LIVE_HEAD_DB"
    diag_fill_sweep diag-fill "$LIVE_HEAD_DB"
    stop_server diag-fill
  else
    say "DIAG-FILL none: the head's worker is off, so no start fills"
  fi
fi
say DONE
