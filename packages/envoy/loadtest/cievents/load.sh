#!/usr/bin/env bash
# The CI webhook rig of W2-E1 (README.md beside this file). Run it in a remote build Job:
#
#   load.sh [--smoke | --kv-writes] [--listener-bin PATH] [rates.json]
#
# It exits 0 when every check passed, 1 when a check failed, and 2 when it could not see what a
# check reads (UNKNOWN), or on a usage error.
set -euo pipefail

HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd -- "$HERE/../../../.." && pwd)
ENVOY=$ROOT/packages/envoy
SMOKE=0
KV=0
LISTENER_BIN=
RATES=$HERE/rates-e1-intake.json
while [ "$#" -gt 0 ]; do
  case $1 in
    --smoke) SMOKE=1 ;;
    --kv-writes) KV=1 ;;
    --listener-bin)
      [ "$#" -ge 2 ] || { echo "usage: load.sh [--smoke | --kv-writes] [--listener-bin PATH] [rates.json]" >&2; exit 2; }
      LISTENER_BIN=$2
      shift
      ;;
    -*) echo "usage: load.sh [--smoke | --kv-writes] [--listener-bin PATH] [rates.json]" >&2; exit 2 ;;
    *) RATES=$1 ;;
  esac
  shift
done
OUT=${OUT:-/work/out/ci-events}
DATA=${DATA:-/work/data/ci-events}
NATS_URL=nats://127.0.0.1:14222
NATS_URLS=nats://127.0.0.1:14222,nats://127.0.0.1:14223,nats://127.0.0.1:14224
LISTENER_URL=http://127.0.0.1:19020
DISPATCH_URL=http://127.0.0.1:19031
SECRET=ci-events-test-secret
PIDS=()
DPID=
LPID=
OBSERVER=
SAMPLER=

unknown() { printf 'UNKNOWN: %s\n' "$*" >&2; exit 2; }
failed() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
cleanup() {
  local p
  for p in "${PIDS[@]}"; do kill "$p" 2> /dev/null || :; done
  for p in "${PIDS[@]}"; do wait "$p" 2> /dev/null || :; done
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# The listener under test: a binary given, or one built from the Job's second tree.
LISTENER_ROOT=${RT_SECOND_ROOT:-}
if [ -z "$LISTENER_BIN" ] && [ -z "$LISTENER_ROOT" ]; then
  unknown "no listener under test: give --listener-bin PATH, or run the Job with --second-ref <commit> (RT_SECOND_ROOT)"
fi
: "${DISPATCH_TEST_DATABASE_URL:?the Job must name its PostgreSQL server in DISPATCH_TEST_DATABASE_URL}"
[ -f "$RATES" ] || unknown "rates file not found: $RATES"
# The replay reads the rates file from packages/envoy (run_phase), so a path given relative to
# where the script started is made absolute here.
RATES=$(cd -- "$(dirname -- "$RATES")" && pwd)/$(basename -- "$RATES")
for cmd in go curl jq psql python3 tar sha256sum; do command -v "$cmd" > /dev/null || unknown "missing $cmd"; done
case $DATA in *"'"* | *$'\n'*) unknown "DATA cannot hold a quote or a newline" ;; esac
mkdir -p "$OUT" "$DATA"
[ ! -e "$DATA/run-started" ] || unknown "$DATA was used by another run; set DATA to a new directory"
[ ! -e "$OUT/run-started" ] || unknown "$OUT was used by another run; set OUT to a new directory"
date -u +%FT%T.%NZ > "$DATA/run-started"
cp "$DATA/run-started" "$OUT/run-started"
mkdir -p "$DATA/bin" "$DATA/tools" "$DATA/home/.config" "$DATA/home/.cache" "$DATA/home/.local/share" "$DATA/web" "$DATA/tmp"
mark() { printf '%s\t%s\t%s\n' "$1" "$2" "$(date -u +%FT%T.%NZ)" >> "$OUT/phases.tsv"; }

