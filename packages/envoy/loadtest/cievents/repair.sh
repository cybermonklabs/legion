#!/usr/bin/env bash
# W2-E4 Step 6's run (README.md beside this file, "Step 6"): the CI repair measured at 10x the
# busiest hour. Run it in a remote build Job, as load.sh is:
#
#   repair.sh [--phases NAME=DURATION,…] [--tail DURATION]
#
# It drives a simulated GitHub CI (ci-repair-sim) through the real listener and lane into
# dispatchd-test, withholding deliveries it records, and answers the repair's reads from a
# stand-in that knows the true state. It exits 0 when every reading passed, 1 when one failed, and
# 2 when it could not see what a reading reads (UNKNOWN), or on a usage error.
#
# No wait of the repair is shortened: the build carries the test hooks, and
# DISPATCH_TEST_CI_OVERDUE_AFTER is never set, so the step runs production's waits and its
# delivery reconcile runs at production's 5-minute interval.
set -euo pipefail

HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd -- "$HERE/../../../.." && pwd)
ENVOY=$ROOT/packages/envoy
PHASES=1x=1h,10x=3h,1x-after=2h
# TAIL bounds the wait after the last phase for the owed objects to be applied (ci-repair-sim run
# -tail). A smoke run gives it less than the full run's 90 minutes, and the Job's deadline must
# hold the seed, the phases and the tail together.
TAIL=90m
# --explain-only seeds the record, EXPLAINs the repair's queries over it (explain_only, below) and
# stops before any traffic: the 35-minute preflight of the step's query time.
EXPLAIN_ONLY=0
EXPLAIN_RUNS=${EXPLAIN_RUNS:-3}
# --d7-bench runs --explain-only's EXPLAIN of today's view, then stops Dispatch and measures plan
# D7's bounded-marks candidate over the same seed (ci-repair-sim d7bench, its flags in D7_FLAGS):
# the benchmark POLL authorized on INFRA-3663. It exits 0 when every verdict passed, 1 when one
# failed, 2 when one is UNKNOWN.
D7_BENCH=0
D7_FLAGS=${D7_FLAGS:-}
USAGE="usage: repair.sh [--phases NAME=DURATION,…] [--tail DURATION] [--explain-only] [--d7-bench]"
while [ "$#" -gt 0 ]; do
  case $1 in
    --phases)
      [ "$#" -ge 2 ] || { echo "$USAGE" >&2; exit 2; }
      PHASES=$2
      shift
      ;;
    --tail)
      [ "$#" -ge 2 ] || { echo "$USAGE" >&2; exit 2; }
      TAIL=$2
      shift
      ;;
    --explain-only) EXPLAIN_ONLY=1 ;;
    --d7-bench) EXPLAIN_ONLY=1 D7_BENCH=1 ;;
    *) echo "$USAGE" >&2; exit 2 ;;
  esac
  shift
done
OUT=${OUT:-/work/out/ci-repair}
DATA=${DATA:-/work/data/ci-repair}
NATS_URL=nats://127.0.0.1:14222
NATS_URLS=nats://127.0.0.1:14222,nats://127.0.0.1:14223,nats://127.0.0.1:14224
LISTENER_URL=http://127.0.0.1:19020
DISPATCH_URL=http://127.0.0.1:19031
STANDIN_ADDR=127.0.0.1:19040
SECRET=ci-repair-test-secret
PIDS=()
RUNNER=

# The pod's $OUT is gone when the Job ends, so a stop prints the tail of each log it names.
unknown() {
  local word
  for word in $*; do
    [ -f "$word" ] || continue
    printf -- '--- %s, last 60 lines:\n' "$word" >&2
    tail -60 "$word" >&2
  done
  printf 'UNKNOWN: %s\n' "$*" >&2
  exit 2
}
failed() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

