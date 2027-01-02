#!/usr/bin/env bash
set -euo pipefail
unset LOADTEST_CORPUS_DUMP_IN LOADTEST_CORPUS_DUMP_OUT

background_pids=()
finished=false
owned_dump_in= owned_dump_out=

stop_background() {
  local pid
  for pid in "${background_pids[@]}"; do
    kill "$pid" 2>/dev/null || true
  done
  for pid in "${background_pids[@]}"; do
    wait "$pid" 2>/dev/null || true
  done
  background_pids=()
}

sample_database() {
  local sql=$1 output=$2 interval=$3 stopped=false child=
  trap 'stopped=true; [ -z "$child" ] || kill "$child" 2>/dev/null || true' TERM
  while ! "$stopped"; do
    pgq "$sql" >>"$output" 2>/dev/null || true
    "$stopped" && break
    sleep "$interval" &
    child=$!
    wait "$child" || true
    wait "$child" 2>/dev/null || true
    child=
  done
}

quiesce() {
  stop_background
  if [ -n "${lt:-}" ] && [ -x "$lt/stack.sh" ]; then
    "$lt/stack.sh" stop
  fi
}

case ${1:-} in
  -h | --help)
    cat <<'EOF'
lists-run.sh: one run of INFRA-7293's read limits (c-limits) in the Kubernetes Job that
lists-job.yaml describes. It takes its settings from the environment and no argument.

  lists-run.sh -h | --help
      Print this help.
  lists-run.sh
      Clone the repository at LISTS_HARNESS_COMMIT, with LOADTEST_DISPATCH_COMMIT beside it; run
      stack.sh setup (PostgreSQL 18 from /usr/lib/postgresql/18/bin), start and seed --corpus
      dispatch-seed; start loadgen roster-front -pad LISTS_PAD on the stack's Postgres port plus
      2000 and point Dispatch's ENVOY_URL at it; run run-step.sh lists --probe with the
      routes-INFRA-7293.txt mix; check that Dispatch stored a roster of LISTS_PAD sessions
      (public.route_roster) since the window began; and judge the window with loadgen accesslog
      -judge. Then stop the stack and collect its logs.

It uploads to LISTS_BUCKET/LISTS_RUN/, as each is made:
  run.txt, setup.log, seed.log, seed.meta.json, dispatch-seed.log
  corpus-dump, corpus-dump.json   under LISTS_CORPUS_DUMP_OUT
  disk.txt, pg_test_fsync.txt     the disk of the data directory, and its fsync times
  notify-lock.tsv, wal-io.tsv     the NOTIFY commit lock each second, the WAL's writes each 15 s
  step.log, TABLES.md, summary.json, meta.json, run.log, dispatch.log.gz   the step's
  lists.not-run.json              why run-step.sh did not run the step
  report.md                       each route's verdict, the lock waits and the WAL fsyncs
  pg-log.tgz, stack-logs.tgz      PostgreSQL's log; the stopped stack's logs, that one included
  collection.txt                  the routes' exit status, the stop time, and the digests and
                                  members of the archive
Its other files (start.log, roster-front.log, report.log and the step's arrivals.json and
pg-statements.json) go there when the harness fails or the step is set aside: it then stops the stack and uploads
logs.tgz, with its output, the stack's logs and the step directories, and a finished corpus dump
that it had not copied.

It exits 0 when every route met the read limits, 3 when at least one did not, and 4 when the
harness failed, the step was set aside (report.md then judges its log for the record alone), or
the logs could not be collected, whatever the routes' verdict. A Dispatch whose GET /api/v2/agents
takes no sort=session_id answers three of the mix's six lines of that list 400, which fails the
route.

