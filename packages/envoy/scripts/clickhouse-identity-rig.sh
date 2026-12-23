#!/usr/bin/env bash
# packages/envoy/scripts/clickhouse-identity-rig.sh
#
# The driver of check c-broker-identity: whether the event store's reader, Redpanda Connect, reads
# ClickHouse's two durables through the identity the NATS auth service admits it by, in the hub's
# one account, across server restarts and a credential rotation, and reaches no other durable. It
# runs a throwaway hub beside a ClickHouse server the caller runs, and prints one line per fact,
# each PASS, FAIL or UNKNOWN, then a count.
#
# The check: three nats-servers in one cluster that keep every client in $G behind the auth
# callout, as the clustered hub does. The auth service is calloutd, the broker's own decision code
# (natscallout), admitting the CONNECT user clickhouse with a user JWT the -clickhouse-issuer key
# signed as its password. The notification stream is made as a test fixture makes it
# (testnatsstream.Provision), and ClickHouse's durable on it by the listener's own create
# (bus.Client.EnsureClickHouseDurable), with every declared filter, before the stream carries the
# lane of a refused message's end, which it gains afterwards. The reader is Redpanda Connect: two
# nats_jetstream inputs bound to the two durables (bind: true) as user clickhouse with the JWT, and
# one sql_insert output of stream, subject and body into events.bus, legion#10058's raw table, on
# the ClickHouse server. While a second identity publishes:
#   (1) each server restarts in turn, RIG_RESTART_ROUNDS times (1 when unset), with the signal
#       RIG_RESTART_SIGNAL names (TERM when unset; KILL for a crash); with RIG_REFUSE_RECONNECT=1
#       the auth service is stopped through each round, so every reconnect in it is refused. After
#       each round the reader must have stored every id published by then, so a reader a restart
#       stopped fails at that round;
#   (2) the credential rotates: the reader's configuration is written with a JWT of another user
#       key and its process restarted, as a rotation restarts its Deployment, after which the
#       servers report its connections under the new key;
#   then every message published before, during and after them is counted in the store, once the
#   durable's acknowledgement wait (60 s) has passed since the latest of the last id published, the
#   last restart or rotation and the last row of the run's ids stored, so a message whose
#   acknowledgement was lost has come back by then. The publisher must still be publishing when
#   it is stopped after the rotation, which a control (a publisher that ended by itself) shows the
#   check can see. As Verification v189 words it, each message is counted by its rows in
#   events.bus and its rows in rig.keyed, a table keyed by the owner's id as the typed views keep
#   it; the count passes when no message the reader reads is missing, none it does not read is
#   stored, and each read message is one row in the keyed table ("one row per owner's id: N of
#   N"). A second raw row in events.bus is reported as a number, and fails the count only with
#   RIG_COUNT_RAW=1. Two controls must each fail that count or stop the reads: the reader's durable
#   recreated with deliver policy new while messages are published, which leaves the messages
#   published before it unread, and a JWT left to expire, at whose expiry the servers close the
#   reader's connections and refuse its reconnects until a live JWT is written and the reader
#   restarted.
#   (3) as ClickHouse, with the reader stopped, a pull from the second identity's durable draws
#       nothing, and one from its own draws messages; the second identity's own pull of its durable
#       draws messages too. The negative control is the one Verification writes: calloutd answers
#       ClickHouse's identity with the second identity's grant (-clickhouse-grant), and the same pull
#       from the second identity's durable then draws its messages, so the assertion fails.
# Then it judges every subject the reader's connections published and subscribed, read from the
# servers' trace logs, against natsgrant.ClickHouse (clickhouserig subjects).
#
# The inbox inquiry, no step of the check, runs only with RIG_INBOX_INQUIRY=1: on one nats-server
# that keeps every user in $G by name and password, Redpanda Connect reads a durable as a user whose
# grant subscribes only its own inbox prefix, _INBOX_clickhouse.>, and reads nothing, since its
# client takes no inbox prefix; as a user that subscribes _INBOX.>, it reads every message; and a
# reply another identity publishes on _INBOX.<x> reaches a reader with that grant.
#
# Inputs, from the environment:
#   RIG_DIR                the work directory, which the ClickHouse server must read at the same
#                          path: the script writes its configuration to $RIG_DIR/clickhouse/config.d,
#                          which whoever starts the server links into its config.d, and touches
#                          $RIG_DIR/clickhouse/ready once it is written; it touches $RIG_DIR/done
#                          when it ends, however it ends.
#   RIG_NATS_SERVER        nats-server: the one packages/envoy links (GOWORK=off go -C packages/envoy
#                          build -o <out> github.com/nats-io/nats-server/v2), never a box's own,
#                          which may be the stock release
#   RIG_CALLOUTD           calloutd (internal/testnats/cmd/calloutd)
#   RIG_CLICKHOUSERIG      clickhouserig (internal/testnats/cmd/clickhouserig)
#   RIG_REDPANDA_CONNECT   redpanda-connect, the reader
#   RIG_CLICKHOUSE_URL     the ClickHouse server's HTTP interface (default http://127.0.0.1:8123);
#                          the reader writes to its native port, 127.0.0.1:9000
#   RIG_RESTART_ROUNDS, RIG_RESTART_SIGNAL, RIG_REFUSE_RECONNECT, RIG_COUNT_RAW  as above
#   RIG_INBOX_INQUIRY      1 runs the inbox inquiry; unset skips it
#   RIG_SECONDS            the seconds each read waits for its rows (default 60)
#
#   clickhouse-identity-rig.sh                     runs the check, and the inquiry when asked
#   clickhouse-identity-rig.sh judge <published> <stored>
#                                                  judges a store's ids against a publisher's file
#
# Exit 0 when every line is PASS, 1 when one is FAIL or UNKNOWN, 2 when the rig never came up.
set -euo pipefail