# explain_only EXPLAINs, over the seeded record, the repair's queries as the checkout's source holds
# them (sim query), never copies: RepairStep.dueNeeds EXPLAIN_RUNS times with the step's binds at
# now (W 10 min, G and GJob 2 min, cutoff and now, longestWait 6 h; route D's 7th, cutoff less
# contracts.GitHubCICopyTTL, where dueNeeds takes it); the needs view's three costliest parts alone
# (needs 3, 2 and 6); and route D's dueReceiptDebts, where the source holds it, as
# expiredReceiptNeeds binds it (cutoff less the TTL, 100 reads a pass). Each time goes to the Job's
# log and each plan to $OUT.
explain_only() {
  local src=$ENVOY/internal/dispatch/cievents binds types args ttl i need
  "$DATA/bin/sim" query -source "$src/repair.go" -func dueNeeds > "$OUT/due-needs.sql" || unknown "sim query could not read dueNeeds"
  binds=$(grep -o '\$[0-9]\+' "$OUT/due-needs.sql" | tr -d '$' | sort -n | tail -1)
  ttl=$(sed -n 's/^const GitHubCICopyTTL = \([0-9]\+\) \* time\.Hour$/\1/p' "$ENVOY/internal/contracts/github_ci.go" 2> /dev/null)
  types="bigint, bigint, bigint, timestamptz, timestamptz, bigint"
  args="600000000, 120000000, 120000000, now(), now(), 21600000000"
  case $binds in
    6) ;;
    7)
      [ -n "$ttl" ] || unknown "dueNeeds takes a 7th bind and contracts.GitHubCICopyTTL is not N * time.Hour"
      types="$types, timestamptz"
      args="$args, now() - interval '$ttl hours'"
      ;;
    *) unknown "dueNeeds takes $binds binds; the preflight binds 6 or 7" ;;
  esac
  echo "explain: dueNeeds with $binds binds ($args)"
  for i in $(seq 1 "$EXPLAIN_RUNS"); do
    { printf 'PREPARE due(%s) AS\n' "$types"; cat "$OUT/due-needs.sql"; printf ';\nEXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) EXECUTE due(%s);\n' "$args"; } |
      psql "$DATABASE" -X -qAt -v ON_ERROR_STOP=1 > "$OUT/explain-due-needs-$i.json" 2> "$OUT/explain-due-needs-$i.err" ||
      unknown "the EXPLAIN of dueNeeds failed; see $OUT/explain-due-needs-$i.err"
    echo "explain: dueNeeds run $i: $(jq '.[0]["Execution Time"]' "$OUT/explain-due-needs-$i.json") ms, $(jq '.[0].Plan["Actual Rows"]' "$OUT/explain-due-needs-$i.json") rows"
  done
  for need in 3 2 6; do
    psql "$DATABASE" -X -qAt -v ON_ERROR_STOP=1 -c "EXPLAIN (ANALYZE, BUFFERS) SELECT * FROM ci_repair_needs WHERE need = $need" \
      > "$OUT/explain-need-$need.txt" 2>&1 || unknown "the EXPLAIN of need $need failed; see $OUT/explain-need-$need.txt"
    echo "explain: need $need alone: $(grep -o 'Execution Time: .*' "$OUT/explain-need-$need.txt")"
  done
  if [ -f "$src/repair_receipts.go" ] && "$DATA/bin/sim" query -source "$src/repair_receipts.go" -const dueReceiptDebts > "$OUT/due-receipt-debts.sql" 2> /dev/null; then
    [ -n "$ttl" ] || unknown "dueReceiptDebts is in the source and contracts.GitHubCICopyTTL is not N * time.Hour"
    { printf 'PREPARE debts(timestamptz, int) AS\n'; cat "$OUT/due-receipt-debts.sql"
      printf ";\nEXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) EXECUTE debts(now() - interval '%s hours', 100);\n" "$ttl"; } |
      psql "$DATABASE" -X -qAt -v ON_ERROR_STOP=1 > "$OUT/explain-receipt-debts.json" 2> "$OUT/explain-receipt-debts.err" ||
      unknown "the EXPLAIN of dueReceiptDebts failed; see $OUT/explain-receipt-debts.err"
    echo "explain: dueReceiptDebts: $(jq '.[0]["Execution Time"]' "$OUT/explain-receipt-debts.json") ms, $(jq '.[0].Plan["Actual Rows"]' "$OUT/explain-receipt-debts.json") rows"
  else
    echo "explain: dueReceiptDebts: not in this source (no route D)"
  fi
}
cleanup() {
  local p
  for p in "${PIDS[@]}"; do kill "$p" 2> /dev/null || :; done
  for p in "${PIDS[@]}"; do wait "$p" 2> /dev/null || :; done
}
trap cleanup EXIT
trap 'exit 130' INT TERM

