#!/usr/bin/env bash
# packages/envoy/scripts/clickhouse-identity-rig.sh
#
# The driver of check c-broker-identity: whether ClickHouse's NATS table engine reads its own
# durables through the identity the NATS auth service admits it by, in the hub's one account,
# across server restarts and a credential rotation, and reaches no other durable. It runs a
# throwaway hub beside a ClickHouse server the caller runs, and prints one line per fact, each
# PASS, FAIL or UNKNOWN, then a count.
#
# The check, three nats-servers in one cluster that keep every client in $G behind the auth
# callout, as the clustered hub does. The auth service is calloutd, the broker's own decision code
# (natscallout), admitting the CONNECT user clickhouse with a user JWT the -clickhouse-issuer key
# signed as its password. The notification stream is made as a test fixture makes it
# (testnatsstream.Provision), and ClickHouse's durable on it by the listener's own create
# (bus.Client.EnsureClickHouseDurable), with every declared filter, before the stream carries the
# lane of a refused message's end, which it gains afterwards. ClickHouse reads both streams with
# that user and password from a named collection, while a second identity publishes:
#   (1) each server restarts in turn, and the readers must read through the restarts before the
#       reload, so a reader that stalled fails there and not at the count;
#   (2) the credential rotates: the collection is rewritten with a JWT of another user key, the
#       server's configuration reloaded, and the NATS tables detached and attached, after which the
#       servers report ClickHouse's connections under the new key;
#   then every message published before, during and after them is counted in the store, once each,
#   and only once the durable's acknowledgement wait (60 s) has passed since the last id was stored,
#   so a message whose acknowledgement a restart or the reload lost has come back by then. Two
#   controls must each fail that count or stop the reads: a reload that also recreates the
#   reader's durable, which hands it every message again, and a JWT left to expire in the
#   collection, at whose expiry the servers close the reader's connection and refuse it again.
#   (3) as ClickHouse, a pull from the second identity's durable draws nothing, and one from its own
#       draws messages; the second identity's own pull of its durable draws messages too. The
#       negative control is the one Verification writes: calloutd answers ClickHouse's identity with
#       the second identity's grant (-clickhouse-grant), and the same pull from the second
#       identity's durable then draws its messages, so the assertion fails.
# Then it judges every subject ClickHouse's connections published and subscribed, read from the
# servers' trace logs, against natsgrant.ClickHouse (clickhouserig subjects).
#
# The inbox inquiry, no step of the check, runs only with RIG_INBOX_INQUIRY=1. Part A: one
# nats-server keeps every user in $G by name and password. ClickHouse's engine reads its durable as
# a user whose grant subscribes only its own inbox prefix, _INBOX_clickhouse.>: the engine's client
# takes no inbox prefix, so its subscription is refused and it reads nothing. As a user that
# subscribes _INBOX.>, it reads every message, and a reply another identity publishes on
# _INBOX.<x> reaches it. Part B runs the same two users through Redpanda Connect's nats_jetstream
# input, whose binary RIG_REDPANDA_CONNECT names.
#
# Inputs, from the environment:
#   RIG_DIR                the work directory, which the ClickHouse server must read at the same
#                          path: the script writes its configuration to $RIG_DIR/clickhouse/config.d,
#                          which whoever starts the server links into its config.d, and touches
#                          $RIG_DIR/clickhouse/ready once it is written; it touches $RIG_DIR/done
#                          when it ends, however it ends.
#   RIG_NATS_SERVER        nats-server (default: the one on PATH)
#   RIG_CALLOUTD           calloutd (internal/testnats/cmd/calloutd)
#   RIG_CLICKHOUSERIG      clickhouserig (internal/testnats/cmd/clickhouserig)
#   RIG_CLICKHOUSE_URL     the ClickHouse server's HTTP interface (default http://127.0.0.1:8123)
#   RIG_INBOX_INQUIRY      1 runs the inbox inquiry, parts A and B; unset skips both
#   RIG_REDPANDA_CONNECT   redpanda-connect, for part B
#   RIG_SECONDS            the seconds each read waits for its rows (default 60)
#
#   clickhouse-identity-rig.sh                     runs the check, and the inquiry when asked
#   clickhouse-identity-rig.sh judge <published> <stored>
#                                                  judges a store's ids against a publisher's file
#
# Exit 0 when every line is PASS, 1 when one is FAIL or UNKNOWN, 2 when the rig never came up.
set -euo pipefail