# judge compares the ids clickhouserig publish wrote to $1 (id, subject, read, stream, sequence,
# time, tab separated) with the ids a store holds, in $2 (id, its rows in events.bus and its rows
# in the table keyed by the owner's id, rig.keyed, tab separated), and prints one line: how many of
# the messages the reader reads (read true) the store holds, how many it lacks, how many messages
# it does not read it holds, how many it holds as a second raw row, and how many of the read
# messages are one row under their owner's id in the keyed table. It passes, as Verification v189
# words it, when none is missing, none unread is stored, and each read message is one row in the
# keyed table; a second raw row is reported as a number and fails it only with RIG_COUNT_RAW=1. A
# file with no published message is UNKNOWN: nothing was enumerated.
judge() {
  local published="$1" stored="$2"
  awk -F'\t' -v raw="${RIG_COUNT_RAW:-0}" '
    FILENAME == ARGV[1] { rows[$1] = $2; keyed[$1] = $3 + 0; next }
    $3 == "true" { want++; if (!($1 in rows)) missing++; else { held++; if (rows[$1] > 1) dup++; if (keyed[$1] == 1) one++ } }
    $3 == "false" { if ($1 in rows) stray++ }
    END {
      if (want == 0) { print "UNKNOWN published no message the reader reads"; exit }
      verdict = (missing + stray == 0 && one == want && (raw != 1 || dup == 0)) ? "PASS" : "FAIL"
      printf "%s stored %d of %d, missing %d, unread stored %d, stored more than once %d%s; one row per owner'"'"'s id: %d of %d\n", verdict, held + 0, want, missing + 0, stray + 0, dup + 0, (raw == 1 ? " [raw]" : ""), one + 0, want
    }' "$stored" "$published"
}

if [ "${1:-}" = judge ]; then
  if [ "$#" -ne 3 ]; then
    echo "usage: clickhouse-identity-rig.sh judge <published> <stored>" >&2
    exit 2
  fi
  judge "$2" "$3"
  exit 0
fi
if [ "$#" -ne 0 ]; then
  echo "usage: clickhouse-identity-rig.sh, or clickhouse-identity-rig.sh judge <published> <stored>" >&2
  exit 2
fi

: "${RIG_DIR:?RIG_DIR names the work directory the ClickHouse server reads too}"
NATS_SERVER="${RIG_NATS_SERVER:?RIG_NATS_SERVER names nats-server, the one packages/envoy links}"
CALLOUTD="${RIG_CALLOUTD:?RIG_CALLOUTD names calloutd}"
RIG="${RIG_CLICKHOUSERIG:?RIG_CLICKHOUSERIG names clickhouserig}"
RP="${RIG_REDPANDA_CONNECT:?RIG_REDPANDA_CONNECT names redpanda-connect, the reader}"
CH_URL="${RIG_CLICKHOUSE_URL:-http://127.0.0.1:8123}"
WAIT="${RIG_SECONDS:-60}"
# ACK_WAIT is ClickHouse's durable's acknowledgement wait (bus.ClickHouseDurableConfig), in seconds,
# and ACK_MARGIN what a count waits past it.
ACK_WAIT=60 ACK_MARGIN=5
KEYS="$RIG_DIR/keys" NATS_DIR="$RIG_DIR/nats" JWT="$RIG_DIR/creds/clickhouse.jwt" RP_DIR="$RIG_DIR/rp"
URLS="nats://127.0.0.1:4222,nats://127.0.0.1:4223,nats://127.0.0.1:4224"
GLOBAL_URL="nats://127.0.0.1:4300"
mkdir -p "$KEYS" "$NATS_DIR" "$RIG_DIR/creds" "$RIG_DIR/clickhouse/config.d" "$RIG_DIR/clickhouse/log" "$RIG_DIR/out" "$RP_DIR"
chmod 0755 "$RIG_DIR" "$RIG_DIR/creds" "$RIG_DIR/clickhouse" "$RIG_DIR/clickhouse/config.d"
chmod 0777 "$RIG_DIR/clickhouse/log"