LISTENER_ROOT=${RT_SECOND_ROOT:-}
[ -n "$LISTENER_ROOT" ] || unknown "no listener under test: run the Job with --second-ref <commit> (RT_SECOND_ROOT)"
: "${DISPATCH_TEST_DATABASE_URL:?the Job must name its PostgreSQL server in DISPATCH_TEST_DATABASE_URL}"
for cmd in go curl jq psql python3 tar sha256sum base64; do command -v "$cmd" > /dev/null || unknown "missing $cmd"; done
mkdir -p "$OUT" "$DATA"
[ ! -e "$OUT/run-started" ] || unknown "$OUT was used by another run; set OUT to a new directory"
date -u +%FT%T.%NZ > "$OUT/run-started"
mkdir -p "$DATA/bin" "$DATA/tools" "$DATA/home/.config" "$DATA/home/.cache" "$DATA/home/.local/share" "$DATA/web" "$DATA/tmp"
# Each mark goes to the Job's log as well as to phases.tsv, which the pod loses when it ends: a run
# the Job's deadline kills prints no report, and its last mark says how far it came.
mark() { printf '%s\t%s\n' "$1" "$(date -u +%FT%T.%NZ)" | tee -a "$OUT/phases.tsv"; }

# The seed and the run write their own logs under $OUT, which the pod loses when the Job ends, so
# their progress lines go to the Job's log as they are written: the seed's day, the run's world,
# and the deliveries sent and owed objects applied every 5 minutes.
(tail -n +1 -F "$OUT/seed.log" "$OUT/sim.log" 2> /dev/null |
  grep --line-buffered -E '^(seed:|progress:|world generated|every delivery sent|WARNING|STOPPED)') &
PIDS+=($!)

# The stream holds every delivery of the run: under limits retention nothing leaves it as Dispatch
# reads. The full world's webhook bodies are about 71.4 GiB (9,210,007 deliveries, a mean of 8,323
# bytes in a sample of 94,949), and the 40 GiB stream of run 20261221T220518Z-e35b5918bc52-9b4c
# refused every send from 4,451,878 sent. These sizes are the test's own, not a production limit.
# A lower STREAM_MAX_BYTES forces a full stream: the control of the run's stop (sim run
# -refuse-limit, REFUSE_LIMIT).
STREAM_MAX_BYTES=${STREAM_MAX_BYTES:-107374182400}
FILE_STORE=${FILE_STORE:-118111600640}
REFUSE_LIMIT=${REFUSE_LIMIT:-10m}

# The tools, each held to its release's sha256 (.github/ci-tools.yaml's rows), as load.sh does.
curl -fsSL -o "$DATA/tools/nats-server.tgz" https://github.com/nats-io/nats-server/releases/download/v2.15.4/nats-server-v2.15.4-linux-amd64.tar.gz
printf '%s  %s\n' f18e89a0646174fef4eae3ba9f6e8bec96f277657f089f1c2e6b51d3f37b9d85 "$DATA/tools/nats-server.tgz" | sha256sum -c -
tar -xzf "$DATA/tools/nats-server.tgz" -C "$DATA/tools"
NATSD=$DATA/tools/nats-server-v2.15.4-linux-amd64/nats-server
curl -fsSL -o "$DATA/tools/natscli.zip" https://github.com/nats-io/natscli/releases/download/v0.5.2/nats-0.5.2-linux-amd64.zip
printf '%s  %s\n' 9dddf92072bba154c11a08165718fb6ee42af1f25ce4f1bb284d2fc141abcff2 "$DATA/tools/natscli.zip" | sha256sum -c -
python3 -m zipfile -e "$DATA/tools/natscli.zip" "$DATA/tools/natscli"
NATSCLI=$DATA/tools/natscli/nats-0.5.2-linux-amd64/nats
chmod +x "$NATSCLI"
nats() { "$NATSCLI" --server "$NATS_URL" "$@"; }

# The rig and Dispatch from this checkout, Dispatch with the test hooks (dispatchd-test), and the
# listener and envoy-infra from the Job's second tree.
(cd "$ENVOY" && go build -o "$DATA/bin/sim" ./loadtest/cmd/ci-repair-sim &&
  go build -tags testhooks -o "$DATA/bin/dispatch" ./cmd/dispatch)
