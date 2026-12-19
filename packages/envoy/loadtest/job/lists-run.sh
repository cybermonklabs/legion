#!/usr/bin/env bash
# lists-run.sh: one run of dispatch://INFRA-7293's read limits (c-limits) in a Kubernetes Job
# (lists-job.yaml, README.md "The lists run in a Job"): it clones the public repository at the
# harness commit, builds Dispatch and its seed command at LOADTEST_DISPATCH_COMMIT, starts the stack
# on the image's PostgreSQL 18, seeds the ten-times corpus with the list seed
# (stack.sh seed --corpus dispatch-seed), fronts the listener so Dispatch sees 22,890 sessions
# (loadgen roster-front), runs one step of the INFRA-7293 route mix with writes at ten times
# production's rate behind the probe (run-step.sh --probe), and judges each route from Dispatch's
# own access log (loadgen accesslog -judge). It prints the report to its log and copies the seed's
# record, the step's tables, summary.json, meta.json, run.log, the report, the step's dispatch.log
# (gzip) and Postgres log, the data volume's pg_test_fsync and the step's WAL and NOTIFY-lock
# samples to LISTS_BUCKET/LISTS_RUN/ as each is made, with the pod's own Google identity.
#
# Inputs (environment):
#   LISTS_HARNESS_COMMIT      the repository commit whose harness (stack.sh, run-step.sh, loadgen) runs;
#                             40 hex digits. Required.
#   LOADTEST_DISPATCH_COMMIT  the commit envoy-dispatch and cmd/dispatch-seed are built at; 40 hex
#                             digits. Required. One manifest runs the base and the head.
#   LISTS_RUN                 the run's name, the bucket prefix's last part: letters, digits, '.', '_'
#                             and '-'. Required.
#   LISTS_CPUS                the container's CPU limit (the manifest's resourceFieldRef), Dispatch's
#                             GOMAXPROCS (LOADTEST_GOMAXPROCS). Required.
#   LISTS_REPO                default https://github.com/cybermonklabs/legion.git
#   LISTS_WORK                default /scratch, the build scratch claim
#   LISTS_BUCKET              the build bucket's output prefix for this issue, gs://<build
#                             bucket>/out/infra-7293, which LISTS_RUN is appended to. Required.
#   LISTS_SESSIONS            the step's registered sessions, default 1000 (one for each issue of
#                             the stack's own seed); the front pads the roster past them to LISTS_PAD
#   LISTS_PAD                 default 22890
#   LISTS_EVENTS              writes a second, default 20.6: ten times production's ~177,700 writes
#                             a day (the plan's "the writes in the load")
#   LISTS_WARMUP, LISTS_DURATION  default 5m and 30m
#   LOADTEST_MAX_BUSY_BEFORE  default 1: the Job's node is shared, so the quiet-box gate would read
#                             the node's other pods (README.md, "A quiet box before each step"); the
#                             step still records box_busy_before in meta.json
#   LISTS_CORPUS_DUMP_IN      empty, or the gs:// URL of a corpus dump an earlier run kept
#                             (LISTS_CORPUS_DUMP_OUT): the run restores it in place of
#                             cmd/dispatch-seed, and this run's build migrates it and runs its
#                             boot's fills over it (stack.sh seed, LOADTEST_CORPUS_DUMP_IN)
#   LISTS_CORPUS_DUMP_OUT     empty, or 1: the run keeps the corpus at LISTS_BUCKET/LISTS_RUN/
#                             corpus-dump with its record corpus-dump.json beside it
#                             (LOADTEST_CORPUS_DUMP_OUT): the corpus after the first boot of the
#                             build that seeded it, or, where the run fails before that boot
#                             reported /healthz, the corpus cmd/dispatch-seed made (fail, below)
#   LISTS_CORPUS_BOOT_SECONDS default 10800: how long the first boot on the corpus may take to
#                             report /healthz (LOADTEST_CORPUS_BOOT_SECONDS, at most 86400); the
#                             base build's boot on the ten-times corpus took more than 3 h
#
# It exits 0 when every route met the read limits, 3 when the run completed and at least one route
# failed them (the report says which: at the base, the agents lists are c-limits' negative control
# and must fail), and 4 when the harness itself failed, which it reads from the text its tools print
# as well as from their status: the stack's Postgres not 18, a seed that did not say it was done, a
# front that does not answer the pad, a probe or a step that did not pass, a step set aside (whose
# report still judges its access log, for the record), a stored roster that did not hold the padded
# sessions, a report that does not judge. The manifest's
# podFailurePolicy ends the Job on 3 and 4 rather than running it again; a reclaimed pod (any
# other status) runs again from the start.
set -euo pipefail

