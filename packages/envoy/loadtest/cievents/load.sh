#!/usr/bin/env bash
set -euo pipefail

HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd -- "$HERE/../../../.." && pwd)
ENVOY=$ROOT/packages/envoy
# shellcheck source=scripts/e2e/lib/nats-server.sh
source "$ROOT/scripts/e2e/lib/nats-server.sh"
# shellcheck source-path=SCRIPTDIR source=../../scripts/lib/pg-url.sh
. "$ENVOY/scripts/lib/pg-url.sh"
SMOKE=0
ANSWERS=
PASSES=10
RECEIPTS=1065528
LONGEST_WAIT_SECONDS=10
SETTLE_SECONDS=60
LISTENER_BIN=
RETENTION=interest
RATES=$HERE/rates-e1-intake.json
ROUND_TRIP=700us
USAGE="usage: load.sh [--smoke | --answers N [--passes N]] [--listener-bin PATH] [--retention interest|limits] [--round-trip DURATION] [rates.json]"
while [ "$#" -gt 0 ]; do
  case $1 in
    --smoke) SMOKE=1 ;;
    --answers | --passes)
      [ "$#" -ge 2 ] && [[ $2 =~ ^[1-9][0-9]*$ ]] || { echo "$USAGE" >&2; exit 2; }
      if [ "$1" = --answers ]; then ANSWERS=$2; else PASSES=$2; fi
      shift
      ;;
    --listener-bin)
      [ "$#" -ge 2 ] || { echo "$USAGE" >&2; exit 2; }
      LISTENER_BIN=$2
      shift
      ;;
    --retention)
      [ "$#" -ge 2 ] && { [ "$2" = interest ] || [ "$2" = limits ]; } || { echo "$USAGE" >&2; exit 2; }
      RETENTION=$2
      shift
      ;;
    --round-trip)
      [ "$#" -ge 2 ] || { echo "$USAGE" >&2; exit 2; }
      ROUND_TRIP=$2
      shift
      ;;
    -*) echo "$USAGE" >&2; exit 2 ;;
    *) RATES=$1 ;;
  esac
  shift
done
OUT=${OUT:-${TMPDIR:-/tmp}/ci-events-out}
DATA=${DATA:-${TMPDIR:-/tmp}/ci-events-data}
NATS_URL=nats://127.0.0.1:14222
NATS_URLS=nats://127.0.0.1:14222,nats://127.0.0.1:14223,nats://127.0.0.1:14224
LISTENER_URL=http://127.0.0.1:19020
DISPATCH_URL=http://127.0.0.1:19031
RELAY=127.0.0.1:19432
SECRET=ci-events-test-secret
PIDS=()
DPID=
LPID=
OBSERVER=
SAMPLER=

unknown() { printf 'UNKNOWN: %s\n' "$*" >&2; exit 2; }
failed() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
READ_AT_END=0
readings() {
  local sent
  mapfile -t sent < <(sent_files)
  "$DATA/bin/replay" readings -nats "$NATS_URL" -memory "$OUT/nats-memory.jsonl" -phases "$OUT/phases.tsv" -out "$OUT/readings.json" "${sent[@]}" ||
    echo "the readings that judge nothing were not made"
}
cleanup() {
  local p
  [ "$READ_AT_END" = 0 ] || readings || :
  for p in "${PIDS[@]}"; do kill "$p" 2> /dev/null || :; done
  for p in "${PIDS[@]}"; do wait "$p" 2> /dev/null || :; done
}
trap cleanup EXIT
trap 'exit 130' INT TERM

LISTENER_ROOT=${RT_SECOND_ROOT:-}
if [ -z "$LISTENER_BIN" ] && [ -z "$LISTENER_ROOT" ]; then
  unknown "no listener under test: give --listener-bin PATH, or run the Job with --second-ref <commit> (RT_SECOND_ROOT)"
fi
: "${DISPATCH_TEST_DATABASE_URL:?the Job must name its PostgreSQL server in DISPATCH_TEST_DATABASE_URL}"
[ -f "$RATES" ] || unknown "rates file not found: $RATES"
for cmd in go curl jq openssl psql python3 tar sha256sum; do command -v "$cmd" > /dev/null || unknown "missing $cmd"; done
case $DATA in *"'"* | *$'\n'*) unknown "DATA cannot hold a quote or a newline" ;; esac
mkdir -p "$OUT" "$DATA"
[ ! -e "$DATA/run-started" ] || unknown "$DATA was used by another run; set DATA to a new directory"
[ ! -e "$OUT/run-started" ] || unknown "$OUT was used by another run; set OUT to a new directory"
date -u +%FT%T.%NZ > "$DATA/run-started"
cp "$DATA/run-started" "$OUT/run-started"
mkdir -p "$DATA/bin" "$DATA/tools" "$DATA/home/.config" "$DATA/home/.cache" "$DATA/home/.local/share" "$DATA/web" "$DATA/tmp"
mark() { printf '%s\t%s\t%s\n' "$1" "$2" "$(date -u +%FT%T.%NZ)" >> "$OUT/phases.tsv"; }

if [ "$SMOKE" = 1 ]; then
  STREAM_MAX_BYTES=1073741824
  FILE_STORE=2147483648
else
  STREAM_MAX_BYTES=42949672960
  FILE_STORE=51539607552
fi
FILE_STORE=$((FILE_STORE + 2 * STREAM_MAX_BYTES))