git -C "$ROOT" rev-parse HEAD > "$OUT/dispatch-revision.txt"
(cd "$LISTENER_ROOT/packages/envoy" && go build -o "$DATA/bin/listener" ./cmd/listener)
(cd "$LISTENER_ROOT/packages/envoy/infra" && go build -o "$DATA/bin/infra" ./cmd/envoy-infra)
git -C "$LISTENER_ROOT" rev-parse HEAD > "$OUT/listener-revision.txt"
sha256sum "$DATA/bin/"* "$NATSD" "$NATSCLI" > "$OUT/binaries.sha256"
printf '%s' "$SECRET" > "$DATA/secret"
"$DATA/bin/sim" keygen -out "$DATA/app.pem"
mark built

# Three nats-server 2.15.4 in one cluster on loopback, as load.sh starts them.
for i in 0 1 2; do
  mkdir -p "$DATA/js-$i"
  cat > "$DATA/nats-$i.conf" << EOF
server_name: ci-repair-$i
host: 127.0.0.1
port: $((14222 + i))
http_port: $((18222 + i))
jetstream { store_dir: "$DATA/js-$i", max_file_store: $FILE_STORE }
cluster { name: ci-repair, host: 127.0.0.1, port: $((16222 + i)), routes: [nats://127.0.0.1:16222, nats://127.0.0.1:16223, nats://127.0.0.1:16224] }
EOF
  "$NATSD" -c "$DATA/nats-$i.conf" > "$OUT/nats-$i.log" 2>&1 &
  PIDS+=("$!")
done
# Each server ready with JetStream current: plain /healthz answers 200 only once the server has a
# JetStream meta leader. js-enabled-only=true answers as soon as JetStream starts, before the
# cluster elects that leader, and the buckets create then timed out reading envoy_interests (run
# 20261220T192102Z-6cb84494577a-1684).
for i in 0 1 2; do
  ready=0
  for _ in $(seq 1 180); do
    if curl -fsS "http://127.0.0.1:$((18222 + i))/healthz" > /dev/null 2>&1; then ready=1; break; fi
    sleep 1
  done
  [ "$ready" = 1 ] || unknown "nats-server $i did not report JetStream current; see $OUT/nats-$i.log"
done
"$DATA/bin/infra" buckets create --nats "$NATS_URL" --replicas 3 > "$OUT/buckets.log" 2>&1 || unknown "envoy-infra buckets create failed; see $OUT/buckets.log"

LISTENER_KEY=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
AGENT_KEY=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
env -i PATH="$PATH" HOME="$DATA/home" PORT=19020 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=ci-repair-rig NATS_URLS="$NATS_URLS" \
  ENVOY_API_TOKEN="$LISTENER_KEY" ENVOY_ALLOW_REMOTE_NATS=1 ENVOY_WEBHOOKS=github ENVOY_GITHUB_WEBHOOK_SECRET="$SECRET" \
  ENVOY_REVIEWER_APP_ID=1 ENVOY_NATS_REPLICAS=3 ENVOY_STREAM_MAX_BYTES="$STREAM_MAX_BYTES" ENVOY_GITHUB_CI_COPIES=on \
  "$DATA/bin/listener" > "$OUT/listener.log" 2>&1 &
LPID=$!
PIDS+=("$LPID")
ready=0
for _ in $(seq 1 300); do
  if grep -q 'envoy-listener webhooks open' "$OUT/listener.log"; then ready=1; break; fi
  kill -0 "$LPID" 2> /dev/null || break
  sleep 1
done
[ "$ready" = 1 ] || unknown "the listener did not open its webhooks; see $OUT/listener.log"
for _ in $(seq 1 300); do
  if nats stream info ENVOY_NOTIFICATIONS --json > "$OUT/stream-start.json" 2> /dev/null; then break; fi
  sleep 1
done
[ -s "$OUT/stream-start.json" ] || unknown "the listener did not create ENVOY_NOTIFICATIONS; see $OUT/listener.log"
mark listener-ready

# Dispatch on a database of its own, reading GitHub through the stand-in. The App key is the run's
# own, which the stand-in's JWT check accepts.
DBNAME=ci_repair_$$
DATABASE=$(python3 -c 'import sys, urllib.parse as u; p = u.urlsplit(sys.argv[1]); print(u.urlunsplit((p.scheme, p.netloc, "/" + sys.argv[2], p.query, p.fragment)))' \
  "$DISPATCH_TEST_DATABASE_URL" "$DBNAME")
psql "$DISPATCH_TEST_DATABASE_URL" -v ON_ERROR_STOP=1 -X -c "CREATE DATABASE $DBNAME" > "$OUT/database-create.txt"
psql "$DATABASE" -v ON_ERROR_STOP=1 -X -c "CREATE EXTENSION IF NOT EXISTS pg_stat_statements" >> "$OUT/database-create.txt" 2>&1 ||
  echo "pg_stat_statements is not available: the report reads no Dispatch execution count" >> "$OUT/database-create.txt"

# The stand-in and the traffic: the run waits for the start file, so the seed and the first EXPLAIN
# happen before any delivery.
"$DATA/bin/sim" run -listener "$LISTENER_URL/webhook/github" -secret-file "$DATA/secret" -key "$DATA/app.pem" \
  -addr "$STANDIN_ADDR" -database "$DATABASE" -nats "$NATS_URL" -dispatch "$DISPATCH_URL" -out "$OUT" \
  -fixtures "$ENVOY/scripts/fixtures/github/recorded" \
  -start-file "$DATA/start" -repair-source "$ENVOY/internal/dispatch/cievents/repair.go" -phases "$PHASES" -tail "$TAIL" \
  -refuse-limit "$REFUSE_LIMIT" \
  > "$OUT/sim.log" 2>&1 &
RUNNER=$!
PIDS+=("$RUNNER")
ready=0
for _ in $(seq 1 120); do
  if grep -q 'stand-in ready' "$OUT/sim.log"; then ready=1; break; fi
  kill -0 "$RUNNER" 2> /dev/null || break
  sleep 1
done
[ "$ready" = 1 ] || unknown "the stand-in did not come up; see $OUT/sim.log"

# start_dispatch starts Dispatch reading GitHub at $1 and waits for /healthz and dispatch-ci.
start_dispatch() {
  local ok=0
  env -i PATH="$PATH" HOME="$DATA/home" XDG_CONFIG_HOME="$DATA/home/.config" XDG_CACHE_HOME="$DATA/home/.cache" \
    XDG_DATA_HOME="$DATA/home/.local/share" TMPDIR="$DATA/tmp" DATABASE_URL="$DATABASE" DISPATCH_AGENT_TOKEN="$AGENT_KEY" \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=19031 DISPATCH_SERVER_URL="$DISPATCH_URL" DISPATCH_WEB_DIST="$DATA/web" \
    ENVOY_URL="$LISTENER_URL" ENVOY_TOKEN="$LISTENER_KEY" NATS_URLS="$NATS_URLS" \
    DISPATCH_APP_CLIENT_ID=Iv1.ci-repair-sim DISPATCH_APP_ID=4242 DISPATCH_APP_SLUG=ci-repair-sim \
    DISPATCH_APP_PEM_B64="$(base64 -w0 "$DATA/app.pem")" DISPATCH_GITHUB_API_BASE="$1" \
    "$DATA/bin/dispatch" >> "$OUT/dispatch.log" 2>&1 &
  DPID=$!
  PIDS+=("$DPID")
  for _ in $(seq 1 600); do
    if curl -fsS --max-time 5 "$DISPATCH_URL/healthz" > /dev/null 2>&1 &&
      nats consumer info ENVOY_NOTIFICATIONS dispatch-ci --json > "$OUT/dispatch-ci-start.json" 2> /dev/null; then
      ok=1
      break
    fi
    kill -0 "$DPID" 2> /dev/null || break
    sleep 1
  done
  [ "$ok" = 1 ] || unknown "Dispatch did not answer /healthz and create dispatch-ci; see $OUT/dispatch.log"
}
start_dispatch "http://$STANDIN_ADDR"
mark dispatch-ready

# The CI lane's activation (INFRA-7179 spec v26): from now the listener copies every CI delivery
# onto the lane and the intake holds a stored position, and until one is recorded the record counts
# no head whole. A fact counts as made after the activation only when its GitHub time is more than
# 5 minutes after the activation's database time. The command returns once it has read back the
# applied row, so the traffic starts no earlier than 6 minutes after its return (the time the start
# file holds). The seed's 30 days of rows are all from before the activation by their GitHub times.
jq -n --arg at "$(date -u +%FT%T.%NZ)" --arg replica ci-repair-rig \
  '{observed_at: $at, receivers: [{name: "envoy-listener", platform: "process", endpoints: [$replica],
    replicas: [{id: $replica, copies: true, terminating: false}]}]}' > "$OUT/activation-evidence.json"