# fail WHY: the harness failed. Every log the run has written so far (this script's and the
# stack's) goes to the run's prefix as logs.tgz first, so the failure's own words outlive the pod,
# whose disk goes with it; a copy that fails is said and does not hide the failure itself. A corpus
# dump the run made and has not copied yet (LISTS_CORPUS_DUMP_OUT: the dump and its record, which
# stack.sh writes once the dump is whole) goes there too, so a failure after the corpus seed, such
# as the first boot on it, keeps the hours that seed took for a later run's LISTS_CORPUS_DUMP_IN.
fail() {
  printf 'lists-run: FAILED: %s\n' "$*" >&2
  if [ -n "${bucket:-}" ] && [ -d "${work:-}" ]; then
    local dirs=()
    [ ! -d "$work/out" ] || dirs+=(out)
    [ ! -d "$work/root/logs" ] || dirs+=(root/logs)
    # A step's own logs (its dispatch.log among them) are under the root's runs.
    [ ! -d "$work/root/runs" ] || dirs+=(root/runs)
    if ((${#dirs[@]} > 0)) && tar -C "$work" -czf "$work/logs.tgz" "${dirs[@]}" 2>/dev/null &&
      gcloud storage cp --quiet "$work/logs.tgz" "$bucket/logs.tgz" >/dev/null 2>&1; then
      printf 'lists-run: the logs are at %s/logs.tgz\n' "$bucket" >&2
    else
      printf 'lists-run: the logs could not be copied to %s\n' "$bucket" >&2
    fi
    local dump=${LOADTEST_CORPUS_DUMP_OUT:-}
    if [ -n "$dump" ] && [ -d "$dump" ] && [ -f "$dump.json" ]; then
      if gcloud storage cp --quiet -r "$dump" "$dump.json" "$bucket/" >/dev/null 2>&1; then
        printf 'lists-run: the corpus is kept at %s/corpus-dump; a later run takes it as LISTS_CORPUS_DUMP_IN\n' "$bucket" >&2
      else
        printf 'lists-run: the corpus dump could not be copied to %s\n' "$bucket" >&2
      fi
    fi
  fi
  exit 4
}
note() { printf 'lists-run: %s\n' "$*" >&2; }

hex40='^[0-9a-f]{40}$'
[[ ${LISTS_HARNESS_COMMIT:-} =~ $hex40 ]] || fail "LISTS_HARNESS_COMMIT='${LISTS_HARNESS_COMMIT:-}' is not a 40-hex commit"
[[ ${LOADTEST_DISPATCH_COMMIT:-} =~ $hex40 ]] || fail "LOADTEST_DISPATCH_COMMIT='${LOADTEST_DISPATCH_COMMIT:-}' is not a 40-hex commit"
[[ ${LISTS_RUN:-} =~ ^[A-Za-z0-9._-]+$ ]] || fail "LISTS_RUN='${LISTS_RUN:-}' may hold only letters, digits, '.', '_' and '-'"
[[ ${LISTS_CPUS:-} =~ ^[1-9][0-9]*$ ]] || fail "LISTS_CPUS='${LISTS_CPUS:-}' is not a whole number of CPUs"
[[ ${LISTS_BUCKET:-} =~ ^gs://[a-z0-9][a-z0-9._-]*[a-z0-9](/[A-Za-z0-9._-]+)*$ ]] || fail "LISTS_BUCKET='${LISTS_BUCKET:-}' is not a gs://<bucket>/<prefix> to write the results under"
dump_in=${LISTS_CORPUS_DUMP_IN:-}
dump_out=${LISTS_CORPUS_DUMP_OUT:-}
[[ -z $dump_in || $dump_in =~ ^gs://[a-z0-9][a-z0-9._-]*[a-z0-9](/[A-Za-z0-9._-]+)+$ ]] ||
  fail "LISTS_CORPUS_DUMP_IN='$dump_in' is not the gs:// URL of a kept corpus dump"
[[ -z $dump_out || $dump_out == 1 ]] || fail "LISTS_CORPUS_DUMP_OUT='$dump_out' is neither empty nor 1"
[[ -z $dump_in || -z $dump_out ]] || fail "LISTS_CORPUS_DUMP_IN restores a corpus and LISTS_CORPUS_DUMP_OUT keeps a new one; set one"
boot_seconds=${LISTS_CORPUS_BOOT_SECONDS:-10800}
if ! [[ $boot_seconds =~ ^[1-9][0-9]{0,4}$ ]] || ((boot_seconds > 86400)); then
  fail "LISTS_CORPUS_BOOT_SECONDS='$boot_seconds' is not a whole number of seconds from 1 to 86400"
fi
export LOADTEST_CORPUS_BOOT_SECONDS=$boot_seconds
repo=${LISTS_REPO:-https://github.com/cybermonklabs/legion.git}
work=${LISTS_WORK:-/scratch}
bucket=$LISTS_BUCKET/$LISTS_RUN
sessions=${LISTS_SESSIONS:-1000}
pad=${LISTS_PAD:-22890}
events=${LISTS_EVENTS:-20.6}
warmup=${LISTS_WARMUP:-5m}
duration=${LISTS_DURATION:-30m}

# Everything the run writes is on the claim: the clone, Go's caches, the stack's root (its Postgres
# data directory holds the ~14 GB corpus, its template and the step's clone of it) and gcloud's
# configuration, so nothing fills the node's disk or the container's own.
export HOME=$work/home TMPDIR=$work/tmp GOCACHE=$work/go-build GOMODCACHE=$work/go-mod CLOUDSDK_CONFIG=$work/gcloud
mkdir -p -- "$HOME" "$TMPDIR" "$GOCACHE" "$GOMODCACHE" "$CLOUDSDK_CONFIG" "$work/out"
out=$work/out

# upload FILE...: each file to the run's prefix as it is made. A copy that fails ends the run: a run
# whose results cannot leave the pod has failed (the bucket is where they outlive it).
upload() {
  local f
  for f in "$@"; do
    gcloud storage cp --quiet "$f" "$bucket/$(basename -- "$f")" >/dev/null || fail "could not copy $f to $bucket"
  done
}

# logged NAME CMD...: CMD with its output on this log and in $out/NAME.log; its status is the
# caller's to read.
logged() {
  local name=$1
  shift
  "$@" 2>&1 | tee "$out/$name.log"
  return "${PIPESTATUS[0]}"
}

note "run $LISTS_RUN: harness $LISTS_HARNESS_COMMIT, Dispatch $LOADTEST_DISPATCH_COMMIT, $LISTS_CPUS CPUs, results to $bucket"
printf 'run=%s\nharness_commit=%s\ndispatch_commit=%s\ncpus=%s\nsessions=%s\npad=%s\nevents=%s\nwarmup=%s\nduration=%s\ncorpus_dump_in=%s\ncorpus_dump_out=%s\nstarted=%s\n' \
  "$LISTS_RUN" "$LISTS_HARNESS_COMMIT" "$LOADTEST_DISPATCH_COMMIT" "$LISTS_CPUS" "$sessions" "$pad" "$events" "$warmup" "$duration" \
  "$dump_in" "$dump_out" "$(date -u +%FT%TZ)" >"$out/run.txt"
upload "$out/run.txt"

# The clone: the two commits alone, each whole (--depth 1, no history): stack.sh builds Dispatch
# from a `git archive` of LOADTEST_DISPATCH_COMMIT's packages/envoy, which a partial clone would
# have to fetch a blob at a time.
src=$work/src
rm -rf -- "$src"
git init -q "$src"
git -C "$src" remote add origin "$repo"
git -C "$src" fetch -q --depth 1 origin "$LISTS_HARNESS_COMMIT" "$LOADTEST_DISPATCH_COMMIT" ||
  fail "could not fetch $LISTS_HARNESS_COMMIT and $LOADTEST_DISPATCH_COMMIT from $repo"
git -C "$src" -c advice.detachedHead=false checkout -q "$LISTS_HARNESS_COMMIT" || fail "could not check out $LISTS_HARNESS_COMMIT"
lt=$src/packages/envoy/loadtest
if [ ! -x "$lt/stack.sh" ] || [ ! -f "$lt/routes-INFRA-7293.txt" ]; then
  fail "the harness at $LISTS_HARNESS_COMMIT holds no loadtest/stack.sh or routes-INFRA-7293.txt"
fi

export LOADTEST_ROOT=$work/root LOADTEST_SRC=$src LOADTEST_DISPATCH_COMMIT
export LOADTEST_PG_BINDIR=/usr/lib/postgresql/18/bin LOADTEST_GOMAXPROCS=$LISTS_CPUS
export LOADTEST_MAX_BUSY_BEFORE=${LOADTEST_MAX_BUSY_BEFORE:-1}
unset LOADTEST_SERVER_CPUS LOADTEST_GENERATOR_CPUS LOADTEST_DISPATCH_ENV LOADTEST_ENVOY_RTT

logged setup "$lt/stack.sh" setup || fail "stack.sh setup failed (setup.log)"
pg=$(jq -r '.postgres_version // ""' "$LOADTEST_ROOT/stack.json")
[[ $pg == *"(PostgreSQL) 18"* ]] || fail "the stack runs '$pg', not PostgreSQL 18"
logged start "$lt/stack.sh" start || fail "stack.sh start failed (start.log)"

# The corpus: a dump an earlier run kept, copied onto the claim, or cmd/dispatch-seed's, kept
# for a later run when LISTS_CORPUS_DUMP_OUT asks.
if [ -n "$dump_in" ]; then
  mkdir -p -- "$work/dump-in"
  gcloud storage cp --quiet -r "$dump_in" "$dump_in.json" "$work/dump-in/" >/dev/null ||
    fail "could not copy the corpus dump $dump_in and $dump_in.json"
  export LOADTEST_CORPUS_DUMP_IN=$work/dump-in/${dump_in##*/}
  note "the corpus comes from $dump_in: $(jq -c . "$LOADTEST_CORPUS_DUMP_IN.json")"
fi
[ -z "$dump_out" ] || export LOADTEST_CORPUS_DUMP_OUT=$work/corpus-dump
logged seed "$lt/stack.sh" seed --corpus dispatch-seed || fail "stack.sh seed --corpus dispatch-seed failed (seed.log)"
grep -q 'seed done in' "$out/seed.log" || fail "stack.sh seed --corpus dispatch-seed did not say the seed was done (seed.log)"
grep -q 'seed-lists: 7 personal agent tokens' "$LOADTEST_ROOT/logs/seed-lists.log" ||
  fail "loadgen seed-lists did not say it minted the seven people's tokens ($LOADTEST_ROOT/logs/seed-lists.log)"
boot=$(grep -o 'the first boot on the corpus reported /healthz ok after [0-9]* s' "$out/seed.log" | tail -n 1) ||
  fail "stack.sh seed did not say how long the first boot on the corpus took (seed.log)"
note "$boot"
listboot=$(grep -o 'the boot after the list seed reported /healthz ok after [0-9]* s' "$out/seed.log" | tail -n 1) ||
  fail "stack.sh seed did not say how long the boot after the list seed took (seed.log)"
note "$listboot"
cp -- "$LOADTEST_ROOT/seed.meta.json" "$out/seed.meta.json"
cp -- "$LOADTEST_ROOT/logs/dispatch-seed.log" "$out/dispatch-seed.log"
upload "$out/setup.log" "$out/seed.log" "$out/seed.meta.json" "$out/dispatch-seed.log"
if [ -n "$dump_out" ]; then
  gcloud storage cp --quiet -r "$LOADTEST_CORPUS_DUMP_OUT" "$LOADTEST_CORPUS_DUMP_OUT.json" "$bucket/" >/dev/null ||
    fail "could not copy the corpus dump to $bucket"
  note "the corpus is kept at $bucket/corpus-dump ($(jq -c . "$LOADTEST_CORPUS_DUMP_OUT.json")); a later run takes it as LISTS_CORPUS_DUMP_IN"
  rm -rf -- "$LOADTEST_CORPUS_DUMP_OUT"
fi
[ -z "${LOADTEST_CORPUS_DUMP_IN:-}" ] || rm -rf -- "$LOADTEST_CORPUS_DUMP_IN"

# The roster front, on a port outside the root's block of stack ports (10000 to 11999) and below
# the ephemeral range: the stack's Postgres port plus 2000. Dispatch's ENVOY_URL names it through
# LOADTEST_DISPATCH_ENV; loadgen and the stack's checks reach the listener itself.
listener_port=$(jq -er .ports.listener "$LOADTEST_ROOT/stack.json")
pg_port=$(jq -er .ports.postgres "$LOADTEST_ROOT/stack.json")
front_port=$((pg_port + 2000))
"$lt/stack.sh" loadgen roster-front -listen "127.0.0.1:$front_port" -upstream "http://127.0.0.1:$listener_port" -pad "$pad" \
  >"$out/roster-front.log" 2>&1 &
front_pid=$!
trap 'kill "$front_pid" 2>/dev/null || true' EXIT
for _ in $(seq 1 100); do
  grep -q 'listening on' "$out/roster-front.log" && break
  kill -0 "$front_pid" 2>/dev/null || fail "loadgen roster-front exited: $(cat "$out/roster-front.log")"
  sleep 0.2
done
grep -q 'listening on' "$out/roster-front.log" || fail "loadgen roster-front did not say it listens"
answered=$(printf 'Authorization: Bearer %s' "$(jq -r .listener_token "$LOADTEST_ROOT/stack.json")" |
  curl -fsS --max-time 30 -H @- "http://127.0.0.1:$front_port/v1/sessions?include=unresponsive" | jq length) ||
  fail "the roster front did not answer GET /v1/sessions"
[ "$answered" = "$pad" ] || fail "the roster front answered $answered sessions, not $pad"
printf 'ENVOY_URL=http://127.0.0.1:%s\n' "$front_port" >"$work/dispatch.env"
export LOADTEST_DISPATCH_ENV=$work/dispatch.env

# The disk the stack's Postgres writes its WAL to, and what the step's commits waited on: the data
# directory's volume and pg_test_fsync on it before the step; through the step, pg_stat_io's WAL
# rows every 15 s (stack.sh turns track_wal_io_timing on) and, each second, every backend that
# holds or waits for PostgreSQL's NOTIFY commit lock with its wait event. Every event write
# notifies, and that lock is held through each such commit's WAL flush, so a slow flush stalls
# every writer behind it.
pgdata=$LOADTEST_ROOT/pg/data
{
  printf 'data directory: %s\n' "$pgdata"
  findmnt -no SOURCE,FSTYPE,OPTIONS --target "$pgdata" || true
  df -h "$pgdata" || true
  dev=$(findmnt -no SOURCE --target "$pgdata" 2>/dev/null || true)
  for f in device/model device/vendor queue/rotational queue/scheduler; do
    printf '%s: %s\n' "$f" "$(cat "/sys/class/block/${dev##*/}/$f" 2>/dev/null || true)"
  done
} >"$out/disk.txt" 2>&1
"$LOADTEST_PG_BINDIR/pg_test_fsync" -s 5 -f "$pgdata/../pg_test_fsync.out" >"$out/pg_test_fsync.txt" 2>&1 ||
  note "pg_test_fsync failed (pg_test_fsync.txt)"
rm -f -- "$pgdata/../pg_test_fsync.out"
upload "$out/disk.txt" "$out/pg_test_fsync.txt"
pgq() { "$LOADTEST_PG_BINDIR/psql" -X -At -F $'\t' -h 127.0.0.1 -p "$pg_port" -U postgres -d postgres -c "$1"; }
notify_lock_sql="select to_char(now() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"'), l.pid, l.granted,
  coalesce(a.state, ''), coalesce(a.wait_event_type, ''), coalesce(a.wait_event, ''),
  coalesce(extract(epoch from now() - a.xact_start)::numeric(10, 3)::text, ''),
  left(regexp_replace(coalesce(a.query, ''), '\s+', ' ', 'g'), 60)
  from pg_locks l left join pg_stat_activity a using (pid)
  where l.locktype = 'object' and l.classid = 'pg_database'::regclass and l.objid = 0"
wal_io_sql="select to_char(now() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"'), backend_type, context,
  coalesce(writes, 0), coalesce(write_time, 0), coalesce(fsyncs, 0), coalesce(fsync_time, 0)
  from pg_stat_io where object = 'wal'"
printf 'at\tpid\tgranted\tstate\twait_event_type\twait_event\txact_s\tquery\n' >"$out/notify-lock.tsv"
printf 'at\tbackend_type\tcontext\twrites\twrite_ms\tfsyncs\tfsync_ms\n' >"$out/wal-io.tsv"
(while :; do pgq "$notify_lock_sql" >>"$out/notify-lock.tsv" 2>/dev/null || true; sleep 1; done) &
notify_sampler=$!
(while :; do pgq "$wal_io_sql" >>"$out/wal-io.tsv" 2>/dev/null || true; sleep 15; done) &
wal_sampler=$!
trap 'kill "$front_pid" "$notify_sampler" "$wal_sampler" 2>/dev/null || true' EXIT

# The step: every route of the mix at its rate (the mix's weights are rates a second, so the step's
# request rate is their sum), the writes at ten times production's, behind the probe.
mix=$lt/routes-INFRA-7293.txt
requests=$(awk '$1 !~ /^#/ && NF == 5 { s += $1 } END { printf "%.1f", s }' "$mix")
step=$LOADTEST_ROOT/runs/lists
logged step "$lt/run-step.sh" lists --events "$events" --sessions "$sessions" --requests "$requests" \
  --warmup "$warmup" --duration "$duration" --route-mix "$mix" --probe --out "$step" ||
  { [ ! -f "$step.not-run.json" ] || upload "$step.not-run.json"; upload "$out/step.log"; fail "run-step.sh failed (step.log)"; }
kill "$notify_sampler" "$wal_sampler" 2>/dev/null || true
tar -czf "$out/pg-log.tgz" -C "$LOADTEST_ROOT/pg" log || note "could not archive the stack's Postgres log"
upload "$out/notify-lock.tsv" "$out/wal-io.tsv"
[ ! -s "$out/pg-log.tgz" ] || upload "$out/pg-log.tgz"
grep -q '^probe: PASS' "$out/step.log" || fail "the step's probe did not pass (step.log)"
# A step set aside is no verdict, but its access log is still judged below, for the record.
set_aside=
! grep -q 'IS SET ASIDE' "$out/step.log" || set_aside=1
grep -q 'step lists done in' "$out/step.log" || fail "run-step.sh did not say the step was done (step.log)"
gzip -1 -c "$step/dispatch.log" >"$out/dispatch.log.gz"
for f in TABLES.md summary.json meta.json run.log arrivals.json pg-statements.json; do
  [ ! -f "$step/$f" ] || cp -- "$step/$f" "$out/$f"
done
upload "$out/step.log" "$out/TABLES.md" "$out/summary.json" "$out/meta.json" "$out/run.log" "$out/dispatch.log.gz"

# Dispatch read the front's roster: the roster it stored during the window (route_roster, the
# listener's answer Dispatch keeps for every process) holds the front's $pad sessions, where the
# listener's own would hold about a thousand. The list seed's own stored roster is older than the
# window, so it cannot stand in. The access log's bytes are what went on the wire, which Dispatch
# compresses for a client that takes gzip, as loadgen's does, so they count no sessions.
from=$(jq -er .window_start "$step/meta.json")
to=$(jq -er .window_end "$step/meta.json")
step_db=$(jq -r '.dispatch_db // "dispatch"' "$LOADTEST_ROOT/stack.json")
stored=$("$LOADTEST_PG_BINDIR/psql" -X -At -h 127.0.0.1 -p "$pg_port" -U postgres -d "$step_db" -c \
  "select jsonb_array_length(sessions) || ' ' || sent_at from public.route_roster where answered and sent_at >= '$from'::timestamptz") ||
  fail "the step's stored roster could not be read from database $step_db"
[ -n "$stored" ] || fail "Dispatch stored no listener answer during the window: it did not read the front"
[ "${stored%% *}" = "$pad" ] || fail "the roster Dispatch stored during the window holds ${stored%% *} sessions, not the front's $pad"
note "Dispatch stored the front's roster during the window: $pad sessions, sent at ${stored#* }"
agents=$(awk '/msg="dispatch: request"/ && / route=\/api\/v1\/agents / && / status=200 / {
    for (i = 1; i <= NF; i++) if ($i ~ /^bytes=/) { split($i, kv, "="); print kv[2] } }' "$step/dispatch.log" | sort -n)
[ -n "$agents" ] || fail "the step's dispatch.log holds no GET /api/v1/agents answered 200"
note "GET /api/v1/agents answered 200 $(wc -l <<<"$agents") times, a median $(awk '{ b[NR] = $1 } END { print b[int((NR + 1) / 2)] }' <<<"$agents") bytes on the wire"

# The report: each route's offered and completed counts, p50, p95 and p99 of elapsed_ms, the
# count of 1 s or more and the 5xx count, judged on the read limits.
verdict=0
logged report "$lt/stack.sh" loadgen accesslog -log "$step/dispatch.log" -from "$from" -to "$to" -mix "$mix" \
  -summary "$step/summary.json" -judge || verdict=$?
{
  printf '# c-limits run %s\n\n' "$LISTS_RUN"
  [ -z "$set_aside" ] || printf '**Set aside: no verdict.** The generator did not keep its schedule (step.log); the table judges the access log for the record alone.\n\n'
  printf 'Harness %s, Dispatch %s, %s, %s CPUs (request = limit), %s sessions registered and %s in the roster, %s writes/s and %s requests/s, %s warm-up and %s window (%s to %s).\n\n' \
    "$LISTS_HARNESS_COMMIT" "$LOADTEST_DISPATCH_COMMIT" "$pg" "$LISTS_CPUS" "$sessions" "$pad" "$events" "$requests" "$warmup" "$duration" "$from" "$to"
  printf 'The corpus: %s; %s.\n\n' "${dump_in:-made by cmd/dispatch-seed at $LOADTEST_DISPATCH_COMMIT}" "$boot"
  cat "$out/report.log"
  printf '\n## The WAL and the NOTIFY commit lock in the window\n\n'
  window_s=$(($(date -d "$to" +%s) - $(date -d "$from" +%s)))
  awk -F'\t' -v from="${from:0:19}" -v to="${to:0:19}" -v window_s="$window_s" 'NR > 1 && substr($1, 1, 19) >= from && substr($1, 1, 19) <= to {
      s = substr($1, 1, 19); seen[s] = 1; if ($3 == "f") waited[s] = 1; else if ($6 != "") holder[$5 ":" $6]++; else holder["no wait event"]++ }
    END { n = 0; w = 0; for (s in seen) { n++; if (s in waited) w++ }
      printf "Seconds of the %d s window with a backend holding the lock: %d; with a backend waiting for it: %d (%.1f%%).\n", window_s, n, w, 100 * w / window_s
      for (h in holder) printf "Samples of a holder waiting on %s: %d.\n", h, holder[h] }' "$out/notify-lock.tsv"
  awk -F'\t' -v from="${from:0:19}" -v to="${to:0:19}" 'NR > 1 { t = substr($1, 1, 19); if (t <= from) { first = t } if (t <= to) { last = t }
      f[t] += $6; ms[t] += $7 }
    END { if (first == "" || last == "" || f[last] == f[first]) { print "No WAL fsync was counted in the window."; exit }
      printf "WAL fsyncs from %s to %s: %d, %.1f ms in all, %.3f ms each.\n", first, last, f[last] - f[first], ms[last] - ms[first], (ms[last] - ms[first]) / (f[last] - f[first]) }' "$out/wal-io.tsv"
  printf '\nThe disk: %s; pg_test_fsync, one 8 kB write: %s.\n' "$(sed -n 2p "$out/disk.txt")" \
    "$(grep -m1 '^ *fdatasync ' "$out/pg_test_fsync.txt" | tr -s ' ')"
} >"$out/report.md"
upload "$out/report.md"
printf '\n========== the report ==========\n' >&2
cat "$out/report.md" >&2
[ -z "$set_aside" ] || fail "the step was set aside: its generator did not keep its schedule (step.log); report.md judges its access log for the record alone"
if grep -q '^PASS: every one of' "$out/report.log" && ((verdict == 0)); then
  note "every route met the read limits"
  exit 0
fi
grep -q 'routes fail the read limits' "$out/report.log" || fail "loadgen accesslog -judge gave no verdict (report.log)"
note "at least one route failed the read limits (report.md)"
exit 3