# The full run sizes the stream as Step 3b gives (D20): 40 GiB on each server, in a 48 GiB file
# store each. The smoke run needs a fraction of that.
if [ "$SMOKE" = 1 ]; then
  STREAM_MAX_BYTES=1073741824
  FILE_STORE=2147483648
else
  STREAM_MAX_BYTES=42949672960
  FILE_STORE=51539607552
fi

# The tools, each held to its release's sha256 (.github/ci-tools.yaml's rows).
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

# The rig and Dispatch from this checkout; the listener and envoy-infra from the listener's tree.
(cd "$ENVOY" && go build -o "$DATA/bin/replay" ./loadtest/cmd/ci-webhook-replay && go build -o "$DATA/bin/corpus" ./loadtest/cmd/webhook-corpus &&
  go build -o "$DATA/bin/dispatch" ./cmd/dispatch)
git -C "$ROOT" rev-parse HEAD > "$OUT/dispatch-revision.txt"
if [ -n "$LISTENER_BIN" ]; then
  [ -f "$LISTENER_BIN" ] || unknown "--listener-bin $LISTENER_BIN is not a file"
  cp "$LISTENER_BIN" "$DATA/bin/listener"
  chmod +x "$DATA/bin/listener"
  (cd "$ENVOY/infra" && go build -o "$DATA/bin/infra" ./cmd/envoy-infra)
  echo "given: $LISTENER_BIN" > "$OUT/listener-revision.txt"
else
  (cd "$LISTENER_ROOT/packages/envoy" && go build -o "$DATA/bin/listener" ./cmd/listener)
  (cd "$LISTENER_ROOT/packages/envoy/infra" && go build -o "$DATA/bin/infra" ./cmd/envoy-infra)
  git -C "$LISTENER_ROOT" rev-parse HEAD > "$OUT/listener-revision.txt"
fi
go version -m "$DATA/bin/listener" > "$OUT/listener-build.txt" || unknown "go version -m cannot read the listener binary"
sha256sum "$DATA/bin/"* "$NATSD" "$NATSCLI" > "$OUT/binaries.sha256"

# The background: that hour's other GitHub deliveries, from the rates file's mix, less every kind
# dispatch-ci reads, which the classes send. Its merge_group and queue pull_request deliveries
# still give CI copies, which no verify line judges, as in production.
jq -e '.corpus.mix | objects' "$RATES" > "$DATA/mix.json" || unknown "the rates file has no .corpus.mix object"
SEED=$(jq -er '.corpus.seed' "$RATES") || unknown "the rates file has no .corpus.seed"
(cd "$ENVOY" && "$DATA/bin/corpus" -mix "$DATA/mix.json" -seed "$SEED" -out "$DATA/corpus") > "$OUT/corpus.log" 2>&1 || unknown "webhook-corpus failed; see $OUT/corpus.log"
jq -c 'select(.route == "github" and (.large != true) and (.event | IN("workflow_job", "workflow_run", "check_run", "check_suite", "status") | not))' \
  "$DATA/corpus/deliveries.jsonl" > "$DATA/corpus/background.jsonl"
[ -s "$DATA/corpus/background.jsonl" ] || unknown "the background corpus is empty"
printf '%s' "$SECRET" > "$DATA/secret"

# Three nats-server 2.15.4 in one cluster on loopback, with no authentication, each with a file
# store of its own.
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
    if curl -fsS "http://127.0.0.1:$((18222 + i))/healthz?js-enabled-only=true" > /dev/null 2>&1; then ready=1; break; fi
    sleep 1
  done
  [ "$ready" = 1 ] || unknown "nats-server $i did not become ready; see $OUT/nats-$i.log"