env -i PATH="$PATH" HOME="$DATA/home" DATABASE_URL="$DATABASE" NATS_URLS="$NATS_URLS" \
  "$DATA/bin/dispatch" ci-lane activate --generation 1 --id "step6-$(date -u +%Y%m%dT%H%M%SZ)" \
  --evidence "$OUT/activation-evidence.json" > "$OUT/activation.log" 2>&1 ||
  unknown "the CI lane's activation failed; see $OUT/activation.log"
NOT_BEFORE=$(date -u -d '+6 minutes' +%FT%T.%NZ)
mark activated

# The seed: 30 days of the CI record, the askable heads and the year's given-up rows, then the
# view's query time over them.
"$DATA/bin/sim" seed -database "$DATABASE" -out "$OUT/seed.json" > "$OUT/seed.log" 2>&1 ||
  unknown "the seed failed; see $OUT/seed.log"
ASKABLE=$(jq -r '.askable_heads | "an estimate: \(.estimate) (total \(.total)), read at \(.read_at)"' "$OUT/seed.json")
if [ "$EXPLAIN_ONLY" = 1 ]; then
  explain_only
  mark explained
  [ "$D7_BENCH" = 1 ] || exit 0
  # The benchmark owns the database from here: Dispatch's own passes and the stand-in stop.
  kill "$DPID" "$RUNNER" 2> /dev/null || :
  wait "$DPID" "$RUNNER" 2> /dev/null || :
  mkdir -p "$OUT/d7bench"
  # shellcheck disable=SC2086 # D7_FLAGS is a list of flags
  "$DATA/bin/sim" d7bench -database "$DATABASE" -out "$OUT/d7bench" -repair-source "$ENVOY/internal/dispatch/cievents/repair.go" \
    -view-source "$ENVOY/internal/dispatch/store/migrations/20261220011500_ci_stub_rows.up.sql" $D7_FLAGS 2>&1 | tee "$OUT/d7bench.log" |
    grep --line-buffered '^d7bench:' || :
  mark d7bench
  [ -s "$OUT/d7bench/d7bench.json" ] || unknown "d7bench wrote no report; see $OUT/d7bench.log"
  # Phase B: real Dispatch, this checkout's build with the candidate path the benchmark installed,
  # restarted against d7bench's recording GitHub, runs its own passes under 1x and 10x writes;
  # d7bench times each pass's start (ci_repair_bench_passes) to its first GitHub send.
  D7_GITHUB=127.0.0.1:19041
  # shellcheck disable=SC2086 # D7_DISPATCH_FLAGS is a list of flags
  "$DATA/bin/sim" d7bench -mode dispatch -database "$DATABASE" -out "$OUT/d7bench" \
    -repair-source "$ENVOY/internal/dispatch/cievents/repair.go" \
    -view-source "$ENVOY/internal/dispatch/store/migrations/20261220011500_ci_stub_rows.up.sql" \
    -github-addr "$D7_GITHUB" -ready-file "$DATA/d7-dispatch-ready" ${D7_DISPATCH_FLAGS:-} > "$OUT/d7bench-dispatch.log" 2>&1 &
  D7PID=$!
  PIDS+=("$D7PID")
  for _ in $(seq 1 120); do
    curl -fsS --max-time 2 "http://$D7_GITHUB/rate_limit" > /dev/null 2>&1 && break
    kill -0 "$D7PID" 2> /dev/null || unknown "d7bench's dispatch phase stopped before its GitHub came up; see $OUT/d7bench-dispatch.log"
    sleep 1
  done
  start_dispatch "http://$D7_GITHUB"
  date -u +%FT%T.%NZ > "$DATA/d7-dispatch-ready"
  mark dispatch-restarted
  (tail -n +1 -F "$OUT/d7bench-dispatch.log" 2> /dev/null | grep --line-buffered '^d7bench:') &
  PIDS+=($!)
  wait "$D7PID" || :
  mark d7bench-dispatch
  [ -s "$OUT/d7bench/d7bench-dispatch.json" ] || unknown "d7bench's dispatch phase wrote no report; see $OUT/d7bench-dispatch.log"
  VERDICTS="$(jq -r '[.verdicts[].verdict] | join(" ")' "$OUT/d7bench/d7bench.json") $(jq -r '[.verdicts[].verdict] | join(" ")' "$OUT/d7bench/d7bench-dispatch.json")"
  echo "d7bench verdicts: $VERDICTS"
  case " $VERDICTS " in
    *" FAIL "*) failed "a d7bench verdict failed" ;;
    *" UNKNOWN "*) unknown "a d7bench verdict is UNKNOWN" ;;
  esac
  echo "PASS: every d7bench verdict passed"
  exit 0