declare -A PIDS=()
passed=0 failed=0
# LAST_DISRUPTION is when the last restart, rotation or recreate ended, in seconds since the epoch,
# which a count waits an acknowledgement wait past (settle).
LAST_DISRUPTION=0
# stop_all ends every process the rig started and touches $RIG_DIR/done, which tells whoever runs
# the ClickHouse server that the rig has finished, whatever ended it.
stop_all() {
  local rc=$?
  for name in "${!PIDS[@]}"; do
    kill "${PIDS[$name]}" 2>/dev/null || true
  done
  wait 2>/dev/null || true
  touch "$RIG_DIR/done"
  exit "$rc"
}
trap stop_all EXIT

# line prints a fact and counts it: PASS counts as passed, FAIL and UNKNOWN as failed.
line() {
  echo "$*"
  case "$1" in
    PASS) passed=$((passed + 1)) ;;
    *) failed=$((failed + 1)) ;;
  esac
}

# ch runs one statement on ClickHouse and prints its answer.
ch() {
  curl -sS --fail-with-body "$CH_URL/" --data-binary "$1"
}

# start_nats starts nats-server on configuration $2 under the name $1.
start_nats() {
  "$NATS_SERVER" -c "$2" >>"$NATS_DIR/$1.stdout" 2>&1 &
  PIDS[$1]=$!
}

# await_healthz waits up to 60 s for the monitoring port $1 to answer healthy, JetStream included.
await_healthz() {
  local tries=0
  until curl -sf "http://127.0.0.1:$1/healthz" >/dev/null; do
    tries=$((tries + 1))
    if [ "$tries" -ge 120 ]; then
      return 1
    fi
    sleep 0.5
  done
}

# await_rows waits up to $WAIT seconds for the query $1 to answer at least $2, and prints its last
# answer.
await_rows() {
  local got=0 tries=0
  while :; do
    got="$(ch "$1" 2>/dev/null || echo 0)"
    if [ "${got:-0}" -ge "$2" ] || [ "$tries" -ge "$((WAIT * 2))" ]; then
      echo "${got:-0}"
      return
    fi
    tries=$((tries + 1))
    sleep 0.5
  done
}

# read_count is how many lines of the publisher's file $1 name a subject the reader reads.
read_count() {
  awk -F'\t' '$3 == "true"' "$1" | wc -l | tr -d ' '
}

# --- The keys, ClickHouse's first JWT, and ClickHouse's configuration, then the server. ---
"$RIG" keys -dir "$KEYS"
# shellcheck disable=SC1091
source "$KEYS/keys.env"
# mint issues ClickHouse's JWT for the user key named $2, expiring $1 from now, into $JWT.
mint() { "$RIG" jwt -issuer "$KEYS/clickhouse-issuer.seed" -user "$KEYS/$2.seed" -life "$1" -out "$JWT"; }
# ClickHouse's configuration names its log alone: here ClickHouse is the store, and reads no NATS.
cat >"$RIG_DIR/clickhouse/config.d/rig.xml" <<EOF
<clickhouse>
  <logger>
    <level>debug</level>
    <log>$RIG_DIR/clickhouse/log/clickhouse-server.log</log>
    <errorlog>$RIG_DIR/clickhouse/log/clickhouse-server.err.log</errorlog>
  </logger>
</clickhouse>
EOF
touch "$RIG_DIR/clickhouse/ready"
tries=0
until curl -sf "$CH_URL/ping" >/dev/null; do
  tries=$((tries + 1))
  if [ "$tries" -ge 600 ]; then
    echo "clickhouse-identity-rig: ClickHouse at $CH_URL never answered /ping" >&2
    exit 2
  fi
  sleep 0.5
done
echo "clickhouse: $(ch 'SELECT version()')"
echo "nats-server: $("$NATS_SERVER" --version)"
echo "redpanda-connect: $("$RP" --version 2>&1 | head -n 1)"
# events.bus as legion#10058's schema makes it, on one server (MergeTree for its ReplicatedMergeTree),
# with written_at the insert time, since the reader sends stream, subject and body; rig.bus is a view
# that names each message's id, which the counts read; rig.keyed is a table keyed by the owner's id
# (ReplacingMergeTree ordered by id, read with FINAL), fed from events.bus as each insert lands, as
# the typed views keep one row per owner's id: Verification v189 counts each message's rows there.
ch 'CREATE DATABASE IF NOT EXISTS events' >/dev/null
ch "CREATE TABLE events.bus (stream LowCardinality(String), subject String, written_at DateTime64(3, 'UTC') DEFAULT now64(3, 'UTC'), body String)
    ENGINE = MergeTree PARTITION BY toYYYYMM(written_at) ORDER BY (stream, subject, written_at)
    SETTINGS fsync_after_insert = 1, fsync_part_directory = 1" >/dev/null
ch 'CREATE DATABASE IF NOT EXISTS rig' >/dev/null
ch "CREATE VIEW rig.bus AS SELECT stream, subject, JSONExtractString(body, 'id') AS id, body, written_at FROM events.bus" >/dev/null
ch "CREATE TABLE rig.keyed (id String, stream LowCardinality(String), subject String, written_at DateTime64(3, 'UTC'))
    ENGINE = ReplacingMergeTree(written_at) ORDER BY id" >/dev/null
ch "CREATE MATERIALIZED VIEW rig.keyed_feed TO rig.keyed AS SELECT JSONExtractString(body, 'id') AS id, stream, subject, written_at FROM events.bus" >/dev/null