curl -fsSL -o "$DATA/tools/nats-server.tgz" https://github.com/nats-io/nats-server/releases/download/v2.15.4/nats-server-v2.15.4-linux-amd64.tar.gz
printf '%s  %s\n' f18e89a0646174fef4eae3ba9f6e8bec96f277657f089f1c2e6b51d3f37b9d85 "$DATA/tools/nats-server.tgz" | sha256sum -c -
tar -xzf "$DATA/tools/nats-server.tgz" -C "$DATA/tools"
NATSD=$DATA/tools/nats-server-v2.15.4-linux-amd64/nats-server
curl -fsSL -o "$DATA/tools/natscli.zip" https://github.com/nats-io/natscli/releases/download/v0.5.2/nats-0.5.2-linux-amd64.zip
printf '%s  %s\n' 9dddf92072bba154c11a08165718fb6ee42af1f25ce4f1bb284d2fc141abcff2 "$DATA/tools/natscli.zip" | sha256sum -c -
python3 -m zipfile -e "$DATA/tools/natscli.zip" "$DATA/tools/natscli"
NATSCLI=$DATA/tools/natscli/nats-0.5.2-linux-amd64/nats
[ -f "$NATSCLI" ] || unknown "the NATS CLI is not at $NATSCLI"
chmod +x "$NATSCLI"
nats() { "$NATSCLI" --server "$NATS_URL" "$@"; }