fi
"$DATA/bin/sim" explain -database "$DATABASE" -repair-source "$ENVOY/internal/dispatch/cievents/repair.go" \
  -record-source "$ENVOY/internal/dispatch/cievents/record.go" -out "$OUT/explain-before.json" > "$OUT/explain-before.log" 2>&1 || unknown "the first EXPLAIN failed; see $OUT/explain-before.log"
mark seeded

# The traffic starts, no earlier than 6 minutes after the activation; the run ends when every owed
# object is applied or its tail passes. The time goes in by a rename, so the run never reads the
# start file before the time is in it.
printf '%s\n' "$NOT_BEFORE" > "$DATA/start.tmp"
mv "$DATA/start.tmp" "$DATA/start"
mark traffic-started
if ! wait "$RUNNER"; then
  for i in "${!PIDS[@]}"; do [ "${PIDS[$i]}" != "$RUNNER" ] || unset 'PIDS[i]'; done
  # The run stopped before its end, as ended.json says (the listener refused every send for
  # REFUSE_LIMIT, or it failed): the stream's state goes to the Job's log, the report still runs,
  # its end reading UNKNOWN, and the run's and the listener's last lines are printed.
  nats stream info ENVOY_NOTIFICATIONS --json > "$OUT/stream-end.json" 2> /dev/null || :
  jq -r '"stream at the stop: \(.state.messages) msgs, \(.state.bytes) of \(.config.max_bytes) bytes, \(.config.retention) retention"' \
    "$OUT/stream-end.json" 2> /dev/null || echo "stream at the stop: UNKNOWN (no stream info)"
  if "$DATA/bin/sim" report -dir "$OUT" -dispatch-log "$OUT/dispatch.log" -askable "$ASKABLE" > "$OUT/report.log" 2>&1; then
    cat "$OUT/report.md"
  fi
  unknown "the run stopped before its end; see $OUT/sim.log $OUT/listener.log"