# --- The reader: Redpanda Connect. ---

# rp_input prints one nats_jetstream input of the reader's configuration: label $1, stream $2,
# durable $3, bound to the existing durable on the servers $4 as user clickhouse with the JWT $JWT
# holds, or as the user and password $5 and $6 when given.
rp_input() {
  local user="${5:-clickhouse}" password="${6:-$(cat "$JWT")}"
  cat <<EOF
      - label: $1
        nats_jetstream:
          urls: [ $4 ]
          max_reconnects: -1
          stream: $2
          durable: $3
          bind: true
          auth:
            user: "$user"
            password: "$password"
        processors:
          - mapping: 'meta rig_stream = "$2"'
EOF
}

# rp_output prints the reader's output: each message's stream, subject and body into events.bus
# through ClickHouse's native port, as e2-schema's configuration writes it.
rp_output() {
  cat <<EOF
output:
  sql_insert:
    driver: clickhouse
    dsn: "clickhouse://default@127.0.0.1:9000/events"
    table: events.bus
    columns: [ stream, subject, body ]
    args_mapping: 'root = [ @rig_stream, @nats_subject, content().string() ]'
    max_in_flight: 4
    batching:
      count: 200
      period: 100ms
logger:
  level: INFO
  format: logfmt
  add_timestamp: true
http:
  enabled: true
  address: 127.0.0.1:4195
shutdown_timeout: 30s
EOF
}

# write_reader_config writes Redpanda Connect's configuration with the JWT $JWT holds: both
# durables of the cluster into events.bus, as the reader's Deployment runs it.
write_reader_config() {
  local servers='"nats://127.0.0.1:4222", "nats://127.0.0.1:4223", "nats://127.0.0.1:4224"'
  {
    printf 'input:\n  broker:\n    inputs:\n'
    rp_input rp_clickhouse_notifications ENVOY_NOTIFICATIONS clickhouse-notifications "$servers"
    rp_input rp_clickhouse_ci ENVOY_CI_EVENTS clickhouse-ci "$servers"
    rp_output
  } >"$RP_DIR/reader.yaml.new"
  mv "$RP_DIR/reader.yaml.new" "$RP_DIR/reader.yaml"
}

reader_runs=0
# start_reader starts Redpanda Connect on the configuration $1 names ($RP_DIR/reader.yaml when
# unset), logging to $RP_DIR/reader-<n>.log, and waits up to 60 s for its /ready; a reader that is
# not ready by then is left running and noted, since a step may start it on purpose with a
# credential about to expire.
start_reader() {
  local tries=0
  reader_runs=$((reader_runs + 1))
  "$RP" run "${1:-$RP_DIR/reader.yaml}" >"$RP_DIR/reader-$reader_runs.log" 2>&1 &
  PIDS[reader]=$!
  until curl -sf "http://127.0.0.1:4195/ready" >/dev/null; do
    tries=$((tries + 1))
    if [ "$tries" -ge 120 ]; then
      echo "  the reader (run $reader_runs) was not ready 60 s after its start"
      return 0
    fi
    sleep 0.5
  done
  echo "  started the reader (run $reader_runs) at $(date -u +%H:%M:%S)"
}

# stop_reader stops Redpanda Connect with SIGTERM, which ends its inputs and waits for what is in
# flight to be written and acknowledged, and waits for it.
stop_reader() {
  kill -TERM "${PIDS[reader]}" 2>/dev/null || true
  wait "${PIDS[reader]}" 2>/dev/null || true
  unset 'PIDS[reader]'
}

# restart_reader is the rotation's step: the reader's configuration written with the JWT $JWT
# holds now, and the process restarted, as a rotation restarts the reader's Deployment, so each
# input connects again with it.
restart_reader() {
  write_reader_config
  stop_reader
  start_reader
  LAST_DISRUPTION=$(date +%s)
  echo "  restarted the reader with the JWT now in its configuration at $(date -u +%H:%M:%S)"
}

# --- The inbox inquiry: no step of the check, run with RIG_INBOX_INQUIRY=1. ---

password() { sed -n "s/^$1=//p" "$KEYS/passwords"; }

# rp_inquiry_run runs Redpanda Connect on the global server's durable rp-reader as the user $1 for
# 25 s, writing each message to a file, and prints how many distinct messages it wrote.
rp_inquiry_run() {
  {
    printf 'input:\n  broker:\n    inputs:\n'
    rp_input "rp_inquiry_$1" ENVOY_NOTIFICATIONS rp-reader "\"$GLOBAL_URL\"" "$1" "$(password "$1")"
    cat <<EOF
output:
  file:
    path: "$RIG_DIR/out/rp-$1.out"
    codec: lines
logger: { level: INFO, format: logfmt }
http: { enabled: false }
EOF
  } >"$RIG_DIR/out/rp-$1.yaml"
  timeout 25 "$RP" run "$RIG_DIR/out/rp-$1.yaml" >"$RIG_DIR/out/rp-$1.log" 2>&1 || true
  if [ -f "$RIG_DIR/out/rp-$1.out" ]; then sort -u "$RIG_DIR/out/rp-$1.out" | wc -l | tr -d ' '; else echo 0; fi
}