# judge compares the ids clickhouserig publish wrote to $1 (id, subject, read, stream, sequence,
# time, tab separated) with the ids a store holds, in $2 (id and its row count, tab separated), and
# prints one line: how many of the messages ClickHouse reads (read true) the store holds once, how
# many it lacks, how many it holds more than once, and how many messages it does not read it holds.
# A file with no published message is UNKNOWN: nothing was enumerated.
judge() {
  local published="$1" stored="$2"
  awk -F'\t' '
    FILENAME == ARGV[1] { rows[$1] = $2; next }
    $3 == "true" { want++; if (!($1 in rows)) missing++; else if (rows[$1] > 1) dup++; else once++ }
    $3 == "false" { if ($1 in rows) stray++ }
    END {
      if (want == 0) { print "UNKNOWN published no message ClickHouse reads"; exit }
      verdict = (missing + dup + stray == 0) ? "PASS" : "FAIL"
      printf "%s stored %d of %d once, missing %d, duplicated %d, unread stored %d\n", verdict, once + 0, want, missing + 0, dup + 0, stray + 0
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
NATS_SERVER="${RIG_NATS_SERVER:-nats-server}"
CALLOUTD="${RIG_CALLOUTD:?RIG_CALLOUTD names calloutd}"
RIG="${RIG_CLICKHOUSERIG:?RIG_CLICKHOUSERIG names clickhouserig}"
CH_URL="${RIG_CLICKHOUSE_URL:-http://127.0.0.1:8123}"
WAIT="${RIG_SECONDS:-60}"
# ACK_WAIT is ClickHouse's durable's acknowledgement wait (bus.ClickHouseDurableConfig), in seconds,
# and ACK_MARGIN what a count waits past it.
ACK_WAIT=60 ACK_MARGIN=5
KEYS="$RIG_DIR/keys" NATS_DIR="$RIG_DIR/nats" JWT="$RIG_DIR/creds/clickhouse.jwt"
URLS="nats://127.0.0.1:4222,nats://127.0.0.1:4223,nats://127.0.0.1:4224"
GLOBAL_URL="nats://127.0.0.1:4300"
mkdir -p "$KEYS" "$NATS_DIR" "$RIG_DIR/creds" "$RIG_DIR/clickhouse/config.d" "$RIG_DIR/clickhouse/log" "$RIG_DIR/out"
chmod 0755 "$RIG_DIR" "$RIG_DIR/creds" "$RIG_DIR/clickhouse" "$RIG_DIR/clickhouse/config.d"
chmod 0777 "$RIG_DIR/clickhouse/log"

declare -A PIDS=()
passed=0 failed=0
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

# read_count is how many lines of the publisher's file $1 name a subject ClickHouse reads.
read_count() {
  awk -F'\t' '$3 == "true"' "$1" | wc -l | tr -d ' '
}

# --- The keys, ClickHouse's first JWT, and ClickHouse's configuration, then the server. ---
"$RIG" keys -dir "$KEYS"
# shellcheck disable=SC1091
source "$KEYS/keys.env"
# mint issues ClickHouse's JWT for the user key named $2, expiring $1 from now, into $JWT.
mint() { "$RIG" jwt -issuer "$KEYS/clickhouse-issuer.seed" -user "$KEYS/$2.seed" -life "$1" -out "$JWT"; }
# write_collection writes ClickHouse's configuration, whose named collection rig_nats holds the
# cluster's servers, the user clickhouse and the JWT $JWT holds as its password.
write_collection() {
  cat >"$RIG_DIR/clickhouse/config.d/rig.xml.new" <<EOF
<clickhouse>
  <logger>
    <level>debug</level>
    <log>$RIG_DIR/clickhouse/log/clickhouse-server.log</log>
    <errorlog>$RIG_DIR/clickhouse/log/clickhouse-server.err.log</errorlog>
  </logger>
  <named_collections>
    <rig_nats>
      <nats_server_list>127.0.0.1:4222,127.0.0.1:4223,127.0.0.1:4224</nats_server_list>
      <nats_username>clickhouse</nats_username>
      <nats_password>$(cat "$JWT")</nats_password>
      <nats_reconnect_wait>500</nats_reconnect_wait>
    </rig_nats>
  </named_collections>
</clickhouse>
EOF
  mv "$RIG_DIR/clickhouse/config.d/rig.xml.new" "$RIG_DIR/clickhouse/config.d/rig.xml"
}
mint 720h clickhouse-user
write_collection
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
ch 'CREATE DATABASE IF NOT EXISTS rig' >/dev/null
ch "CREATE TABLE rig.bus (stream String, subject String, id String, body String, written_at DateTime64(3) DEFAULT now64(3))
    ENGINE = MergeTree ORDER BY (stream, id) SETTINGS fsync_after_insert = 1, fsync_part_directory = 1" >/dev/null
CH_FILTERS="notifications.dispatch.>,notifications.legion.*.state,notifications.legion.*.worker,notifications.github.>,notifications.envoy.refused_message_end.>"

# --- The inbox inquiry, parts A and B: no step of the check, run with RIG_INBOX_INQUIRY=1. ---

# reader creates the NATS table $1 over durable $3 of stream $2 with subjects $4 and the
# authentication $5 (SETTINGS-style key = value pairs), and its materialized view into rig.bus: the
# inquiry's readers, each under a password user of its own.
reader() {
  ch "CREATE TABLE rig.$1 (body String) ENGINE = NATS SETTINGS nats_stream = '$2', nats_consumer_name = '$3',
      nats_subjects = '$4', nats_format = 'RawBLOB', $5" >/dev/null
  ch "CREATE MATERIALIZED VIEW rig.$1_mv TO rig.bus AS
      SELECT '$2' AS stream, _subject AS subject, JSONExtractString(body, 'id') AS id, body FROM rig.$1" >/dev/null
}

drop_reader() {
  ch "DROP TABLE IF EXISTS rig.$1_mv SYNC" >/dev/null
  ch "DROP TABLE IF EXISTS rig.$1 SYNC" >/dev/null
}

password() { sed -n "s/^$1=//p" "$KEYS/passwords"; }

# part_a is the reply inbox in the global account, through ClickHouse's engine.
part_a() {
  printf 'rigadmin=%s\nchprefix=%s\nchinbox=%s\nother=%s\n' "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" \
    "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" \
    "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" >"$KEYS/passwords"
  "$RIG" config -global -dir "$NATS_DIR" -passwords "$KEYS/passwords" -client-port 4300 -monitor-port 8300
  start_nats global "$NATS_DIR/global.conf"
  await_healthz 8300 || { echo "clickhouse-identity-rig: the global server never came up" >&2; exit 2; }
  "$RIG" setup -global -replicas 1 -urls "$GLOBAL_URL" -user rigadmin -password "$(password rigadmin)"
  "$RIG" publish -global -urls "$GLOBAL_URL" -user rigadmin -password "$(password rigadmin)" -run g -for 10s -every 20ms -out "$RIG_DIR/out/global.tsv"
  local global_read got violations leak
  global_read="$(read_count "$RIG_DIR/out/global.tsv")"
  echo "part A: published $(wc -l <"$RIG_DIR/out/global.tsv" | tr -d ' ') messages, $global_read on subjects ClickHouse reads"
  reader global_prefix ENVOY_NOTIFICATIONS clickhouse-notifications "$CH_FILTERS" \
    "nats_url = '127.0.0.1:4300', nats_username = 'chprefix', nats_password = '$(password chprefix)'"
  sleep 20
  got="$(ch "SELECT count() FROM rig.bus WHERE id LIKE 'g-%'")"
  violations="$(grep -c 'Permissions Violation for Subscription to "_INBOX\.' "$NATS_DIR/global.log" || true)"
  if [ "$got" -eq 0 ] && [ "$violations" -gt 0 ]; then
    line PASS "A1 ClickHouse in \$G with a grant confined to _INBOX_clickhouse.>: read $got rows; the server refused $violations subscriptions under _INBOX. (the engine takes no inbox prefix)"
  else
    line FAIL "A1 ClickHouse in \$G with a grant confined to _INBOX_clickhouse.>: read $got rows, $violations refused subscriptions under _INBOX."
  fi
  grep -m3 'Permissions Violation for Subscription to "_INBOX\.' "$NATS_DIR/global.log" | sed 's/^/  log: /' || true
  drop_reader global_prefix
  reader global_inbox ENVOY_NOTIFICATIONS clickhouse-notifications "$CH_FILTERS" \
    "nats_url = '127.0.0.1:4300', nats_username = 'chinbox', nats_password = '$(password chinbox)'"
  got="$(await_rows "SELECT uniqExact(id) FROM rig.bus WHERE id LIKE 'g-%'" "$global_read")"
  if [ "$got" -eq "$global_read" ]; then
    line PASS "A1 control: the same reader with a grant of _INBOX.> read $got of $global_read messages"
  else
    line FAIL "A1 control: the same reader with a grant of _INBOX.> read $got of $global_read messages"
  fi
  drop_reader global_inbox
  leak="$("$RIG" nonce -urls "$GLOBAL_URL" -user chinbox -password "$(password chinbox)" \
    -peer-user rigadmin -peer-password "$(password rigadmin)" -foreign-user other -foreign-password "$(password other)")"
  echo "  $leak"
  if [[ "$leak" == *"foreign nonce received 1"* ]]; then
    line PASS "A2 in \$G, the reply another identity published on the reader's _INBOX. subject reached it: the shared account gives the reader no inbox of its own"
  else
    line FAIL "A2 in \$G, a reply another identity published on _INBOX. did not reach the reader: $leak"
  fi
}

# rp_run runs Redpanda Connect's nats_jetstream input on rp-reader as the user $1 for 25 s, and
# prints how many messages it wrote out.
rp_run() {
  cat >"$RIG_DIR/out/rp-$1.yaml" <<EOF
input:
  nats_jetstream:
    urls: [ "$GLOBAL_URL" ]
    stream: ENVOY_NOTIFICATIONS
    durable: rp-reader
    bind: true
    auth: { user: "$1", password: "$(password "$1")" }
output:
  file:
    path: "$RIG_DIR/out/rp-$1.out"
    codec: lines
logger: { level: INFO, format: logfmt }
http: { enabled: false }
EOF
  timeout 25 "$RIG_REDPANDA_CONNECT" run "$RIG_DIR/out/rp-$1.yaml" >"$RIG_DIR/out/rp-$1.log" 2>&1 || true
  if [ -f "$RIG_DIR/out/rp-$1.out" ]; then sort -u "$RIG_DIR/out/rp-$1.out" | wc -l | tr -d ' '; else echo 0; fi
}

# part_b is the same through Redpanda Connect's nats_jetstream input, on part A's server.
part_b() {
  if [ -z "${RIG_REDPANDA_CONNECT:-}" ]; then
    line UNKNOWN "B the inquiry was asked for and RIG_REDPANDA_CONNECT is unset: Redpanda Connect was not run"
    return
  fi
  local dispatch_count got
  dispatch_count="$(awk -F'\t' '$2 ~ /^notifications\.dispatch\./' "$RIG_DIR/out/global.tsv" | wc -l | tr -d ' ')"
  echo "part B: $("$RIG_REDPANDA_CONNECT" --version 2>&1 | head -1)"
  got="$(rp_run chprefix)"
  if [ "$got" -eq 0 ] && grep -q 'Permissions Violation for Subscription to "_INBOX\.' "$NATS_DIR/global.log"; then
    line PASS "B1 Redpanda Connect in \$G with a grant confined to _INBOX_clickhouse.>: read $got messages (its client takes no inbox prefix)"
  else
    line FAIL "B1 Redpanda Connect in \$G with a grant confined to _INBOX_clickhouse.>: read $got messages"
  fi
  grep -m3 -i 'permission' "$RIG_DIR/out/rp-chprefix.log" | sed 's/^/  log: /' || true
  got="$(rp_run chinbox)"
  if [ "$got" -eq "$dispatch_count" ]; then
    line PASS "B1 control: with a grant of _INBOX.> it read $got of $dispatch_count messages"
  else
    line FAIL "B1 control: with a grant of _INBOX.> it read $got of $dispatch_count messages"
  fi
}

if [ "${RIG_INBOX_INQUIRY:-}" = 1 ]; then
  part_a
  part_b
  kill "${PIDS[global]}" && wait "${PIDS[global]}" 2>/dev/null || true
  unset 'PIDS[global]'
else
  echo "the inbox inquiry (parts A and B, no step of the check) is skipped: set RIG_INBOX_INQUIRY=1 to run it"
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
  until grep -q 'calloutd: ready' "$log"; do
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
"$RIG" setup -urls "$URLS" -seed "$KEYS/admin.seed"

# The tables: the named collection holds the servers and the credential, and each table names its
# durable and its subjects beside it.
for table in "notifications:ENVOY_NOTIFICATIONS:clickhouse-notifications:$CH_FILTERS" "ci:ENVOY_CI_EVENTS:clickhouse-ci:notifications.ci.>"; do
  IFS=: read -r name stream durable subjects <<<"$table"
  if ! ch "CREATE TABLE rig.$name (body String) ENGINE = NATS(rig_nats, nats_stream = '$stream',
      nats_consumer_name = '$durable', nats_subjects = '$subjects', nats_format = 'RawBLOB')" >"$RIG_DIR/out/create.txt" 2>&1; then
    echo "clickhouse-identity-rig: ClickHouse refused the table $name: $(head -c 600 "$RIG_DIR/out/create.txt")" >&2
    exit 2
  fi
  ch "CREATE MATERIALIZED VIEW rig.${name}_mv TO rig.bus AS
      SELECT '$stream' AS stream, _subject AS subject, JSONExtractString(body, 'id') AS id, body FROM rig.$name" >/dev/null
done
echo "tables made from the named collection, nats_subjects '$CH_FILTERS' and 'notifications.ci.>'"

# store_ids writes the ids rig.bus holds with prefix $1 and each one's row count to $2.
store_ids() {
  ch "SELECT id, count() FROM rig.bus WHERE startsWith(id, '$1') GROUP BY id FORMAT TSV" >"$2"
}

# settle waits until rig.bus holds every message of the publisher's file $1 that ClickHouse reads,
# or $WAIT seconds, then until the durable's acknowledgement wait and a margin have passed since
# the last id was published, so a message whose acknowledgement was lost has been delivered again
# by the count; it prints the judge's line for them, naming that wait.
settle() {
  local want last waited
  want="$(read_count "$1")"
  await_rows "SELECT uniqExact(id) FROM rig.bus WHERE startsWith(id, '$2')" "$want" >/dev/null
  last="$(date -d "$(tail -n 1 "$1" | cut -f 6)" +%s)"
  waited=$(($(date +%s) - last))
  if [ "$waited" -lt $((ACK_WAIT + ACK_MARGIN)) ]; then
    sleep $((ACK_WAIT + ACK_MARGIN - waited))
  fi
  waited=$(($(date +%s) - last))
  store_ids "$2" "$RIG_DIR/out/stored-$2.tsv"
  echo "$(judge "$1" "$RIG_DIR/out/stored-$2.tsv"), counted ${waited} s after the last id (acknowledgement wait ${ACK_WAIT} s)"
}

# reader_users prints, once each, the user each member reports a connection of ClickHouse's
# reader authorized as, clickhouse/<user key>.
reader_users() {
  for port in 8222 8223 8224; do
    curl -sf "http://127.0.0.1:$port/connz?auth=1&limit=1024" | grep -o '"authorized_user": *"clickhouse/[A-Z0-9]*"' | sed 's/.*"clickhouse\//clickhouse\//; s/"$//' || true
  done | sort -u | tr '\n' ' '
}

# reload_readers is the rotation's step on ClickHouse: its configuration reloaded, so the named
# collection holds the new JWT, and the NATS tables detached and attached, so each connects again
# with it. The views go first and come back last, so no block is cut in two.
reload_readers() {
  ch 'SYSTEM RELOAD CONFIG' >/dev/null
  for table in notifications ci; do
    ch "DETACH TABLE rig.${table}_mv" >/dev/null
    ch "DETACH TABLE rig.$table" >/dev/null
  done
  for table in notifications ci; do
    ch "ATTACH TABLE rig.$table" >/dev/null
    ch "ATTACH TABLE rig.${table}_mv" >/dev/null
  done
  echo "  reloaded the readers at $(date -u +%H:%M:%S)"
}

# restart_member restarts the member whose monitoring port is $1, and waits for it.
restart_member() {
  local n=$(($1 - 8221))
  kill "${PIDS[n$n]}" 2>/dev/null || true
  wait "${PIDS[n$n]}" 2>/dev/null || true
  sleep 3
  start_nats "n$n" "$NATS_DIR/n$n.conf"
  await_healthz "$1" || echo "  member n$n is not healthy after its restart"
  echo "  restarted n$n at $(date -u +%H:%M:%S)"
}

# A first read, before anything restarts: both streams, the lane the stream gained after the
# durable was made among them.
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c0- -for 5s -every 20ms -out "$RIG_DIR/out/c0.tsv"
verdict="$(settle "$RIG_DIR/out/c0.tsv" c0-)"
line "${verdict%% *}" "C0 ClickHouse admitted as clickhouse with its JWT read both streams through its durables, the lane added after the durable included: ${verdict#* }"
if [ "${verdict%% *}" != PASS ]; then
  grep -i 'nats' "$RIG_DIR/clickhouse/log/clickhouse-server.err.log" | tail -n 20 | sed 's/^/  clickhouse: /' || true
  tail -n 10 "$NATS_DIR/calloutd.log" | sed 's/^/  calloutd: /'
fi
before="$(reader_users)"
echo "  ClickHouse's connections are authorized as: $before"

# (1) and (2), while the second identity publishes.
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c1- -for 30m -every 50ms -out "$RIG_DIR/out/c1.tsv" &
PIDS[publisher]=$!
sleep 5
for port in 8222 8223 8224; do
  restart_member "$port"
  sleep 10
done
# The readers must have read through the restarts before the reload attaches them again: every id
# published so far, in the store.
cp "$RIG_DIR/out/c1.tsv" "$RIG_DIR/out/c1-restarts.tsv"
want="$(read_count "$RIG_DIR/out/c1-restarts.tsv")"
got="$(await_rows "SELECT uniqExact(id) FROM rig.bus WHERE id IN (SELECT arrayJoin(splitByChar(',', '$(awk -F'\t' '$3 == "true" {print $1}' "$RIG_DIR/out/c1-restarts.tsv" | paste -sd,)')))" "$want")"
if [ "$got" -eq "$want" ] && [ "$want" -gt 0 ]; then
  line PASS "C1 ClickHouse's readers read through the three restarts before the reload: $got of the $want ids published by then are stored"
else
  line FAIL "C1 ClickHouse's readers did not read through the restarts before the reload: $got of the $want ids published by then are stored"
fi
mint 720h clickhouse-user2
write_collection
reload_readers
sleep 10
after="$(reader_users)"
echo "  ClickHouse's connections are authorized as: $after"
sleep 20
kill "${PIDS[publisher]}" && wait "${PIDS[publisher]}" 2>/dev/null || true
unset 'PIDS[publisher]'
if [ "$after" = "clickhouse/$CLICKHOUSE_USER2_PUBLIC " ] && [ "$before" = "clickhouse/$CLICKHOUSE_USER_PUBLIC " ]; then
  line PASS "C2 the reload took the new credential: ClickHouse's connections moved from the first JWT's key to the second's"
else
  line FAIL "C2 the reload did not move ClickHouse's connections to the new key: before '$before', after '$after'"
fi
verdict="$(settle "$RIG_DIR/out/c1.tsv" c1-)"
line "${verdict%% *}" "C1+C2 every message published before, during and after the three restarts and the reload is in the store once: ${verdict#* }"

# The first control: a reload that also recreates the reader's durable. The count must fail.
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c2- -for 20s -every 50ms -out "$RIG_DIR/out/c2.tsv" &
PIDS[publisher]=$!
sleep 8
"$RIG" recreate -urls "$URLS" -seed "$KEYS/admin.seed"
reload_readers
wait "${PIDS[publisher]}" 2>/dev/null || true
unset 'PIDS[publisher]'
verdict="$(settle "$RIG_DIR/out/c2.tsv" c2-)"
duplicated="$(sed -n 's/.*duplicated \([0-9]*\).*/\1/p' <<<"$verdict")"
if [ "${verdict%% *}" = FAIL ] && [ "${duplicated:-0}" -gt 0 ]; then
  line PASS "C2 control: a reload that recreated the durable failed the count, as it must: ${verdict#* }"
else
  line FAIL "C2 control: a reload that recreated the durable did not fail the count: $verdict"
fi

# The second control: a JWT left to expire in the collection. The reads stop at its expiry, and
# resume, losing nothing, once a live JWT is reloaded.
mint 45s clickhouse-user
write_collection
reload_readers
control_at=$(date +%s)
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c3- -for 75s -every 50ms -out "$RIG_DIR/out/c3.tsv"
want="$(read_count "$RIG_DIR/out/c3.tsv")"
sleep 10
stalled="$(ch "SELECT uniqExact(id) FROM rig.bus WHERE startsWith(id, 'c3-')")"
expired="$(cat "$NATS_DIR"/n?.log | grep -c 'User Authentication Expired' || true)"
if [ "$stalled" -lt "$want" ]; then
  line PASS "C2 control: with the JWT left to expire, the store held $stalled of $want messages $(($(date +%s) - control_at)) s after the reload; the servers logged $expired closures at a user's expiry"
else
  line FAIL "C2 control: with the JWT left to expire, the store still held all $want messages"
fi
grep -m3 'user JWT not live' "$NATS_DIR/calloutd.log" | sed 's/^/  calloutd: /' || true
mint 720h clickhouse-user
write_collection
reload_readers
verdict="$(settle "$RIG_DIR/out/c3.tsv" c3-)"
line "${verdict%% *}" "C2 control: once a live JWT was reloaded, reads resumed and lost nothing: ${verdict#* }"

# (3) the durables. ClickHouse's own reads are paused, so its durable holds the new messages.
ch 'DETACH TABLE rig.notifications_mv' >/dev/null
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
ch 'ATTACH TABLE rig.notifications_mv' >/dev/null
verdict="$(settle "$RIG_DIR/out/c4.tsv" c4-)"
line "${verdict%% *}" "C4 the messages given back after the pulls reached the store: ${verdict#* }"

# The subjects ClickHouse's connections sent, judged against natsgrant.ClickHouse.
"$RIG" subjects "$NATS_DIR"/n1.log "$NATS_DIR"/n2.log "$NATS_DIR"/n3.log | tee "$RIG_DIR/out/subjects.txt"
if grep -q '^subjects: PASS' "$RIG_DIR/out/subjects.txt"; then
  line PASS "C5 every subject ClickHouse published and subscribed is in natsgrant.ClickHouse"
elif grep -q '^subjects: FAIL' "$RIG_DIR/out/subjects.txt"; then
  line FAIL "C5 $(sed -n 's/^subjects: FAIL //p' "$RIG_DIR/out/subjects.txt")"
else
  line UNKNOWN "C5 no ClickHouse connection was found in the trace logs"
fi
violations="$(cat "$NATS_DIR"/n?.log | grep 'Permissions Violation' | grep -c 'clickhouse/' || true)"
echo "  permissions violations of ClickHouse's user in the servers' logs: $violations (the foreign pull of C4 is one)"

echo "$passed passed, $failed failed or unknown"
[ "$failed" -eq 0 ]