fi
for i in "${!PIDS[@]}"; do [ "${PIDS[$i]}" != "$RUNNER" ] || unset 'PIDS[i]'; done
mark traffic-ended

"$DATA/bin/sim" explain -database "$DATABASE" -repair-source "$ENVOY/internal/dispatch/cievents/repair.go" \
  -record-source "$ENVOY/internal/dispatch/cievents/record.go" -out "$OUT/explain-after.json" > "$OUT/explain-after.log" 2>&1 || unknown "the second EXPLAIN failed; see $OUT/explain-after.log"
psql "$DATABASE" -X -qAt -v ON_ERROR_STOP=1 -c "select json_build_object('parked', count(*)) from ci_event_parked" > "$OUT/parked.json" ||
  unknown "the parked count could not be read"
nats consumer info ENVOY_NOTIFICATIONS dispatch-ci --json > "$OUT/dispatch-ci-end.json" 2> /dev/null || :
nats stream info ENVOY_NOTIFICATIONS --json > "$OUT/stream-end.json" 2> /dev/null || :
mark measured

"$DATA/bin/sim" report -dir "$OUT" -dispatch-log "$OUT/dispatch.log" -askable "$ASKABLE" > "$OUT/report.log" 2>&1 ||
  unknown "the report failed; see $OUT/report.log"
cat "$OUT/report.md"
mark reported
VERDICTS=$(jq -r '[.readings[].verdict] | join(" ")' "$OUT/report.json")
case $VERDICTS in
  *UNKNOWN*) unknown "a reading could not be read: $VERDICTS" ;;
  *FAIL*) failed "a reading failed: $VERDICTS" ;;
esac
echo "every reading passed: $VERDICTS"