The environment:
  LISTS_HARNESS_COMMIT      the 40-hex commit whose loadtest runs; required
  LOADTEST_DISPATCH_COMMIT  the 40-hex commit Dispatch is built from; required
  LISTS_RUN                 the run's name: letters, digits, '.', '_' and '-'; required
  LISTS_CPUS                the container's CPUs, Dispatch's GOMAXPROCS; required
  LISTS_BUCKET              the gs://<bucket>/<prefix> the results go under; required
  LISTS_REPO                the repository it clones (default https://github.com/cybermonklabs/legion.git)
  LISTS_WORK                its scratch directory (default /scratch)
  LISTS_SESSIONS            the step's registered sessions (default 1000)
  LISTS_PAD                 the sessions the roster front answers (default 22890)
  LISTS_EVENTS              the step's writes per second (default 20.6)
  LISTS_WARMUP              the step's warm-up (default 5m)
  LISTS_DURATION            the step's window (default 30m)
  LISTS_CORPUS_DUMP_IN      the gs:// URL of a corpus dump that an earlier run kept, with its .json
                            beside it: restored, not made again
  LISTS_CORPUS_DUMP_OUT     1 keeps the corpus as corpus-dump (above); not with LISTS_CORPUS_DUMP_IN
  LISTS_CORPUS_BOOT_SECONDS how long each of the seed's two long starts of Dispatch may take to
                            answer /healthz, 1 to 86400 (default 10800)
  LOADTEST_MAX_BUSY_BEFORE, LOADTEST_QUIET_WAIT
                            run-step.sh's quiet-box gate (run-step.sh --help)
It ignores LOADTEST_CORPUS_DUMP_IN and LOADTEST_CORPUS_DUMP_OUT.
EOF
    exit 0
    ;;
esac

fail() {
  finished=true
  printf 'lists-run: FAILED: %s\n' "$*" >&2
  if [ -n "${bucket:-}" ] && [ -d "${work:-}" ]; then
    if quiesce; then
      local dirs=()
      [ ! -d "$work/out" ] || dirs+=(out)
      [ ! -d "$work/root/logs" ] || dirs+=(root/logs)
      [ ! -d "$work/root/runs" ] || dirs+=(root/runs)
      [ ! -d "$work/root/pg/log" ] || dirs+=(root/pg/log)
      if ((${#dirs[@]} > 0)) && tar -C "$work" -czf "$work/logs.tgz" "${dirs[@]}" &&
        gcloud storage cp --quiet "$work/logs.tgz" "$bucket/logs.tgz" >/dev/null; then
        printf 'lists-run: the logs are at %s/logs.tgz\n' "$bucket" >&2
      else
        printf 'lists-run: collection failed while archiving or copying the logs to %s\n' "$bucket" >&2
      fi
    else
      printf 'lists-run: collection failed while stopping the stack; no live log archive was accepted\n' >&2
    fi
    local dump=$owned_dump_out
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
collection_failed() {
  finished=true
  printf 'lists-run: collection failed after inner verdict %s: %s\n' "$inner_status" "$*" >&2
  exit 4
}

on_exit() {
  local status=$?
  trap - EXIT
  if [ "$finished" = false ]; then
    fail "the run stopped unexpectedly with status $status"
  fi
  stop_background
}
trap on_exit EXIT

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

export HOME=$work/home TMPDIR=$work/tmp GOCACHE=$work/go-build GOMODCACHE=$work/go-mod CLOUDSDK_CONFIG=$work/gcloud
mkdir -p -- "$HOME" "$TMPDIR" "$GOCACHE" "$GOMODCACHE" "$CLOUDSDK_CONFIG" "$work/out"
out=$work/out

upload() {
  local f
  for f in "$@"; do
    gcloud storage cp --quiet "$f" "$bucket/$(basename -- "$f")" >/dev/null || fail "could not copy $f to $bucket"
  done
}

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

goroot=$(GOTOOLCHAIN=auto go -C "$src/packages/envoy" env GOROOT) || fail "no Go release that the go.mod of $LISTS_HARNESS_COMMIT takes"
export PATH=$goroot/bin:$PATH

export LOADTEST_ROOT=$work/root LOADTEST_SRC=$src LOADTEST_DISPATCH_COMMIT
export LOADTEST_PG_BINDIR=/usr/lib/postgresql/18/bin LOADTEST_GOMAXPROCS=$LISTS_CPUS
unset LOADTEST_SERVER_CPUS LOADTEST_GENERATOR_CPUS LOADTEST_DISPATCH_ENV LOADTEST_ENVOY_RTT

logged setup "$lt/stack.sh" setup || fail "stack.sh setup failed (setup.log)"
pg=$(jq -r '.postgres_version // ""' "$LOADTEST_ROOT/stack.json")
[[ $pg == *"(PostgreSQL) 18"* ]] || fail "the stack runs '$pg', not PostgreSQL 18"
logged start "$lt/stack.sh" start || fail "stack.sh start failed (start.log)"

if [ -n "$dump_in" ]; then
  mkdir -p -- "$work/dump-in"
  gcloud storage cp --quiet -r "$dump_in" "$dump_in.json" "$work/dump-in/" >/dev/null ||
    fail "could not copy the corpus dump $dump_in and $dump_in.json"
  owned_dump_in=$work/dump-in/${dump_in##*/}
  note "the corpus comes from $dump_in: $(jq -c . "$owned_dump_in.json")"
fi
[ -z "$dump_out" ] || owned_dump_out=$work/corpus-dump
LOADTEST_CORPUS_DUMP_IN=$owned_dump_in LOADTEST_CORPUS_DUMP_OUT=$owned_dump_out \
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
  gcloud storage cp --quiet -r "$owned_dump_out" "$owned_dump_out.json" "$bucket/" >/dev/null ||
    fail "could not copy the corpus dump to $bucket"
  note "the corpus is kept at $bucket/corpus-dump ($(jq -c . "$owned_dump_out.json")); a later run takes it as LISTS_CORPUS_DUMP_IN"
  rm -rf -- "$owned_dump_out"
fi
[ -z "$owned_dump_in" ] || rm -rf -- "$owned_dump_in"

listener_port=$(jq -er .ports.listener "$LOADTEST_ROOT/stack.json")
pg_port=$(jq -er .ports.postgres "$LOADTEST_ROOT/stack.json")
front_port=$((pg_port + 2000))

env -i PATH="$LOADTEST_ROOT/bin:/usr/local/bin:/usr/bin:/bin" HOME="$LOADTEST_ROOT/home" TMPDIR="$LOADTEST_ROOT/tmp" \
  "$LOADTEST_ROOT/bin/loadgen" roster-front -listen "127.0.0.1:$front_port" -upstream "http://127.0.0.1:$listener_port" -pad "$pad" \
  >"$out/roster-front.log" 2>&1 &
front_pid=$!
background_pids+=("$front_pid")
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
sample_database "$notify_lock_sql" "$out/notify-lock.tsv" 1 &
notify_sampler=$!
sample_database "$wal_io_sql" "$out/wal-io.tsv" 15 &
wal_sampler=$!
background_pids+=("$notify_sampler" "$wal_sampler")

mix=$lt/routes-INFRA-7293.txt
requests=$(awk '$1 !~ /^#/ && (NF == 5 || (NF == 6 && $6 == "trees")) { s += $1 } END { printf "%.1f", s }' "$mix")
step=$LOADTEST_ROOT/runs/lists
logged step "$lt/run-step.sh" lists --events "$events" --sessions "$sessions" --requests "$requests" \
  --warmup "$warmup" --duration "$duration" --route-mix "$mix" --probe --out "$step" ||
  { [ ! -f "$step.not-run.json" ] || upload "$step.not-run.json"; upload "$out/step.log"; fail "run-step.sh failed (step.log)"; }
kill "$notify_sampler" "$wal_sampler" 2>/dev/null || true
wait "$notify_sampler" 2>/dev/null || true
wait "$wal_sampler" 2>/dev/null || true
background_pids=("$front_pid")
upload "$out/notify-lock.tsv" "$out/wal-io.tsv"
grep -q '^probe: PASS' "$out/step.log" || fail "the step's probe did not pass (step.log)"
set_aside=
! grep -q 'IS SET ASIDE' "$out/step.log" || set_aside=1
grep -q 'step lists done in' "$out/step.log" || fail "run-step.sh did not say the step was done (step.log)"
gzip -1 -c "$step/dispatch.log" >"$out/dispatch.log.gz"
for f in TABLES.md summary.json meta.json run.log arrivals.json pg-statements.json; do
  [ ! -f "$step/$f" ] || cp -- "$step/$f" "$out/$f"
done
upload "$out/step.log" "$out/TABLES.md" "$out/summary.json" "$out/meta.json" "$out/run.log" "$out/dispatch.log.gz"

from=$(jq -er .window_start "$step/meta.json")
to=$(jq -er .window_end "$step/meta.json")
step_db=$(jq -r '.dispatch_db // "dispatch"' "$LOADTEST_ROOT/stack.json")
stored=$("$LOADTEST_PG_BINDIR/psql" -X -At -h 127.0.0.1 -p "$pg_port" -U postgres -d "$step_db" -c \
  "select jsonb_array_length(sessions) || ' ' || sent_at from public.route_roster where answered and sent_at >= '$from'::timestamptz") ||
  fail "the step's stored roster could not be read from database $step_db"
[ -n "$stored" ] || fail "Dispatch stored no listener answer since the window began: it did not read the front"
[ "${stored%% *}" = "$pad" ] || fail "the roster Dispatch stored since the window began holds ${stored%% *} sessions, not the front's $pad"
note "Dispatch stored the front's roster since the window began: $pad sessions, sent at ${stored#* }"
agents=$({
  awk '/msg="dispatch: request"/ && / route=\/api\/v2\/agents / && / status=200 / {
    for (i = 1; i <= NF; i++) if ($i ~ /^(bytes|elapsed_ms|db_ms|roster_wait_ms)=/) { split($i, kv, "="); v[kv[1]] = kv[2] }
    print v["bytes"], v["elapsed_ms"], v["db_ms"], v["roster_wait_ms"] }' "$step/dispatch.log"
  jq -R -r 'select(startswith("{")) | fromjson? | select(.message == "dispatch: request" and .route == "/api/v2/agents" and .status == 200)
    | "\(.bytes) \(.elapsed_ms) \(.db_ms) \(.roster_wait_ms)"' "$step/dispatch.log"
} | sort -n)
[ -n "$agents" ] || fail "the step's dispatch.log holds no GET /api/v2/agents answered 200"
note "GET /api/v2/agents answered 200 $(wc -l <<<"$agents") times, a median $(awk '{ b[NR] = $1 } END { print b[int((NR + 1) / 2)] }' <<<"$agents") bytes on the wire"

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
inner_status=0
if grep -q '^PASS: every one of' "$out/report.log" && ((verdict == 0)); then
  note "every route met the read limits"
else
  grep -q 'routes fail the read limits' "$out/report.log" || fail "loadgen accesslog -judge gave no verdict (report.log)"
  note "at least one route failed the read limits (report.md)"
  inner_status=3
fi
quiesce || collection_failed "stop the stack"
logs_stopped_at=$(date -u +%FT%TZ)
note "log producers stopped at $logs_stopped_at; inner verdict $inner_status"
tar -czf "$out/pg-log.tgz" -C "$LOADTEST_ROOT/pg" log ||
  collection_failed "archive PostgreSQL logs"
tar -C "$work" -czf "$work/stack-logs.tgz" root/logs root/pg/log ||
  collection_failed "archive the stopped stack logs"
{
  printf 'inner_exit_status=%s\nlogs_stopped_at=%s\n' "$inner_status" "$logs_stopped_at" &&
    sha256sum -- "${BASH_SOURCE[0]}" "$work/stack-logs.tgz" &&
    tar -tzf "$work/stack-logs.tgz"
} >"$out/collection.txt" || collection_failed "record archive digest and membership"
for file in "$out/pg-log.tgz" "$work/stack-logs.tgz" "$out/collection.txt"; do
  gcloud storage cp --quiet "$file" "$bucket/$(basename -- "$file")" >/dev/null ||
    collection_failed "upload $(basename -- "$file")"
done
finished=true
exit "$inner_status"