inbox_inquiry() {
  printf 'rigadmin=%s\nchprefix=%s\nchinbox=%s\nother=%s\n' "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" \
    "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" \
    "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" >"$KEYS/passwords"
  "$RIG" config -global -dir "$NATS_DIR" -passwords "$KEYS/passwords" -client-port 4300 -monitor-port 8300
  start_nats global "$NATS_DIR/global.conf"
  await_healthz 8300 || { echo "clickhouse-identity-rig: the global server never came up" >&2; exit 2; }
  "$RIG" setup -global -replicas 1 -urls "$GLOBAL_URL" -user rigadmin -password "$(password rigadmin)"
  "$RIG" publish -global -urls "$GLOBAL_URL" -user rigadmin -password "$(password rigadmin)" -run g -for 10s -every 20ms -out "$RIG_DIR/out/global.tsv"
  local dispatch_count got leak
  dispatch_count="$(awk -F'\t' '$2 ~ /^notifications\.dispatch\./' "$RIG_DIR/out/global.tsv" | wc -l | tr -d ' ')"
  echo "inquiry: published $(wc -l <"$RIG_DIR/out/global.tsv" | tr -d ' ') messages, $dispatch_count on rp-reader's subject"
  got="$(rp_inquiry_run chprefix)"
  if [ "$got" -eq 0 ] && grep -q 'Permissions Violation for Subscription to "_INBOX\.' "$NATS_DIR/global.log"; then
    line PASS "I1 Redpanda Connect in \$G with a grant confined to _INBOX_clickhouse.>: read $got messages (its client takes no inbox prefix)"
  else
    line FAIL "I1 Redpanda Connect in \$G with a grant confined to _INBOX_clickhouse.>: read $got messages"
  fi
  grep -m3 -i 'permission' "$RIG_DIR/out/rp-chprefix.log" | sed 's/^/  log: /' || true
  got="$(rp_inquiry_run chinbox)"
  if [ "$got" -eq "$dispatch_count" ]; then
    line PASS "I1 control: with a grant of _INBOX.> it read $got of $dispatch_count messages"
  else
    line FAIL "I1 control: with a grant of _INBOX.> it read $got of $dispatch_count messages"
  fi
  leak="$("$RIG" nonce -urls "$GLOBAL_URL" -user chinbox -password "$(password chinbox)" \
    -peer-user rigadmin -peer-password "$(password rigadmin)" -foreign-user other -foreign-password "$(password other)")"
  echo "  $leak"
  if [[ "$leak" == *"foreign nonce received 1"* ]]; then
    line PASS "I2 in \$G, the reply another identity published on the reader's _INBOX. subject reached it: the shared account gives the reader no inbox of its own"
  else
    line FAIL "I2 in \$G, a reply another identity published on _INBOX. did not reach the reader: $leak"
  fi
  kill "${PIDS[global]}" && wait "${PIDS[global]}" 2>/dev/null || true
  unset 'PIDS[global]'
}

if [ "${RIG_INBOX_INQUIRY:-}" = 1 ]; then
  inbox_inquiry
else
  echo "the inbox inquiry (no step of the check) is skipped: set RIG_INBOX_INQUIRY=1 to run it"
fi

# --- The check: the identity, in the hub's one account, behind the broker's decision code. ---
"$RIG" config -dir "$NATS_DIR" -keys "$KEYS"
for n in 1 2 3; do start_nats "n$n" "$NATS_DIR/n$n.conf"; done
for port in 8222 8223 8224; do
  await_healthz "$port" || { echo "clickhouse-identity-rig: the cluster member on monitoring port $port never came up" >&2; exit 2; }
done
# start_calloutd starts the auth service, logging to $NATS_DIR/$1.log, with the arguments after $1
# added, and waits for its ready line.
start_calloutd() {
  local log="$NATS_DIR/$1.log" tries=0
  shift
  "$CALLOUTD" -keys "$KEYS" -nats "$URLS" -clickhouse-issuer "$CLICKHOUSE_ISSUER_PUBLIC" "$@" >"$log" 2>&1 &
  PIDS[calloutd]=$!
  until grep -q 'calloutd: ready' "$log" 2>/dev/null; do
    tries=$((tries + 1))
    if [ "$tries" -ge 120 ]; then
      echo "clickhouse-identity-rig: calloutd never reached the cluster" >&2
      cat "$log" >&2
      exit 2
    fi
    sleep 0.5
  done
}

# stop_calloutd stops the auth service and waits for it.
stop_calloutd() {
  kill "${PIDS[calloutd]}" 2>/dev/null || true
  wait "${PIDS[calloutd]}" 2>/dev/null || true
  unset 'PIDS[calloutd]'
}