done
# A server answers its health check before the cluster can place three copies ("no suitable peers
# for placement"), so the create is tried again for up to a minute.
created=0
for _ in $(seq 1 12); do
  if "$DATA/bin/infra" buckets create --nats "$NATS_URL" --replicas 3 > "$OUT/buckets.log" 2>&1; then created=1; break; fi
  sleep 5
done
[ "$created" = 1 ] || unknown "envoy-infra buckets create failed; see $OUT/buckets.log"

# The listener creates ENVOY_NOTIFICATIONS itself. The listener-build contract (README.md): a build
# that holds P3 and the interest-retention keeper, started with ENVOY_NOTIFICATIONS_RETENTION=interest,
# switches the stream to interest retention once its keeper exists; a build without the keeper, or
# one that reads no such setting, leaves it on limits, and the run stops here. The listener's API
# key is drawn for the run, and Dispatch presents it.
LISTENER_KEY=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
AGENT_KEY=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
env -i PATH="$PATH" HOME="$DATA/home" PORT=19020 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=ci-events-rig NATS_URLS="$NATS_URLS" \
  ENVOY_API_TOKEN="$LISTENER_KEY" ENVOY_ALLOW_REMOTE_NATS=1 ENVOY_WEBHOOKS=github ENVOY_GITHUB_WEBHOOK_SECRET="$SECRET" \
  ENVOY_REVIEWER_APP_ID=1 ENVOY_NATS_REPLICAS=3 ENVOY_STREAM_MAX_BYTES="$STREAM_MAX_BYTES" ENVOY_GITHUB_CI_COPIES=on \
  ENVOY_NOTIFICATIONS_RETENTION=interest \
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