(cd "$ENVOY" && go build -o "$DATA/bin/replay" ./loadtest/cmd/ci-webhook-replay && go build -o "$DATA/bin/corpus" ./loadtest/cmd/webhook-corpus &&
  go build $(scripts/nats-server-stamp.sh) -o "$DATA/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets && go build -o "$DATA/bin/dispatch" ./cmd/dispatch)
git -C "$ROOT" rev-parse HEAD > "$OUT/dispatch-revision.txt"
if [ -n "$LISTENER_BIN" ]; then
  [ -f "$LISTENER_BIN" ] || unknown "--listener-bin $LISTENER_BIN is not a file"
  cp "$LISTENER_BIN" "$DATA/bin/listener"
  chmod +x "$DATA/bin/listener"
  (cd "$ENVOY/infra" && go build $(nats_server_stamp ..) -o "$DATA/bin/infra" ./cmd/envoy-infra)
  echo "given: $LISTENER_BIN" > "$OUT/listener-revision.txt"
else
  (cd "$LISTENER_ROOT/packages/envoy" && go build -o "$DATA/bin/listener" ./cmd/listener)
  (cd "$LISTENER_ROOT/packages/envoy/infra" && go build $(nats_server_stamp ..) -o "$DATA/bin/infra" ./cmd/envoy-infra)
  git -C "$LISTENER_ROOT" rev-parse HEAD > "$OUT/listener-revision.txt"
fi
go version -m "$DATA/bin/listener" > "$OUT/listener-build.txt" || unknown "go version -m cannot read the listener binary"
sha256sum "$DATA/bin/"* "$NATSD" "$NATSCLI" > "$OUT/binaries.sha256"

jq -e '.corpus.mix | objects' "$RATES" > "$DATA/mix.json" || unknown "the rates file has no .corpus.mix object"
SEED=$(jq -er '.corpus.seed' "$RATES") || unknown "the rates file has no .corpus.seed"
(cd "$ENVOY" && "$DATA/bin/corpus" -mix "$DATA/mix.json" -seed "$SEED" -out "$DATA/corpus") > "$OUT/corpus.log" 2>&1 || unknown "webhook-corpus failed; see $OUT/corpus.log"
jq -c 'select(.route == "github" and (.large != true) and (.event | IN("workflow_job", "workflow_run", "check_run", "check_suite", "status") | not))' \
  "$DATA/corpus/deliveries.jsonl" > "$DATA/corpus/background.jsonl"
[ -s "$DATA/corpus/background.jsonl" ] || unknown "the background corpus is empty"
printf '%s' "$SECRET" > "$DATA/secret"

for i in 0 1 2; do
  mkdir -p "$DATA/js-$i"
  cat > "$DATA/nats-$i.conf" << EOF
server_name: ci-events-$i
host: 127.0.0.1
port: $((14222 + i))
http_port: $((18222 + i))
jetstream { store_dir: "$DATA/js-$i", max_file_store: $FILE_STORE }
cluster { name: ci-events, host: 127.0.0.1, port: $((16222 + i)), routes: [nats://127.0.0.1:16222, nats://127.0.0.1:16223, nats://127.0.0.1:16224] }
EOF
  "$NATSD" -c "$DATA/nats-$i.conf" > "$OUT/nats-$i.log" 2>&1 &
  PIDS+=("$!")
done
for i in 0 1 2; do
  ready=0
  for _ in $(seq 1 120); do
    if curl -fsS "http://127.0.0.1:$((18222 + i))/healthz" > /dev/null 2>&1; then ready=1; break; fi
    sleep 1
  done
  [ "$ready" = 1 ] || unknown "nats-server $i did not become healthy; see $OUT/nats-$i.log"
done
"$DATA/bin/infra" buckets create --nats "$NATS_URL" --replicas 3 > "$OUT/buckets.log" 2>&1 || unknown "envoy-infra buckets create failed; see $OUT/buckets.log"
"$DATA/bin/fixturebuckets" -url "$NATS_URL" -replicas 3 -ci-evidence -ci-evidence-max-bytes "$STREAM_MAX_BYTES" > "$OUT/ci-evidence.log" 2>&1 ||
  unknown "fixturebuckets could not provision the CI streams; see $OUT/ci-evidence.log"

LISTENER_KEY=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
AGENT_KEY=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
env -i PATH="$PATH" HOME="$DATA/home" PORT=19020 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=ci-events-rig NATS_URLS="$NATS_URLS" \
  ENVOY_API_TOKEN="$LISTENER_KEY" ENVOY_ALLOW_REMOTE_NATS=1 ENVOY_WEBHOOKS=github ENVOY_GITHUB_WEBHOOK_SECRET="$SECRET" \
  ENVOY_REVIEWER_APP_ID=1 ENVOY_NATS_REPLICAS=3 ENVOY_STREAM_MAX_BYTES="$STREAM_MAX_BYTES" ENVOY_GITHUB_CI_COPIES=on \
  ENVOY_NOTIFICATIONS_RETENTION="$RETENTION" \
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

stream_holds() {
  local file=$1 generation keeper
  nats stream info ENVOY_NOTIFICATIONS --json > "$file" 2> /dev/null || return 1
  jq -e --argjson bytes "$STREAM_MAX_BYTES" --arg retention "$RETENTION" \
    '.config.retention == $retention and .config.num_replicas == 3 and .config.max_bytes == $bytes' "$file" > /dev/null || return 1
  [ "$RETENTION" = interest ] || return 0
  generation=$(jq -r '.config.metadata["dispatch.stream-generation"] // empty' "$file")
  for keeper in "keep-to-max-age-g$generation" keep-to-max-age; do
    if nats consumer info ENVOY_NOTIFICATIONS "$keeper" --json > "$file.keeper" 2> /dev/null; then
      "$DATA/bin/replay" keeper -consumer "$file.keeper" > "$file.keeper-check" 2>&1
      return
    fi
  done
  return 1
}
retained=0
for _ in $(seq 1 300); do
  if stream_holds "$OUT/stream-start.json"; then retained=1; break; fi
  kill -0 "$LPID" 2> /dev/null || break
  sleep 1
done
[ "$retained" = 1 ] || unknown "ENVOY_NOTIFICATIONS is not on $RETENTION retention (with the required keeper, on interest retention), three copies and max_bytes $STREAM_MAX_BYTES (see $OUT/stream-start.json*)"
echo "retention: $RETENTION" > "$OUT/retention.txt"

DBNAME=ci_events_$$
DATABASE=$(URL="$DISPATCH_TEST_DATABASE_URL" python3 -c 'import os, re, sys; print(re.sub(r"^(\w+://(?:[^/@]*@)?[^/?]*)(?:/[^?]*)?", lambda m: m[1] + "/" + sys.argv[1], os.environ["URL"], count=1))' \
  "$DBNAME")
pg_url_run "$DISPATCH_TEST_DATABASE_URL" psql -v ON_ERROR_STOP=1 -X -c "CREATE DATABASE $DBNAME" -c "SELECT version()" -c "SHOW max_connections" > "$OUT/database-create.txt"
[ "$(pg_url_run "$DATABASE" psql -X -qAt -v ON_ERROR_STOP=1 -c 'SELECT current_database()')" = "$DBNAME" ] ||
  unknown "DISPATCH_TEST_DATABASE_URL leads to another database than the run's own, $DBNAME; a dbname in its query does that"
read -r DATABASE_SERVER RELAYED < <(URL="$DATABASE" python3 -I - "$RELAY" << 'PY'
import os, sys
from urllib.parse import urlsplit
url = urlsplit(os.environ['URL'])
user = url.netloc.rpartition('@')
print('%s:%d' % (url.hostname, url.port or 5432), url._replace(netloc=user[0] + user[1] + sys.argv[1]).geturl())
PY
)
"$DATA/bin/replay" relay -listen "$RELAY" -to "$DATABASE_SERVER" -trip "$ROUND_TRIP" > "$OUT/relay.log" 2>&1 &
PIDS+=("$!")
ready=0
for _ in $(seq 1 60); do
  if grep -q '^ready$' "$OUT/relay.log"; then ready=1; break; fi
  sleep 1
done
[ "$ready" = 1 ] || unknown "the relay to the database did not start; see $OUT/relay.log"
trip_through() {
  "$DATA/bin/replay" trip -database "$1" -through "$(pg_url_without_password "$RELAYED")" -trip "$ROUND_TRIP" -when "$2" -out "$OUT/round-trips.jsonl"
}
measure_trip() { pg_url_run "$DATABASE" trip_through "$1" >> "$OUT/round-trips.log" 2>&1; }
trip_holds() { measure_trip "$1" || unknown "the relay does not add $ROUND_TRIP to a round trip; see $OUT/round-trips.log"; }
trip_holds start

(cd "$ENVOY" && "$DATA/bin/replay" window -rates "$RATES" -out "$DATA") || unknown "the rates file gives no merge window"
WINDOW_REPOS=$(paste -sd, "$DATA/repositories.txt")
GITHUB_APP=()
if [ -z "$ANSWERS" ]; then
  (umask 077 && openssl genrsa -out "$DATA/app-key.pem" 2048 2> /dev/null) || unknown "openssl could not make the GitHub App's key"
  GITHUB_APP=(DISPATCH_APP_CLIENT_ID=ci-events-app DISPATCH_APP_ID=2 DISPATCH_APP_PEM_B64="$(cat "$DATA/app-key.pem")"
    DISPATCH_GITHUB_API_BASE=http://127.0.0.1:9)
fi
start_dispatch() {
  env -i PATH="$PATH" HOME="$DATA/home" XDG_CONFIG_HOME="$DATA/home/.config" XDG_CACHE_HOME="$DATA/home/.cache" \
    XDG_DATA_HOME="$DATA/home/.local/share" TMPDIR="$DATA/tmp" DATABASE_URL="$RELAYED" DISPATCH_AGENT_TOKEN="$AGENT_KEY" \
    "${GITHUB_APP[@]}" DISPATCH_MERGE_WINDOW_REPOS="$WINDOW_REPOS" DISPATCH_MERGE_WINDOW_WORKER_URL=http://127.0.0.1:9 \
    DISPATCH_MERGE_WINDOW_APPROVAL_CHECK="$(sed -n 1p "$DATA/checks.txt")" DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=19031 DISPATCH_SERVER_URL="$DISPATCH_URL" DISPATCH_WEB_DIST="$DATA/web" \
    ENVOY_URL="$LISTENER_URL" ENVOY_TOKEN="$LISTENER_KEY" NATS_URLS="$NATS_URLS" ENVOY_MACHINE_ID=dispatch-local \
    "$DATA/bin/dispatch" >> "$OUT/dispatch.log" 2>&1 &
  DPID=$!
  PIDS+=("$DPID")
  local ok=0
  for _ in $(seq 1 600); do
    if curl -fsS --max-time 5 "$DISPATCH_URL/healthz" > /dev/null 2>&1 &&
      nats consumer info ENVOY_CI_COPIES dispatch-ci --json > "$DATA/dispatch-ci.json" 2> /dev/null; then
      ok=1
      break
    fi
    kill -0 "$DPID" 2> /dev/null || break
    sleep 1
  done
  [ "$ok" = 1 ] || unknown "Dispatch did not answer /healthz and create dispatch-ci; see $OUT/dispatch.log"
}
forget_pid() {
  local p=$1 i
  for i in "${!PIDS[@]}"; do [ "${PIDS[$i]}" != "$p" ] || unset 'PIDS[i]'; done
}
start_dispatch
cp "$DATA/dispatch-ci.json" "$OUT/dispatch-ci-start.json"
pg_url_run "$DATABASE" psql -X -q -v ON_ERROR_STOP=1 > "$OUT/window.txt" << SQL || unknown "the merge window's rows could not be stored; see $OUT/window.txt"
BEGIN;
CREATE TEMP TABLE pulls (repo text, number int, head text) ON COMMIT DROP;
CREATE TEMP TABLE checks (name text) ON COMMIT DROP;
\copy pulls FROM '$DATA/pulls.tsv'
\copy checks FROM '$DATA/checks.txt'
INSERT INTO merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
  SELECT DISTINCT repo, 'main', repeat('b', 40), (SELECT array_agg(name) FROM checks), now() FROM pulls;
INSERT INTO pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) SELECT repo, number, head, 'head-' || number, 'main', 'open' FROM pulls;
INSERT INTO pull_request_window_facts (repo, number, head_sha) SELECT repo, number, head FROM pulls;
COMMIT;
ANALYZE pull_request_heads;
ANALYZE pull_request_window_facts;
SELECT count(*) AS open_pull_requests FROM pull_request_heads;
SQL

"$DATA/bin/replay" observe -nats "$NATS_URL" -out "$OUT/copies.jsonl" > "$OUT/observe.log" 2>&1 &
OBSERVER=$!
PIDS+=("$OBSERVER")
ready=0
for _ in $(seq 1 120); do
  if grep -q '^ready$' "$OUT/observe.log"; then ready=1; break; fi
  kill -0 "$OBSERVER" 2> /dev/null || break
  sleep 1
done
[ "$ready" = 1 ] || unknown "the observer did not create its durable; see $OUT/observe.log"

: > "$OUT/samples.jsonl"
sample() {
  local phase=$1 ts consumer stream live=null
  ts=$(date -u +%FT%T.%NZ)
  curl -fsS --max-time 10 -o "$DATA/metrics.txt" "$DISPATCH_URL/metrics" || return 1
  consumer=$(nats consumer info ENVOY_CI_COPIES dispatch-ci --json) || return 1
  stream=$(nats stream info ENVOY_CI_COPIES --json | jq -c '.state | {messages, bytes, first_seq, last_seq, consumer_count}') || return 1
  if [ "$phase" = live ] && [ -s "$OUT/live-sent.jsonl" ]; then
    python3 - "$OUT/live-sent.jsonl" "$DATA/live.tsv" << 'PY'
import json, sys, uuid
kinds = ('workflow_job', 'check_run', 'workflow_run', 'check_suite', 'status')
with open(sys.argv[1]) as src, open(sys.argv[2], 'w') as dst:
    for line in src:
        if not line.endswith('\n'):
            break
        x = json.loads(line)
        if x['event'] in kinds and 200 <= x['status'] < 300:
            dst.write(str(uuid.UUID(x['guid'])) + '\t' + x['event'] + '\t' + x['time'] + '\n')
PY
    if [ -s "$DATA/live.tsv" ]; then
      live=$(pg_url_run "$DATABASE" psql -X -qAt -v ON_ERROR_STOP=1 << SQL
BEGIN ISOLATION LEVEL REPEATABLE READ;
CREATE TEMP TABLE live_sends (delivery text, kind text, sent_at timestamptz) ON COMMIT DROP;
\copy live_sends FROM '$DATA/live.tsv'
SELECT json_build_object('count', count(*), 'pending', count(*) FILTER (WHERE NOT done),
  'oldest_seconds', coalesce(extract(epoch FROM transaction_timestamp() - min(sent_at) FILTER (WHERE NOT done)), 0))
FROM (
  SELECT l.*, EXISTS (SELECT 1 FROM applied_deliveries a WHERE a.delivery_id = l.delivery
      AND a.effect = CASE l.kind WHEN 'workflow_job' THEN 'ci_workflow_job' WHEN 'check_run' THEN 'ci_check_run' END
      AND NOT EXISTS (SELECT 1 FROM ci_event_held h WHERE h.delivery_id = a.delivery_id AND h.effect = a.effect))
    OR EXISTS (SELECT 1 FROM ci_event_parked p WHERE p.delivery = l.delivery) AS done
  FROM live_sends l
) s;
COMMIT;
SQL
      ) || return 1
      live=$(printf '%s\n' "$live" | jq -sc 'map(select(type == "object")) | if length == 1 then .[0] else error("no live snapshot") end') || return 1
    fi
  fi
  jq -cn --arg time "$ts" --arg phase "$phase" --rawfile metrics "$DATA/metrics.txt" --argjson consumer "$consumer" --argjson stream "$stream" --argjson live "$live" \
    '{time: $time, phase: $phase, metrics: $metrics, consumer: $consumer, stream: $stream, live: $live}' >> "$OUT/samples.jsonl"
}
PHASE_FILE=$DATA/phase
printf '%s' setup > "$PHASE_FILE"
start_sampler() {
  (
    while :; do
      sample "$(cat "$PHASE_FILE")" || exit 1
      sleep 5
    done
  ) >> "$OUT/sampler.log" 2>&1 &
  SAMPLER=$!
  PIDS+=("$SAMPLER")
}
stop_sampler() {
  kill -0 "$SAMPLER" 2> /dev/null || unknown "the sampler stopped; see $OUT/sampler.log"
  kill "$SAMPLER"
  wait "$SAMPLER" || :
  forget_pid "$SAMPLER"
  SAMPLER=
}
phase() { printf '%s' "$1" > "$PHASE_FILE"; mark "$1" "$2"; }
run_phase() {
  local name=$1 rates=$2 sent=$3 first
  shift 3
  first=$(awk -v name="$name" '$1 == name { print $2 }' "$DATA/heads.tsv")
  (cd "$ENVOY" && "$DATA/bin/replay" replay -url "$LISTENER_URL/webhook/github" -secret-file "$DATA/secret" \
    -corpus "$DATA/corpus/background.jsonl" -rates "$rates" -phase "$name" -first-head "${first:-0}" -sent "$sent" "$@")
}
start_sampler
sample_memory() {
  local i mem
  while :; do
    for i in 0 1 2; do
      mem=$(curl -fsS --max-time 10 "http://127.0.0.1:$((18222 + i))/varz" | jq -e .mem) || mem=null
      printf '{"time":"%s","server":%s,"mem":%s}\n' "$(date -u +%FT%T.%NZ)" "$i" "$mem" >> "$OUT/nats-memory.jsonl"
    done
    sleep 60
  done
}
sample_memory 2> "$OUT/nats-memory.log" &
PIDS+=("$!")

python3 - "$RATES" "$DATA/minute-rates.json" << 'PY'
import json, math, sys
rates = json.load(open(sys.argv[1]))
p = next(p for p in rates['phases'] if p['name'] == '1x')
total = sum(c['rate'] for c in p['classes'])
shares = [60 * c['rate'] / total for c in p['classes']]
counts = [math.floor(x) for x in shares]
for i in sorted(range(len(shares)), key=lambda i: shares[i] - counts[i], reverse=True)[:60 - sum(counts)]:
    counts[i] += 1
if sum(counts) != 60 or any(n <= 0 for n in counts):
    raise SystemExit('the 1x phase does not apportion 60 deliveries to every class')
for c, n in zip(p['classes'], counts):
    c['rate'] = (n + 1e-6) / 60
p.update(name='minute', duration='1m')
json.dump({'concurrency': rates.get('concurrency', 512), 'heads_every': rates.get('heads_every', 0), 'phases': [p]}, open(sys.argv[2], 'w'))
PY
jq '{concurrency: 8, heads_every: (.heads_every // 0), phases: [[.phases[] | select(.name == "1x")][0] |
  {name: "control", duration: "1m", corpus_rate: 0, classes: [.classes[] | select(.event == "check_run") | .rate = 1]}]}' \
  "$RATES" > "$DATA/control-rates.json"

phase minute start
run_phase minute "$DATA/minute-rates.json" "$OUT/minute-sent.jsonl" > "$OUT/minute-replay.log" 2>&1 || failed "the one-minute replay fell short; see $OUT/minute-replay.log"
phase minute end
jq -se '[.[] | select(.class != "corpus")] | length == 60 and all(.[]; .status >= 200 and .status < 300)' "$OUT/minute-sent.jsonl" > /dev/null ||
  failed "the one-minute run did not send 60 CI deliveries answered 2xx"
phase control start
if run_phase control "$DATA/control-rates.json" "$OUT/control-sent.jsonl" -bad-signature-at 1 > "$OUT/control-replay.log" 2>&1; then
  failed "the control's replay, with one request signed wrongly, reported every answer 2xx"
fi
phase control end
jq -se 'length == 60 and ([.[] | select(.bad_signature)] | length == 1 and .[0].status == 401) and
  ([.[] | select(.status >= 200 and .status < 300)] | length == 59)' "$OUT/control-sent.jsonl" > /dev/null ||
  failed "the control did not get 401 for its one wrongly signed request and 2xx for its other 59"
BAD_GUID=$(jq -r 'select(.bad_signature) | .guid' "$OUT/control-sent.jsonl")
jq -c 'select(.bad_signature | not)' "$OUT/control-sent.jsonl" > "$OUT/control-good.jsonl"
cat "$OUT/minute-sent.jsonl" "$OUT/control-good.jsonl" > "$OUT/smoke-sent.jsonl"

verify_with() { "$DATA/bin/replay" verify -sent "$2" -copies "$OUT/copies.jsonl" -database "$1"; }
verify_once() { pg_url_run "$DATABASE" verify_with "$1" > "$2" 2>&1; }
heads_of() { awk -v names=" $* " 'index(names, " " $1 " ") { heads += $3 } END { print heads + 0 }' "$DATA/heads.tsv"; }
views_stand() {
  local least=$1 heads behind
  for _ in $(seq 1 24); do
    read -r heads behind < <(pg_url_run "$DATABASE" psql -X -qAt -F ' ' -v ON_ERROR_STOP=1 << 'SQL'
SELECT count(DISTINCT p.head_sha), count(*) FILTER (WHERE NOT EXISTS (SELECT FROM pull_request_event_window_checks v
  WHERE v.repo = w.repo AND v.number = p.number AND v.head_sha = p.head_sha AND ci_window_evidence_current(v.repo, v.head_sha, v.settlement)))
FROM merge_window_repositories w
JOIN pull_request_heads p ON p.repo = w.repo AND p.state = 'open'
JOIN ci_head_evidence e ON e.repo = lower(w.repo) AND e.head_sha = p.head_sha;
SQL
    ) || unknown "the merge window's views could not be read"
    printf '%s\t%s of %s heads with CI evidence\t%s views not current\n' "$(date -u +%FT%T.%NZ)" "$heads" "$least" "$behind" >> "$OUT/views.txt"
    [ "$heads" -ge "$least" ] && [ "$behind" = 0 ] && return 0
    sleep 5
  done
  return 1
}
verified=0
for _ in $(seq 1 24); do
  if verify_once "$OUT/smoke-sent.jsonl" "$OUT/minute-verify.log"; then verified=1; break; fi
  sleep 5
done
[ "$verified" = 1 ] || failed "verify of the one-minute run and the control's good deliveries failed; see $OUT/minute-verify.log"
if verify_once "$OUT/control-sent.jsonl" "$OUT/control-verify.log"; then failed "verify passed the control's 401"; fi
[ "$(grep -c '^MISMATCH ' "$OUT/control-verify.log")" = 1 ] &&
  grep -q "^MISMATCH delivery $BAD_GUID (check_run): answered status 401" "$OUT/control-verify.log" ||
  failed "the control's verify did not report the one 401 of $BAD_GUID alone; see $OUT/control-verify.log"
[ -n "$ANSWERS" ] || views_stand "$(heads_of minute control)" || failed "the merge window's views of the one-minute run's heads are not written; see $OUT/views.txt"

sent_files() {
  local phase
  for phase in minute control 1x 10x 1x-after offline live; do
    [ ! -s "$OUT/$phase-sent.jsonl" ] || printf '%s\n' "$OUT/$phase-sent.jsonl"
  done
}
load_is_right() {
  local files
  mapfile -t files < <(sent_files)
  "$DATA/bin/replay" heads -window "$DATA/repositories.txt" "${files[@]}" > "$OUT/heads-with-only-a-job.json" ||
    unknown "the load was wrong: a head of the merge window got only a job, or the heads could not be counted, so the ended waits do not say how many views were written; see $OUT/heads-with-only-a-job.json"
  cat "$OUT/heads-with-only-a-job.json"
}

if [ "$SMOKE" = 1 ]; then
  load_is_right
  curl -fsS --max-time 10 -o "$OUT/metrics-smoke.txt" "$DISPATCH_URL/metrics" || unknown "Dispatch's metrics could not be read"
  waits=$(awk '$1 == "envoy_dispatch_ci_intake_view_wait_seconds_count" { print $2 }' "$OUT/metrics-smoke.txt")
  printf '%s waits for a view counted for %s heads\n' "${waits:-no}" "$(heads_of minute control)" | tee -a "$OUT/views.txt"
  [ "${waits:-0}" -ge "$(heads_of minute control)" ] || failed "the intake counted ${waits:-no} waits for a view in the one-minute run; see $OUT/metrics-smoke.txt"
  trip_holds end
  stream_holds "$OUT/stream-end.json" || unknown "the stream's retention, copies, limit or keeper changed during the run; see $OUT/stream-end.json*"
  stop_sampler
  kill "$OBSERVER"
  wait "$OBSERVER" || :
  forget_pid "$OBSERVER"
  READ_AT_END=1
  printf 'PASS: 60 CI deliveries sent, answered 2xx, one copy each on the stream and each applied or parked once; the control'"'"'s one wrongly signed delivery was answered 401 and verify named it; evidence: %s\n' "$OUT"
  exit 0
fi

if [ -n "$ANSWERS" ]; then
  epoch=$(nats stream info ENVOY_CI_COPIES --json | python3 -c 'import calendar, json, re, sys, time
stamp = re.fullmatch(r"(.*?)(?:\.(\d+))?Z", json.load(sys.stdin)["created"])
print(calendar.timegm(time.strptime(stamp[1], "%Y-%m-%dT%H:%M:%S")) * 1000000 + int(((stamp[2] or "") + "000000")[:6]))') ||
    unknown "the copy stream names no creation time"
  pg_url_run "$DATABASE" psql -X -v epoch="$epoch" -v receipts="$RECEIPTS" -f "$HERE/fill.sql" > "$OUT/fill.log" 2>&1 ||
    unknown "the tables were not filled; see $OUT/fill.log"
  seconds=$((PASSES * 270))
  jq --arg quiet 5m --arg busy "${seconds}s" '{concurrency, heads_every, phases: [[.phases[] | select(.name == "1x")][0] |
    (.name = "quiet" | .duration = $quiet), (.name = "answers" | .duration = $busy)]}' "$RATES" > "$DATA/answers-rates.json"
  answers_with() {
    "$DATA/bin/replay" answers -nats "$NATS_URL" -database "$1" -receipts "$RECEIPTS" -answers "$ANSWERS" -passes "$PASSES" \
      -out "$OUT/passes.jsonl" -samples "$OUT/answer-samples.jsonl"
  }
  phase quiet start
  run_phase quiet "$DATA/answers-rates.json" "$OUT/quiet-sent.jsonl" > "$OUT/quiet-replay.log" 2>&1 || failed "the phase without answers fell short; see $OUT/quiet-replay.log"
  phase quiet end
  phase answers start
  run_phase answers "$DATA/answers-rates.json" "$OUT/answers-sent.jsonl" > "$OUT/answers-replay.log" 2>&1 &
  REPLAY=$!
  PIDS+=("$REPLAY")
  taken=1
  pg_url_run "$DATABASE" answers_with > "$OUT/answers.log" 2>&1 || taken=0
  wait "$REPLAY" || failed "the ordinary events beside the answers fell short; see $OUT/answers-replay.log"
  forget_pid "$REPLAY"
  phase answers end
  read_waits() {
    local name=$1
    jq -r 'select(.event | IN("workflow_job", "check_run", "workflow_run", "check_suite")) | select(.status >= 200 and .status < 300) | [.guid, .time] | @tsv' \
      "$OUT/$name-sent.jsonl" > "$DATA/$name-sent.tsv"
    pg_url_run "$DATABASE" psql -X -qAt -v ON_ERROR_STOP=1 > "$OUT/$name-waits.json" << SQL || unknown "the waits of phase $name were not read"
CREATE TEMP TABLE sends (delivery text, sent_at timestamptz);
\copy sends FROM '$DATA/$name-sent.tsv'
SELECT json_build_object('phase', '$name', 'events', count(*), 'not_applied', count(*) FILTER (WHERE a.applied_at IS NULL),
  'median_seconds', percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM a.applied_at - s.sent_at)),
  'p99_seconds', percentile_cont(0.99) WITHIN GROUP (ORDER BY extract(epoch FROM a.applied_at - s.sent_at)),
  'most_seconds', max(extract(epoch FROM a.applied_at - s.sent_at)))