start_calloutd calloutd
# The stream's create can come before the cluster's JetStream reports all three peers ("no suitable
# peers for placement"), and then nothing was made, so only that refusal is tried again.
for try in $(seq 1 20); do
  if setup_out="$("$RIG" setup -urls "$URLS" -seed "$KEYS/admin.seed" 2>&1)"; then
    echo "$setup_out"
    break
  fi
  if [[ "$setup_out" != *"no suitable peers for placement"* ]] || [ "$try" -eq 20 ]; then
    echo "$setup_out" >&2
    exit 2
  fi
  echo "  setup try $try: the cluster's JetStream had no placement for three copies yet; trying again"
  sleep 3
done

mint 720h clickhouse-user
write_reader_config
start_reader
echo "reader: Redpanda Connect, nats_jetstream bound to clickhouse-notifications and clickhouse-ci as user clickhouse, sql_insert into events.bus"

# store_ids writes to $2 each id with prefix $1 that rig.bus holds, its rows there, and its rows in
# the table keyed by the owner's id, rig.keyed, read with FINAL as the typed views read it.
store_ids() {
  ch "SELECT b.id, b.n, k.n FROM (SELECT id, count() AS n FROM rig.bus WHERE startsWith(id, '$1') GROUP BY id) AS b
      LEFT JOIN (SELECT id, count() AS n FROM rig.keyed FINAL WHERE startsWith(id, '$1') GROUP BY id) AS k ON b.id = k.id
      FORMAT TSV" >"$2"
}

# settle waits until rig.bus holds every message of the publisher's file $1 that the reader reads,
# or $WAIT seconds, then until the durable's acknowledgement wait and a margin have passed since
# the latest of the last id published, the last restart, rotation or recreate
# (LAST_DISRUPTION), and the newest row of the run's ids in the store (written_at), so a message
# whose acknowledgement was lost has been delivered again by the count, and the wait runs from
# the last message's arrival in the store, as Verification words it; it prints the judge's line
# for them, naming that wait.
settle() {
  local want last stored waited
  want="$(read_count "$1")"
  await_rows "SELECT uniqExact(id) FROM rig.bus WHERE startsWith(id, '$2')" "$want" >/dev/null
  last="$(date -d "$(tail -n 1 "$1" | cut -f 6)" +%s)"
  if [ "$LAST_DISRUPTION" -gt "$last" ]; then last=$LAST_DISRUPTION; fi
  stored="$(ch "SELECT toUnixTimestamp(max(written_at)) FROM rig.bus WHERE startsWith(id, '$2')" 2>/dev/null || echo 0)"
  if [ "${stored:-0}" -gt "$last" ]; then last=$stored; fi
  waited=$(($(date +%s) - last))
  if [ "$waited" -lt $((ACK_WAIT + ACK_MARGIN)) ]; then
    sleep $((ACK_WAIT + ACK_MARGIN - waited))
  fi
  waited=$(($(date +%s) - last))
  store_ids "$2" "$RIG_DIR/out/stored-$2.tsv"
  echo "$(judge "$1" "$RIG_DIR/out/stored-$2.tsv"), counted ${waited} s after the latest of the last id, the last disruption and the last row stored (acknowledgement wait ${ACK_WAIT} s)"
}

# reader_users prints, once each, the user each member reports a connection of the reader
# authorized as, clickhouse/<user key>.
reader_users() {
  for port in 8222 8223 8224; do
    curl -sf "http://127.0.0.1:$port/connz?auth=1&limit=1024" | grep -o '"authorized_user": *"clickhouse/[A-Z0-9]*"' | sed 's/.*"clickhouse\//clickhouse\//; s/"$//' || true
  done | sort -u | tr '\n' ' '
}

# restart_member restarts the member whose monitoring port is $1, and waits for it. It stops the
# member with the signal RIG_RESTART_SIGNAL names (TERM when unset, a graceful shutdown that answers
# each waiting pull request); KILL ends it with no answer to any of them, as a crash or a lost node.
restart_member() {
  local n=$(($1 - 8221))
  kill -"${RIG_RESTART_SIGNAL:-TERM}" "${PIDS[n$n]}" 2>/dev/null || true
  wait "${PIDS[n$n]}" 2>/dev/null || true
  sleep 3
  start_nats "n$n" "$NATS_DIR/n$n.conf"
  await_healthz "$1" || echo "  member n$n is not healthy after its restart"
  LAST_DISRUPTION=$(date +%s)
  echo "  restarted n$n at $(date -u +%H:%M:%S)"
}

# A first read, before anything restarts: both streams, the lane the stream gained after the
# durable was made among them.
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c0- -for 5s -every 20ms -out "$RIG_DIR/out/c0.tsv"
verdict="$(settle "$RIG_DIR/out/c0.tsv" c0-)"
line "${verdict%% *}" "C0 the reader, admitted as clickhouse with its JWT, read both streams through its durables, the lane added after the durable included: ${verdict#* }"
if [ "${verdict%% *}" != PASS ]; then
  tail -n 20 "$RP_DIR/reader-$reader_runs.log" | sed 's/^/  reader: /' || true
  tail -n 10 "$NATS_DIR/calloutd.log" | sed 's/^/  calloutd: /'
fi
before="$(reader_users)"
echo "  the reader's connections are authorized as: $before"