# stream_holds FILE: the stream read into FILE is on interest retention, three copies and the run's
# byte limit, and a keeper consumer of the stream's generation holds every subject but GitHub's CI
# copies. Its reads are written beside FILE.
stream_holds() {
  local file=$1 generation keeper
  nats stream info ENVOY_NOTIFICATIONS --json > "$file" 2> /dev/null || return 1
  jq -e --argjson bytes "$STREAM_MAX_BYTES" '.config.retention == "interest" and .config.num_replicas == 3 and .config.max_bytes == $bytes' "$file" > /dev/null || return 1
  generation=$(jq -r '.config.metadata["dispatch.stream-generation"] // empty' "$file")
  for keeper in "keep-to-max-age-g$generation" keep-to-max-age; do
    if nats consumer info ENVOY_NOTIFICATIONS "$keeper" --json > "$file.keeper" 2> /dev/null; then
      # No filter of the keeper may reach notifications.github.<owner>.<repo>.ci.<event>.<token>.
      jq -e '[.config.filter_subjects[]?, .config.filter_subject] | map(select(. != null and . != "")) as $f | ($f | length) > 0 and
        ($f | map(split(".")) | any(. == [">"] or (.[0] == "notifications" and (.[1] == ">" or (.[1] == "github" or .[1] == "*") and
          ((length <= 4 and .[-1] == ">") or (length > 4 and (.[4] == "ci" or .[4] == "*" or .[4] == ">")))))) | not)' \
        "$file.keeper" > /dev/null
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
[ "$retained" = 1 ] || unknown "ENVOY_NOTIFICATIONS is not on interest retention with a keeper that leaves out the CI copies, three copies and max_bytes $STREAM_MAX_BYTES (see $OUT/stream-start.json*): the listener build does not meet the contract in README.md"

# Dispatch on a database of its own on the Job's server: it creates dispatch-ci at its first bind.
DBNAME=ci_events_$$
DATABASE=$(python3 -c 'import sys, urllib.parse as u; p = u.urlsplit(sys.argv[1]); print(u.urlunsplit((p.scheme, p.netloc, "/" + sys.argv[2], p.query, p.fragment)))' \
  "$DISPATCH_TEST_DATABASE_URL" "$DBNAME")
psql "$DISPATCH_TEST_DATABASE_URL" -v ON_ERROR_STOP=1 -X -c "CREATE DATABASE $DBNAME" -c "SELECT version()" -c "SHOW max_connections" > "$OUT/database-create.txt"
start_dispatch() {
  env -i PATH="$PATH" HOME="$DATA/home" XDG_CONFIG_HOME="$DATA/home/.config" XDG_CACHE_HOME="$DATA/home/.cache" \
    XDG_DATA_HOME="$DATA/home/.local/share" TMPDIR="$DATA/tmp" DATABASE_URL="$DATABASE" DISPATCH_AGENT_TOKEN="$AGENT_KEY" \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=19031 DISPATCH_SERVER_URL="$DISPATCH_URL" DISPATCH_WEB_DIST="$DATA/web" \
    ENVOY_URL="$LISTENER_URL" ENVOY_TOKEN="$LISTENER_KEY" NATS_URLS="$NATS_URLS" \
    "$DATA/bin/dispatch" >> "$OUT/dispatch.log" 2>&1 &
  DPID=$!
  PIDS+=("$DPID")
  local ok=0
  for _ in $(seq 1 600); do
    if curl -fsS --max-time 5 "$DISPATCH_URL/healthz" > /dev/null 2>&1 &&
      nats consumer info ENVOY_NOTIFICATIONS dispatch-ci --json > "$DATA/dispatch-ci.json" 2> /dev/null; then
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

# The observer's durable holds each CI copy until it has written it, so the copies are counted
# though interest retention removes them once dispatch-ci and the observer have acknowledged them.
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

# sample PHASE appends one line to samples.jsonl: Dispatch's metrics, dispatch-ci's state, the
# stream's state and, in the live phase, the age of the oldest live CI send Dispatch has neither
# applied nor parked, read in one repeatable-read snapshot. A read that fails stops the sampler
# rather than writing a zero.
: > "$OUT/samples.jsonl"
sample() {
  local phase=$1 ts metrics consumer stream live=null kv=null
  ts=$(date -u +%FT%T.%NZ)
  metrics=$(curl -fsS --max-time 10 "$DISPATCH_URL/metrics") || return 1
  consumer=$(nats consumer info ENVOY_NOTIFICATIONS dispatch-ci --json) || return 1
  stream=$(nats stream info ENVOY_NOTIFICATIONS --json | jq -c '.state | {messages, bytes, first_seq, last_seq, consumer_count}') || return 1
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
      live=$(psql "$DATABASE" -X -qAt -v ON_ERROR_STOP=1 << SQL
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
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
  # The CI state bucket's stream: its last sequence counts every write of a record (--kv-writes).
  if [ "$KV" = 1 ]; then
    kv=$(nats stream info KV_envoy_ci_state --json | jq -c '.state | {messages, last_seq}') || return 1
  fi
  jq -cn --arg time "$ts" --arg phase "$phase" --arg metrics "$metrics" --argjson consumer "$consumer" --argjson stream "$stream" --argjson live "$live" --argjson kv "$kv" \
    '{time: $time, phase: $phase, metrics: $metrics, consumer: $consumer, stream: $stream, live: $live, kv: $kv}' >> "$OUT/samples.jsonl"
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
# run_phase NAME RATES SENT [replay flags]: one phase of RATES with the background beside it.
run_phase() {
  local name=$1 rates=$2 sent=$3
  shift 3
  (cd "$ENVOY" && "$DATA/bin/replay" replay -url "$LISTENER_URL/webhook/github" -secret-file "$DATA/secret" \
    -corpus "$DATA/corpus/background.jsonl" -rates "$rates" -phase "$name" -sent "$sent" "$@")
}
start_sampler

# The one-minute run: the 1x phase's CI kinds scaled to 60 deliveries in 60 seconds, apportioned by
# largest remainder, with the background beside them.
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
# The control: 60 check_run deliveries in a minute, the first signed wrongly.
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

# verify_once SENT LOG: verify of SENT against the copies so far and the record, into LOG.
verify_once() { "$DATA/bin/replay" verify -sent "$1" -copies "$OUT/copies.jsonl" -database "$DATABASE" > "$2" 2>&1; }
# The copies and rows of the minute's deliveries arrive within seconds; verify is read again until
# it passes or 2 minutes pass, and the last reading stands.
verified=0
for _ in $(seq 1 24); do
  if verify_once "$OUT/smoke-sent.jsonl" "$OUT/minute-verify.log"; then verified=1; break; fi
  sleep 5
done
[ "$verified" = 1 ] || failed "verify of the one-minute run and the control's good deliveries failed; see $OUT/minute-verify.log"
# The control's verify must fail on exactly one mismatch: the wrongly signed delivery, answered 401.
if verify_once "$OUT/control-sent.jsonl" "$OUT/control-verify.log"; then failed "verify passed the control's 401"; fi
[ "$(grep -c '^MISMATCH ' "$OUT/control-verify.log")" = 1 ] &&
  grep -q "^MISMATCH delivery $BAD_GUID (check_run): answered status 401" "$OUT/control-verify.log" ||
  failed "the control's verify did not report the one 401 of $BAD_GUID alone; see $OUT/control-verify.log"

if [ "$SMOKE" = 1 ]; then
  stream_holds "$OUT/stream-end.json" || unknown "the stream's retention, copies, limit or keeper changed during the run; see $OUT/stream-end.json*"
  stop_sampler
  kill "$OBSERVER"
  wait "$OBSERVER" || :
  forget_pid "$OBSERVER"
  printf 'PASS: 60 CI deliveries sent, answered 2xx, one copy each on the stream and each applied or parked once; the control'"'"'s one wrongly signed delivery was answered 401 and verify named it; evidence: %s\n' "$OUT"
  exit 0
fi

# The KV-write run (--kv-writes): the rates file's 1x and 10x phases at the durations it gives, the CI
# state bucket's writes sampled every 5 seconds beside the rest, then the report (README.md, "The
# KV-write run") and no rebind.
if [ "$KV" = 1 ]; then
  for name in 1x 10x; do
    phase "$name" start
    run_phase "$name" "$RATES" "$OUT/$name-sent.jsonl" > "$OUT/$name-replay.log" 2>&1 || failed "phase $name fell short; see $OUT/$name-replay.log"
    phase "$name" end
  done
  stop_sampler
  status=0
  python3 - "$OUT/samples.jsonl" "$OUT/phases.tsv" "$OUT" "$OUT/listener.log" "$OUT/kv-report.json" << 'PY' || status=$?
import datetime, json, re, sys

def unknown(why):
    print('UNKNOWN: ' + why, file=sys.stderr)
    sys.exit(2)

def stamp(s):
    return datetime.datetime.fromisoformat(s.rstrip('Z')[:26]).replace(tzinfo=datetime.timezone.utc).timestamp()

samples = [json.loads(l) for l in open(sys.argv[1])]
marks = {}
for line in open(sys.argv[2]):
    name, edge, at = line.rstrip('\n').split('\t')
    marks[(name, edge)] = stamp(at)

def quantile(xs, q):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(q * len(xs)))]

# The route's failed and refused writes: its failure lines (webhook.failureLine, "<action>
# <result>: <error>") and the store's give-way lines at a record's bound.
failure = re.compile(r'github [a-z ]+ (refused|failed|in process): ')
bound = re.compile(r'ci record refused a (commit status|note) past its bound')
failures = {'route_failure_lines': 0, 'bound_give_way_lines': 0}
for line in open(sys.argv[4], errors='replace'):
    if failure.search(line):
        failures['route_failure_lines'] += 1
    if bound.search(line):
        failures['bound_give_way_lines'] += 1

report = {'phases': {}, 'failures': failures, 'verdicts': {}}
for name in ('1x', '10x'):
    start, end = marks[(name, 'start')], marks[(name, 'end')]
    ss = [s for s in samples if s['phase'] == name and s.get('kv') and start <= stamp(s['time']) <= end]
    if len(ss) < 2:
        unknown('fewer than two KV samples in phase %s' % name)
    first, last = ss[0], ss[-1]
    seconds = stamp(last['time']) - stamp(first['time'])
    writes = last['kv']['last_seq'] - first['kv']['last_seq']
    sent = [json.loads(l) for l in open('%s/%s-sent.jsonl' % (sys.argv[3], name))]
    if not sent:
        unknown('phase %s sent nothing' % name)
    ms = [x['ms'] for x in sent]
    jobs = [x for x in sent if x['event'] == 'workflow_job']
    refused = [x for x in sent if not 200 <= x['status'] < 300]
    report['phases'][name] = {
        'kv_writes': writes, 'seconds': round(seconds, 1), 'kv_writes_per_second': round(writes / seconds, 2),
        'deliveries': len(sent), 'workflow_jobs': len(jobs),
        'answer_ms_p50': round(quantile(ms, 0.50), 1), 'answer_ms_p99': round(quantile(ms, 0.99), 1),
        'answers_not_2xx': len(refused),
        'answers_not_2xx_by_status': {str(k): sum(1 for x in refused if x['status'] == k) for k in sorted({x['status'] for x in refused})},
    }
p10 = report['phases']['10x']
report['verdicts']['no_refused_write'] = 'PASS' if failures['route_failure_lines'] == 0 and failures['bound_give_way_lines'] == 0 and all(p['answers_not_2xx'] == 0 for p in report['phases'].values()) else 'FAIL'
report['verdicts']['p99_under_2s_at_10x'] = 'PASS' if p10['answer_ms_p99'] < 2000 else 'FAIL'
with open(sys.argv[5], 'w') as f:
    json.dump(report, f, indent=2)
    f.write('\n')
print(json.dumps(report, indent=2))
sys.exit(0 if all(v == 'PASS' for v in report['verdicts'].values()) else 1)
PY
  [ "$status" = 2 ] && unknown "the KV-write report could not read what it needs; see above"
  [ "$status" = 0 ] || failed "the KV-write run failed a verdict; see $OUT/kv-report.json"
  printf 'PASS: no refused or failed write, and the route answered within 2 s at p99 at 10x; evidence: %s\n' "$OUT"
  exit 0
fi

# Step 3b's phases: 5 minutes at 1x, 30 at 10x, 10 at 1x.
for name in 1x 10x 1x-after; do
  phase "$name" start
  run_phase "$name" "$RATES" "$OUT/$name-sent.jsonl" > "$OUT/$name-replay.log" 2>&1 || failed "phase $name fell short; see $OUT/$name-replay.log"
  phase "$name" end
done

# The rebind: Dispatch stopped for an hour of 1x traffic, then started again under an hour more.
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
# The backlog's last sequence: the greatest sequence of the offline hour's CI copies, each of which
# the observer must have seen; one not seen leaves the bound unknown, not small.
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

# Dispatch drains what is left, then every delivery of the run is verified.
drained=0
for _ in $(seq 1 120); do
  kill -0 "$SAMPLER" 2> /dev/null || unknown "the sampler stopped; see $OUT/sampler.log"
  if nats consumer info ENVOY_NOTIFICATIONS dispatch-ci --json > "$DATA/dispatch-ci-end.json" &&
    jq -e '.num_pending == 0 and .num_ack_pending == 0' "$DATA/dispatch-ci-end.json" > /dev/null; then
    drained=1
    break
  fi
  sleep 5
done
cp "$DATA/dispatch-ci-end.json" "$OUT/dispatch-ci-end.json"
[ "$drained" = 1 ] || failed "dispatch-ci did not drain within 10 minutes of the last send"
mark drained at
stop_sampler
kill "$OBSERVER"
wait "$OBSERVER" || :
forget_pid "$OBSERVER"
cat "$OUT/smoke-sent.jsonl" "$OUT/1x-sent.jsonl" "$OUT/10x-sent.jsonl" "$OUT/1x-after-sent.jsonl" "$OUT/offline-sent.jsonl" "$OUT/live-sent.jsonl" > "$OUT/sent.jsonl"
verify_once "$OUT/sent.jsonl" "$OUT/verify.log" || failed "verify of every delivery of the run failed; see $OUT/verify.log"
stream_holds "$OUT/stream-end.json" || unknown "the stream's retention, copies, limit or keeper changed during the run; see $OUT/stream-end.json*"

# The report: each phase's apply and park rates and batch p99, the lag curve, the 10x catch-up and
# the rebind (README.md, "The report"). Histograms and counters are cumulative: a phase's figures
# are its last sample less its first. A missing sample or metric is UNKNOWN, never a zero.
python3 - "$OUT/samples.jsonl" "$OUT/phases.tsv" "$OUT/offline-backlog.json" "$STREAM_MAX_BYTES" "$OUT/report.json" << 'PY'
import datetime, json, math, re, sys

def stamp(s):
    return datetime.datetime.fromisoformat(re.sub(r'(\.\d{6})\d*', r'\1', s).replace('Z', '+00:00')).timestamp()

def unknown(why):
    print('UNKNOWN: ' + why)
    sys.exit(2)

samples = [json.loads(x) for x in open(sys.argv[1])]
if not samples:
    unknown('no sample')
for s in samples:
    s['epoch'] = stamp(s['time'])
samples.sort(key=lambda s: s['epoch'])
marks = {}
for line in open(sys.argv[2]):
    name, event, t = line.rstrip('\n').split('\t')
    marks[(name, event)] = stamp(t)
backlog = json.load(open(sys.argv[3]))
limit = int(sys.argv[4])

def metric(s, name, label=None):
    values = []
    for line in s['metrics'].splitlines():
        if line.startswith('#'):
            continue
        cols = line.split()
        if len(cols) >= 2 and cols[0].split('{', 1)[0] == name and (label is None or label in cols[0]):
            values.append(float(cols[1]))
    return sum(values) if values else None

def declared(s, name):
    return ('# TYPE ' + name + ' ') in s['metrics']

def counter(s, name):
    v = metric(s, name)
    if v is None and declared(s, name):
        return 0.0
    return v

def buckets(s):
    out = {}
    for line in s['metrics'].splitlines():
        if line.startswith('envoy_dispatch_ci_intake_apply_seconds_bucket{'):
            cols = line.split()
            bound = float(re.search(r'le="([^"]+)"', cols[0]).group(1))
            out[bound] = out.get(bound, 0) + float(cols[1])
    return out

def p99(a, b):
    left, right = buckets(a), buckets(b)
    if not right or math.inf not in right:
        return None
    counts = {k: right[k] - left.get(k, 0) for k in right}
    if any(v < 0 for v in counts.values()) or counts[math.inf] <= 0:
        return None
    rank, prev_bound, prev_count = 0.99 * counts[math.inf], 0.0, 0.0
    for bound in sorted(counts):
        if counts[bound] >= rank:
            if math.isinf(bound):
                return {'above_seconds': prev_bound}
            return {'seconds': prev_bound + (bound - prev_bound) * (rank - prev_count) / (counts[bound] - prev_count)}
        prev_bound, prev_count = bound, counts[bound]
    return None

report = {'phases': {}, 'lag_curve': [], 'verdicts': {}}
for name, start_mark in (('1x', ('1x', 'start')), ('10x', ('10x', 'start')), ('1x-after', ('1x-after', 'start')), ('live', ('live-sampled', 'start'))):
    start, end = marks[start_mark], marks[(name, 'end')]
    ss = [s for s in samples if start <= s['epoch'] <= end and s['phase'] == name]
    if len(ss) < 2 or ss[0]['epoch'] - start > 30 or end - ss[-1]['epoch'] > 30 or any(b['epoch'] - a['epoch'] > 30 for a, b in zip(ss, ss[1:])):
        unknown('the samples of phase %s leave a gap above 30 s' % name)
    a, b = ss[0], ss[-1]
    elapsed = b['epoch'] - a['epoch']
    figures = {'seconds': elapsed}
    for key, name_ in (('applied', 'envoy_dispatch_ci_intake_applied_total'), ('parked', 'envoy_dispatch_ci_intake_parked_total')):
        before, after = counter(a, name_), counter(b, name_)
        if before is None or after is None or after < before:
            unknown('%s is missing or went back in phase %s' % (name_, name))
        figures[key + '_per_second'] = (after - before) / elapsed
    figures['batch_p99'] = p99(a, b)
    if figures['batch_p99'] is None:
        unknown('the apply histogram is missing or empty in phase %s' % name)
    report['phases'][name] = figures
for s in samples:
    lag, age = metric(s, 'envoy_dispatch_ci_intake_lag_messages'), metric(s, 'envoy_dispatch_ci_intake_oldest_pending_seconds')
    if lag is None or age is None:
        unknown('a sample at %s holds no lag metric' % s['time'])
    report['lag_curve'].append({'time': s['time'], 'phase': s['phase'], 'lag_messages': lag, 'oldest_pending_seconds': age,
        'num_pending': s['consumer'].get('num_pending'), 'num_ack_pending': s['consumer'].get('num_ack_pending'),
        'stream_bytes': s['stream'].get('bytes'), 'live': s['live']})
report['stream_bytes_max'] = max(s['stream']['bytes'] for s in samples)
report['stream_fill_max'] = report['stream_bytes_max'] / limit

peak = marks[('10x', 'end')]
after_peak = [s for s in samples if peak <= s['epoch'] <= peak + 600]
caught = [s for s in after_peak if metric(s, 'envoy_dispatch_ci_intake_lag_messages') == 0]
report['peak_catchup_seconds'] = caught[0]['epoch'] - peak if caught else None
report['verdicts']['lag_zero_within_10m_of_10x'] = 'PASS' if caught else 'FAIL'

bind = marks[('rebind', 'start')]
live = [s for s in samples if s['phase'] == 'live' and s['epoch'] >= bind]
done = [s for s in live if s['consumer']['ack_floor']['stream_seq'] >= backlog['last_sequence']]
drain = done[0]['epoch'] - bind if done else None
until = done[0]['epoch'] if done else marks[('live', 'end')]
measured = [s for s in live if s['epoch'] <= until]
if any(s['live'] is None for s in measured[1:]):
    unknown('a live sample of the rebind holds no live snapshot')
ages = [s['live']['oldest_seconds'] for s in measured if s['live'] is not None]
if not ages:
    unknown('no live snapshot during the rebind')
report['rebind'] = {'backlog_messages': backlog['messages'], 'backlog_by_kind': backlog['by_kind'], 'backlog_last_sequence': backlog['last_sequence'],
    'drain_seconds': drain, 'sampled_max_live_lag_seconds': max(ages)}
report['verdicts']['rebind_drained_within_1h'] = 'PASS' if drain is not None and drain <= 3600 else 'FAIL'
report['verdicts']['rebind_live_lag_under_10m'] = 'PASS' if max(ages) < 600 else 'FAIL'
with open(sys.argv[5], 'w') as f:
    json.dump(report, f, indent=2)
    f.write('\n')
print(json.dumps({k: v for k, v in report.items() if k != 'lag_curve'}, indent=2))
sys.exit(0 if all(v == 'PASS' for v in report['verdicts'].values()) else 1)
PY
printf 'PASS: every delivery verified, the signature control, the 10x catch-up and the rebind; evidence: %s\n' "$OUT"