FROM sends s LEFT JOIN applied_deliveries a ON a.delivery_id = s.delivery AND a.effect LIKE 'ci\_%';
SQL
  }
  settled_by=$((SECONDS + SETTLE_SECONDS))
  while :; do
    read_waits quiet
    read_waits answers
    waits=$(jq -sr --argjson longest "$LONGEST_WAIT_SECONDS" 'if any(.most_seconds == null) then error("no event") else
      [(map(.not_applied) | add), .[0].most_seconds, .[1].most_seconds, .[0].most_seconds > $longest, .[1].most_seconds > $longest] | @tsv end' "$OUT/quiet-waits.json" "$OUT/answers-waits.json") ||
      unknown "the ordinary events of a phase have no longest wait"
    IFS=$'\t' read -r left alone beside alone_late beside_late <<< "$waits"
    [ "$left" != 0 ] && [ "$SECONDS" -lt "$settled_by" ] || break
    sleep 5
  done
  cat "$OUT/passes.jsonl" "$OUT/quiet-waits.json" "$OUT/answers-waits.json"
  trip_holds end
  tail -n 1 "$OUT/answer-samples.jsonl"
  stop_sampler
  kill "$OBSERVER"
  wait "$OBSERVER" || :
  forget_pid "$OBSERVER"
  bad=0
  fell() { printf 'FAIL: %s\n' "$*" >&2; bad=1; }
  [ "$taken" = 1 ] || fell "a pass was not taken before the next was due; see $OUT/answers.log"
  [ "$left" = 0 ] || fell "$left ordinary events were not applied $SETTLE_SECONDS s after the last send; see $OUT/answers-waits.json"
  [ "$alone_late" = false ] || fell "without answers an ordinary event waited $alone s, over $LONGEST_WAIT_SECONDS s: the intake does not keep up by itself"
  [ "$beside_late" = false ] || fell "beside the answers an ordinary event waited $beside s, over $LONGEST_WAIT_SECONDS s; the longest wait without them was $alone s"
  [ "$bad" = 0 ] || exit 1
  printf 'PASS: Dispatch and the listener took each of %s passes of %s answers before the next was due, and no ordinary event waited over %s s; evidence: %s\n' "$PASSES" "$ANSWERS" "$LONGEST_WAIT_SECONDS" "$OUT"
  exit 0
fi

for name in 1x 10x 1x-after; do
  phase "$name" start
  if [ "$name" = 10x ]; then
    { sleep 60; measure_trip 10x; } &
    TRIP=$!
    PIDS+=("$TRIP")
  fi
  run_phase "$name" "$RATES" "$OUT/$name-sent.jsonl" > "$OUT/$name-replay.log" 2>&1 || failed "phase $name fell short; see $OUT/$name-replay.log"
  phase "$name" end
done
TRIP_HELD=1
wait "$TRIP" || TRIP_HELD=0
forget_pid "$TRIP"

stop_sampler
kill "$DPID"
wait "$DPID" || :
forget_pid "$DPID"
DPID=
jq '{concurrency, heads_every, phases: [[.phases[] | select(.name == "1x")][0] | .name = "offline" | .duration = "1h"]}' "$RATES" > "$DATA/offline-rates.json"
jq '{concurrency, heads_every, phases: [[.phases[] | select(.name == "1x")][0] | .name = "live" | .duration = "1h"]}' "$RATES" > "$DATA/live-rates.json"
printf '%s' stopped > "$PHASE_FILE"
mark offline start
run_phase offline "$DATA/offline-rates.json" "$OUT/offline-sent.jsonl" > "$OUT/offline-replay.log" 2>&1 || failed "the offline hour fell short; see $OUT/offline-replay.log"
mark offline end
python3 - "$OUT/offline-sent.jsonl" "$OUT/copies.jsonl" "$OUT/offline-backlog.json" << 'PY' || unknown "the observer did not see every offline CI copy"
import json, sys, time
kinds = ('workflow_job', 'check_run', 'workflow_run', 'check_suite', 'status')
sent = {}
for x in map(json.loads, open(sys.argv[1])):
    if x['event'] in kinds and 200 <= x['status'] < 300:
        sent[x['guid']] = x['event']
if not sent:
    raise SystemExit('no offline CI send')
for _ in range(120):
    found = {}
    with open(sys.argv[2]) as f:
        for line in f:
            if not line.endswith('\n'):
                break
            x = json.loads(line)
            if x.get('guid') in sent:
                found[x['guid']] = x['sequence']
    if len(found) == len(sent):
        by_kind = {}
        for kind in sent.values():
            by_kind[kind] = by_kind.get(kind, 0) + 1
        json.dump({'last_sequence': max(found.values()), 'messages': len(sent), 'by_kind': by_kind}, open(sys.argv[3], 'w'))
        break
    time.sleep(1)
else:
    raise SystemExit('%d of %d offline CI copies seen' % (len(found), len(sent)))
PY
printf '%s' live > "$PHASE_FILE"
mark live start
run_phase live "$DATA/live-rates.json" "$OUT/live-sent.jsonl" > "$OUT/live-replay.log" 2>&1 &
REPLAY=$!
PIDS+=("$REPLAY")
mark rebind start
start_dispatch
start_sampler
mark live-sampled start
wait "$REPLAY" || failed "the live hour fell short; see $OUT/live-replay.log"
forget_pid "$REPLAY"
mark live end

drained=0
for _ in $(seq 1 120); do
  kill -0 "$SAMPLER" 2> /dev/null || unknown "the sampler stopped; see $OUT/sampler.log"
  if nats consumer info ENVOY_CI_COPIES dispatch-ci --json > "$DATA/dispatch-ci-end.json" &&
    jq -e '.num_pending == 0 and .num_ack_pending == 0' "$DATA/dispatch-ci-end.json" > /dev/null; then
    drained=1
    break
  fi
  sleep 5
done
cp "$DATA/dispatch-ci-end.json" "$OUT/dispatch-ci-end.json"
READ_AT_END=1
load_is_right
make_report() {
  pg_url_run "$DATABASE" psql -X -qAt -F $'\t' -v ON_ERROR_STOP=1 -c "SELECT number, to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') FROM pull_request_event_window_checks" \
    > "$OUT/views-written.tsv" || unknown "the merge window's views could not be read"
  "$DATA/bin/replay" report -samples "$OUT/samples.jsonl" -phases "$OUT/phases.tsv" -backlog "$OUT/offline-backlog.json" \
    -stream-max-bytes "$STREAM_MAX_BYTES" -heads "$DATA/heads.tsv" -views "$OUT/views-written.tsv" \
    -ordinary-per-second "$(jq '[.phases[] | select(.name == "1x")][0].classes | map(.rate) | add | floor' "$RATES")" \
    -round-trips "$OUT/round-trips.jsonl" -out "$OUT/report.json"
}
if [ "$drained" = 0 ]; then
  stop_sampler
  make_report || :
  failed "dispatch-ci did not drain within 10 minutes of the last send"
fi
mark drained at
stop_sampler
kill "$OBSERVER"
wait "$OBSERVER" || :
forget_pid "$OBSERVER"
cat "$OUT/smoke-sent.jsonl" "$OUT/1x-sent.jsonl" "$OUT/10x-sent.jsonl" "$OUT/1x-after-sent.jsonl" "$OUT/offline-sent.jsonl" "$OUT/live-sent.jsonl" > "$OUT/sent.jsonl"
verify_once "$OUT/sent.jsonl" "$OUT/verify.log" || failed "verify of every delivery of the run failed; see $OUT/verify.log"
views_stand "$(heads_of minute control 1x 10x 1x-after offline live)" || failed "the merge window's views of the run's heads are not written; see $OUT/views.txt"
stream_holds "$OUT/stream-end.json" || unknown "the stream's retention, copies, limit or keeper changed during the run; see $OUT/stream-end.json*"

make_report
[ "$TRIP_HELD" = 1 ] || unknown "the relay did not add $ROUND_TRIP to a round trip in the 10x phase; see $OUT/round-trips.log"
trip_holds end
printf 'PASS: every delivery verified, the signature control, the 10x catch-up and the rebind; evidence: %s\n' "$OUT"