# stop_publisher stops the background publisher and returns 0 when it was still publishing, or
# prints how it ended and returns 1 when it had already exited: a publisher that ended early, a
# refused connection or a crash, stopped publishing, and a count over its file then judges fewer
# messages than the run meant to send across the restarts and the rotation.
stop_publisher() {
  local pid=${PIDS[publisher]} rc=0
  unset 'PIDS[publisher]'
  if kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    return 0
  fi
  wait "$pid" 2>/dev/null || rc=$?
  echo "  the publisher had already exited (exit code $rc) when it was to be stopped"
  return 1
}

# The check's control: a publisher that ends by itself after 1 s is caught as one that had exited.
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run ctl- -for 1s -every 50ms -out "$RIG_DIR/out/ctl.tsv" &
PIDS[publisher]=$!
sleep 5
if stop_publisher; then
  line FAIL "C1 control: a publisher that had ended by itself was taken for one still publishing, so the publisher check cannot fail"
else
  line PASS "C1 control: a publisher that had ended by itself is caught by the publisher check, as it must be"
fi

# (1) and (2), while the second identity publishes.
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c1- -for 30m -every 50ms -out "$RIG_DIR/out/c1.tsv" &
PIDS[publisher]=$!
sleep 5
rounds="${RIG_RESTART_ROUNDS:-1}"
for round in $(seq 1 "$rounds"); do
  if [ "${RIG_REFUSE_RECONNECT:-0}" = 1 ]; then
    stop_calloutd
    echo "  round $round: the auth service is stopped, so the reader's reconnects are refused"
  fi
  for port in 8222 8223 8224; do
    restart_member "$port"
    sleep 10
  done
  if [ "${RIG_REFUSE_RECONNECT:-0}" = 1 ]; then
    start_calloutd "calloutd-round$round"
    echo "  round $round: the auth service answers again at $(date -u +%H:%M:%S)"
  fi
  # The reader must have read through the round's restarts before anything restarts it: every id
  # published so far, in the store.
  cp "$RIG_DIR/out/c1.tsv" "$RIG_DIR/out/c1-restarts.tsv"
  want="$(read_count "$RIG_DIR/out/c1-restarts.tsv")"
  got="$(await_rows "SELECT uniqExact(id) FROM rig.bus WHERE id IN (SELECT arrayJoin(splitByChar(',', '$(awk -F'\t' '$3 == "true" {print $1}' "$RIG_DIR/out/c1-restarts.tsv" | paste -sd,)')))" "$want")"
  if ! { [ "$got" -eq "$want" ] && [ "$want" -gt 0 ]; }; then
    break
  fi
  echo "  round $round of $rounds: $got of the $want ids published by then are stored"
done
if [ "$got" -eq "$want" ] && [ "$want" -gt 0 ]; then
  line PASS "C1 the reader read through $rounds round(s) of the three restarts with no person's action: $got of the $want ids published by then are stored"
else
  line FAIL "C1 the reader did not read through the restarts of round $round of $rounds: $got of the $want ids published by then are stored"
fi
mint 720h clickhouse-user2
restart_reader
sleep 10
after="$(reader_users)"
echo "  the reader's connections are authorized as: $after"
sleep 20
if stop_publisher; then
  line PASS "C1+C2 the publisher was still publishing when it was stopped after the rotation"
else
  line FAIL "C1+C2 the publisher stopped before the rotation ended, so the count judges fewer messages than the run meant to send"
fi
if [ "$after" = "clickhouse/$CLICKHOUSE_USER2_PUBLIC " ] && [ "$before" = "clickhouse/$CLICKHOUSE_USER_PUBLIC " ]; then
  line PASS "C2 the rotation, a restart of the reader, took the new credential: its connections moved from the first JWT's key to the second's"
else
  line FAIL "C2 the rotation did not move the reader's connections to the new key: before '$before', after '$after'"
fi
verdict="$(settle "$RIG_DIR/out/c1.tsv" c1-)"
line "${verdict%% *}" "C1+C2 every message published before, during and after the restarts and the rotation is in the store: ${verdict#* }"

# The first control: the reader's durable recreated with deliver policy new while messages are
# published. The messages published before it are left unread, so the count must fail.
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c2- -for 20s -every 50ms -out "$RIG_DIR/out/c2.tsv" &
PIDS[publisher]=$!
sleep 4
stop_reader
sleep 4
"$RIG" recreate -deliver new -urls "$URLS" -seed "$KEYS/admin.seed"
LAST_DISRUPTION=$(date +%s)
start_reader
wait "${PIDS[publisher]}" 2>/dev/null || true
unset 'PIDS[publisher]'
verdict="$(settle "$RIG_DIR/out/c2.tsv" c2-)"
missing="$(sed -n 's/.*missing \([0-9]*\).*/\1/p' <<<"$verdict")"
if [ "${verdict%% *}" = FAIL ] && [ "${missing:-0}" -gt 0 ]; then
  line PASS "C2 control: a durable recreated with deliver policy new failed the count, as it must: ${verdict#* }"
else
  line FAIL "C2 control: a durable recreated with deliver policy new did not fail the count: $verdict"
fi

