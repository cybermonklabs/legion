#!/usr/bin/env bash
set -euo pipefail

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
      routes-INFRA-7293.txt mix; check that GET /api/v1/agents answered the padded roster; and
      judge the window with loadgen accesslog -judge. Each file it makes goes to
      LISTS_BUCKET/LISTS_RUN/ as it is made.

It exits 0 when every route met the read limits, 3 when at least one did not, and 4 when the
harness failed.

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
  LOADTEST_MAX_BUSY_BEFORE  the quiet-box gate's bar (default 1, since the Job's node is shared)
EOF
    exit 0
    ;;
esac

fail() {
  printf 'lists-run: FAILED: %s\n' "$*" >&2
  if [ -n "${bucket:-}" ] && [ -d "${work:-}" ]; then
    local dirs=()
    [ ! -d "$work/out" ] || dirs+=(out)
    [ ! -d "$work/root/logs" ] || dirs+=(root/logs)
    if ((${#dirs[@]} > 0)) && tar -C "$work" -czf "$work/logs.tgz" "${dirs[@]}" 2>/dev/null &&
      gcloud storage cp --quiet "$work/logs.tgz" "$bucket/logs.tgz" >/dev/null 2>&1; then
      printf 'lists-run: the logs are at %s/logs.tgz\n' "$bucket" >&2
    else
      printf 'lists-run: the logs could not be copied to %s\n' "$bucket" >&2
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
printf 'run=%s\nharness_commit=%s\ndispatch_commit=%s\ncpus=%s\nsessions=%s\npad=%s\nevents=%s\nwarmup=%s\nduration=%s\nstarted=%s\n' \
  "$LISTS_RUN" "$LISTS_HARNESS_COMMIT" "$LOADTEST_DISPATCH_COMMIT" "$LISTS_CPUS" "$sessions" "$pad" "$events" "$warmup" "$duration" \
  "$(date -u +%FT%TZ)" >"$out/run.txt"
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

export LOADTEST_ROOT=$work/root LOADTEST_SRC=$src LOADTEST_DISPATCH_COMMIT
export LOADTEST_PG_BINDIR=/usr/lib/postgresql/18/bin LOADTEST_GOMAXPROCS=$LISTS_CPUS
export LOADTEST_MAX_BUSY_BEFORE=${LOADTEST_MAX_BUSY_BEFORE:-1}
unset LOADTEST_SERVER_CPUS LOADTEST_GENERATOR_CPUS LOADTEST_DISPATCH_ENV LOADTEST_ENVOY_RTT

logged setup "$lt/stack.sh" setup || fail "stack.sh setup failed (setup.log)"
pg=$(jq -r '.postgres_version // ""' "$LOADTEST_ROOT/stack.json")
[[ $pg == *"(PostgreSQL) 18"* ]] || fail "the stack runs '$pg', not PostgreSQL 18"
logged start "$lt/stack.sh" start || fail "stack.sh start failed (start.log)"

logged seed "$lt/stack.sh" seed --corpus dispatch-seed || fail "stack.sh seed --corpus dispatch-seed failed (seed.log)"
grep -q 'seed done in' "$out/seed.log" || fail "stack.sh seed --corpus dispatch-seed did not say the seed was done (seed.log)"
grep -q 'seed-lists: 7 personal agent tokens' "$LOADTEST_ROOT/logs/seed-lists.log" ||
  fail "loadgen seed-lists did not say it minted the seven people's tokens ($LOADTEST_ROOT/logs/seed-lists.log)"
cp -- "$LOADTEST_ROOT/seed.meta.json" "$out/seed.meta.json"
upload "$out/setup.log" "$out/seed.log" "$out/seed.meta.json"

listener_port=$(jq -er .ports.listener "$LOADTEST_ROOT/stack.json")
front_port=$(($(jq -er .ports.postgres "$LOADTEST_ROOT/stack.json") + 2000))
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

mix=$lt/routes-INFRA-7293.txt
requests=$(awk '$1 !~ /^#/ && NF == 5 { s += $1 } END { printf "%.1f", s }' "$mix")
step=$LOADTEST_ROOT/runs/lists
logged step "$lt/run-step.sh" lists --events "$events" --sessions "$sessions" --requests "$requests" \
  --warmup "$warmup" --duration "$duration" --route-mix "$mix" --probe --out "$step" ||
  { [ ! -f "$step.not-run.json" ] || upload "$step.not-run.json"; upload "$out/step.log"; fail "run-step.sh failed (step.log)"; }
grep -q '^probe: PASS' "$out/step.log" || fail "the step's probe did not pass (step.log)"
if grep -q 'IS SET ASIDE' "$out/step.log"; then
  upload "$out/step.log"
  fail "the step was set aside: its generator did not keep its schedule (step.log)"
fi
grep -q 'step lists done in' "$out/step.log" || fail "run-step.sh did not say the step was done (step.log)"
gzip -1 -c "$step/dispatch.log" >"$out/dispatch.log.gz"
for f in TABLES.md summary.json meta.json run.log arrivals.json pg-statements.json; do
  [ ! -f "$step/$f" ] || cp -- "$step/$f" "$out/$f"
done
upload "$out/step.log" "$out/TABLES.md" "$out/summary.json" "$out/meta.json" "$out/run.log" "$out/dispatch.log.gz"

from=$(jq -er .window_start "$step/meta.json")
to=$(jq -er .window_end "$step/meta.json")
agents=$({
  awk '/msg="dispatch: request"/ && / route=\/api\/v1\/agents / && / status=200 / {
    for (i = 1; i <= NF; i++) if ($i ~ /^(bytes|elapsed_ms|db_ms|roster_wait_ms)=/) { split($i, kv, "="); v[kv[1]] = kv[2] }
    print v["bytes"], v["elapsed_ms"], v["db_ms"], v["roster_wait_ms"] }' "$step/dispatch.log"
  jq -R -r 'select(startswith("{")) | fromjson? | select(.message == "dispatch: request" and .route == "/api/v1/agents" and .status == 200)
    | "\(.bytes) \(.elapsed_ms) \(.db_ms) \(.roster_wait_ms)"' "$step/dispatch.log"
} | sort -n)
[ -n "$agents" ] || fail "the step's dispatch.log holds no GET /api/v1/agents answered 200"
median_bytes=$(awk '{ b[NR] = $1 } END { print b[int((NR + 1) / 2)] }' <<<"$agents")
((median_bytes > 5000000)) || fail "GET /api/v1/agents answered a median $median_bytes bytes: Dispatch did not read the front's $pad sessions"
note "GET /api/v1/agents answered 200 $(wc -l <<<"$agents") times, a median $median_bytes bytes"

verdict=0
logged report "$lt/stack.sh" loadgen accesslog -log "$step/dispatch.log" -from "$from" -to "$to" -mix "$mix" \
  -summary "$step/summary.json" -judge || verdict=$?
{
  printf '# c-limits run %s\n\n' "$LISTS_RUN"
  printf 'Harness %s, Dispatch %s, %s, %s CPUs (request = limit), %s sessions registered and %s in the roster, %s writes/s and %s requests/s, %s warm-up and %s window (%s to %s).\n\n' \
    "$LISTS_HARNESS_COMMIT" "$LOADTEST_DISPATCH_COMMIT" "$pg" "$LISTS_CPUS" "$sessions" "$pad" "$events" "$requests" "$warmup" "$duration" "$from" "$to"
  cat "$out/report.log"
} >"$out/report.md"
upload "$out/report.md"
printf '\n========== the report ==========\n' >&2
cat "$out/report.md" >&2
if grep -q '^PASS: every one of' "$out/report.log" && ((verdict == 0)); then
  note "every route met the read limits"
  exit 0
fi
grep -q 'routes fail the read limits' "$out/report.log" || fail "loadgen accesslog -judge gave no verdict (report.log)"
note "at least one route failed the read limits (report.md)"
exit 3