# The second control: a JWT left to expire. The servers close the reader's connections at its
# expiry and refuse its reconnects, so the reads stop; they resume, losing nothing, once a live JWT
# is written and the reader restarted.
mint 45s clickhouse-user
restart_reader
control_at=$(date +%s)
expired_before="$(cat "$NATS_DIR"/n?.log | grep -c 'User Authentication Expired' || true)"
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c3- -for 75s -every 50ms -out "$RIG_DIR/out/c3.tsv"
want="$(read_count "$RIG_DIR/out/c3.tsv")"
sleep 10
stalled="$(ch "SELECT uniqExact(id) FROM rig.bus WHERE startsWith(id, 'c3-')")"
expired="$(( $(cat "$NATS_DIR"/n?.log | grep -c 'User Authentication Expired' || true) - expired_before ))"
if [ "$stalled" -lt "$want" ] && [ "$expired" -gt 0 ]; then
  line PASS "C2 control: with the JWT left to expire, the store held $stalled of $want messages $(($(date +%s) - control_at)) s after the restart, and the servers closed $expired of the reader's connections at its expiry"
else
  line FAIL "C2 control: with the JWT left to expire, the store held $stalled of $want messages and the servers closed $expired connections at its expiry"
fi
grep -m3 'user JWT not live' "$NATS_DIR/calloutd.log" | sed 's/^/  calloutd: /' || true
mint 720h clickhouse-user
restart_reader
verdict="$(settle "$RIG_DIR/out/c3.tsv" c3-)"
line "${verdict%% *}" "C2 control: once a live JWT was written and the reader restarted, reads resumed and lost nothing: ${verdict#* }"

# (3) the durables. The reader is stopped, so its durables hold the new messages.
stop_reader
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c4- -for 2s -every 50ms -out "$RIG_DIR/out/c4.tsv"
foreign="$("$RIG" pull -urls "$URLS" -user clickhouse -password "$(cat "$JWT")" -durable other-durable)"
owned="$("$RIG" pull -urls "$URLS" -user clickhouse -password "$(cat "$JWT")" -durable clickhouse-notifications)"
owner="$("$RIG" pull -urls "$URLS" -seed "$KEYS/other.seed" -durable other-durable)"
echo "  as ClickHouse: $foreign"
echo "  as ClickHouse: $owned"
echo "  as the second identity: $owner"
if [[ "$foreign" == *"drew 0 messages"* && "$owned" != *"drew 0 messages"* && "$owner" != *"drew 0 messages"* ]]; then
  line PASS "C4 ClickHouse's pull from the second identity's durable drew nothing, its own drew messages, and the second identity's own pull of that durable drew messages"
else
  line FAIL "C4 foreign pull, own pull, owner's pull: $foreign | $owned | $owner"
fi
# The negative control as Verification writes it: ClickHouse's identity given the second
# identity's grant. The same pull from the second identity's durable must then draw its messages,
# and the assertion above must fail.
stop_calloutd
start_calloutd calloutd-control -clickhouse-grant "$NATS_DIR/second-grant.json"
control="$("$RIG" pull -urls "$URLS" -user clickhouse -password "$(cat "$JWT")" -durable other-durable)"
echo "  as ClickHouse with the second identity's grant: $control"
if [[ "$control" != *"drew 0 messages"* && "$control" != *"Permissions Violation"* ]]; then
  line PASS "C4 negative control: given the second identity's grant, ClickHouse's identity drew messages from the second identity's durable, so the C4 assertion fails there, as it must"
else
  line FAIL "C4 negative control did not fail the C4 assertion: $control"
fi
stop_calloutd
start_calloutd calloutd-restored
start_reader
LAST_DISRUPTION=$(date +%s)
verdict="$(settle "$RIG_DIR/out/c4.tsv" c4-)"
line "${verdict%% *}" "C4 the messages given back after the pulls reached the store: ${verdict#* }"

# The subjects the reader's connections sent, judged against natsgrant.ClickHouse: the connections
# whose CONNECT names the Go client, the user clickhouse and a name rp_clickhouse_*.
"$RIG" subjects -lang go -name-prefix rp_clickhouse_ "$NATS_DIR"/n1.log "$NATS_DIR"/n2.log "$NATS_DIR"/n3.log | tee "$RIG_DIR/out/subjects.txt"
if grep -q '^subjects: PASS' "$RIG_DIR/out/subjects.txt"; then
  line PASS "C5 every subject the reader published and subscribed is in natsgrant.ClickHouse"
elif grep -q '^subjects: FAIL' "$RIG_DIR/out/subjects.txt"; then
  line FAIL "C5 $(sed -n 's/^subjects: FAIL //p' "$RIG_DIR/out/subjects.txt")"
else
  line UNKNOWN "C5 no connection of the reader was found in the trace logs"
fi
violations="$(cat "$NATS_DIR"/n?.log | grep 'Permissions Violation' | grep -c 'clickhouse/' || true)"
echo "  permissions violations of ClickHouse's user in the servers' logs: $violations (the foreign pull of C4 is one)"

echo "$passed passed, $failed failed or unknown"
[ "$failed" -eq 0 ]
