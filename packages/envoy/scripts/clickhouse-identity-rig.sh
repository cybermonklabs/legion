#!/usr/bin/env bash
# packages/envoy/scripts/clickhouse-identity-rig.sh
#
# The driver of check c-broker-identity: whether ClickHouse's NATS table engine reads its own
# durables through the identity the NATS auth service admits it by, across restarts and a credential
# rotation, and reaches nothing of another account's. It runs a throwaway hub beside a ClickHouse
# server the caller runs, and prints one line per fact, each PASS, FAIL or UNKNOWN, then a count.
#
# Part A, the global account. One nats-server keeps every user in $G, as a hub with no accounts
# block does. ClickHouse's engine reads its durable as a user whose grant subscribes only its own
# inbox prefix, _INBOX_clickhouse.>: the engine's client takes no inbox prefix, so its subscription
# is refused and it reads nothing. As a user that subscribes _INBOX.>, it reads every message, and a
# reply another identity publishes on _INBOX.<x> reaches it: the global account gives such a reader
# no reply inbox of its own. Part B runs the same two users through Redpanda Connect's
# nats_jetstream input when RIG_REDPANDA_CONNECT names its binary.
#
# Part C, the hub's accounts layout. Three nats-servers in one cluster: JETSTREAM keeps the streams,
# ENVOY keeps the auth service's user and the static users, and CLICKHOUSE imports from JETSTREAM
# only ClickHouse's grant's subjects (natsgrant.ClickHouse). The auth service is calloutd, the
# broker's own decision code (natscallout), admitting ClickHouse's user JWT, signed by the issuer
# -clickhouse-issuer names, into CLICKHOUSE. ClickHouse reads both streams with a credentials file
# from a named collection, while a second identity publishes:
#   (1) each server restarts in turn;
#   (2) the credential rotates: the file is replaced with a JWT that expires within a minute, the
#       server holding ClickHouse's connection restarts so ClickHouse reads that JWT, the file is
#       replaced again before it expires, and the server closes ClickHouse's connection at its
#       expiry; ClickHouse reconnects with the replacement;
#   then every message published during them is counted in the store, once each. Its control leaves
#   the expiring JWT in place: the reads stop at its expiry, and resume once the file is replaced.
#   (3) a nonce published on a subject under ClickHouse's _INBOX. inside CLICKHOUSE reaches its
#       subscriber, and one published on the same subject from ENVOY does not; the negative control
#       is the same with the subscriber in ENVOY, holding ClickHouse's grant, where the foreign nonce
#       arrives and the isolation assertion fails.
#   (4) as ClickHouse, a pull from the second identity's durable draws nothing, and one from its own
#       draws messages.
# Then it lists every subject ClickHouse's connections published and subscribed, read from the
# servers' trace logs, and names any outside its grant.
#
# Inputs, from the environment:
#   RIG_DIR                the work directory, which the ClickHouse server must read at the same
#                          path: the script writes its configuration to $RIG_DIR/clickhouse/config.d
#                          and touches $RIG_DIR/clickhouse/ready, for whoever starts the server to
#                          copy it into config.d and start it; the credentials file is under it.
#   RIG_NATS_SERVER        nats-server (default: the one on PATH)
#   RIG_CALLOUTD           calloutd (internal/testnats/cmd/calloutd)
#   RIG_CLICKHOUSERIG      clickhouserig (internal/testnats/cmd/clickhouserig)
#   RIG_CLICKHOUSE_URL     the ClickHouse server's HTTP interface (default http://127.0.0.1:8123)
#   RIG_REDPANDA_CONNECT   redpanda-connect, for part B; unset, part B reads UNKNOWN
#   RIG_SECONDS            the seconds each read waits for its rows (default 60)
#
#   clickhouse-identity-rig.sh                     runs parts A, B and C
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
KEYS="$RIG_DIR/keys" NATS_DIR="$RIG_DIR/nats" CREDS="$RIG_DIR/creds/clickhouse.creds"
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

# --- ClickHouse's configuration, then the server. ---
cat >"$RIG_DIR/clickhouse/config.d/rig.xml" <<EOF
<clickhouse>
  <logger>
    <level>debug</level>
    <log>$RIG_DIR/clickhouse/log/clickhouse-server.log</log>
    <errorlog>$RIG_DIR/clickhouse/log/clickhouse-server.err.log</errorlog>
  </logger>
  <named_collections>
    <rig_nats>
      <nats_server_list>127.0.0.1:4222,127.0.0.1:4223,127.0.0.1:4224</nats_server_list>
      <nats_credential_file>$CREDS</nats_credential_file>
      <nats_reconnect_wait>500</nats_reconnect_wait>
    </rig_nats>
  </named_collections>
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
ch 'CREATE DATABASE IF NOT EXISTS rig' >/dev/null
ch "CREATE TABLE rig.bus (stream String, subject String, id String, body String, written_at DateTime64(3) DEFAULT now64(3))
    ENGINE = MergeTree ORDER BY (stream, id) SETTINGS fsync_after_insert = 1, fsync_part_directory = 1" >/dev/null
CH_FILTERS="notifications.dispatch.>,notifications.legion.*.state,notifications.legion.*.worker,notifications.github.>,notifications.envoy.refused_message_end.>"

# reader creates the NATS table $1 over durable $3 of stream $2 with subjects $4 and the
# authentication $5 (SETTINGS-style key = value pairs), and its materialized view into rig.bus.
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

# --- Part A: the global account. ---
printf 'rigadmin=%s\nchprefix=%s\nchinbox=%s\nother=%s\n' "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" \
  "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" \
  "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" >"$KEYS/passwords"
password() { sed -n "s/^$1=//p" "$KEYS/passwords"; }
"$RIG" config -global -dir "$NATS_DIR" -passwords "$KEYS/passwords" -client-port 4300 -monitor-port 8300
start_nats global "$NATS_DIR/global.conf"
await_healthz 8300 || { echo "clickhouse-identity-rig: the global server never came up" >&2; exit 2; }
"$RIG" setup -global -replicas 1 -urls "$GLOBAL_URL" -user rigadmin -password "$(password rigadmin)"
"$RIG" publish -global -urls "$GLOBAL_URL" -user rigadmin -password "$(password rigadmin)" -run g -for 10s -every 20ms -out "$RIG_DIR/out/global.tsv"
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
  line PASS "A2 in \$G, the reply another identity published on the reader's _INBOX. subject reached it: \$G gives the reader no inbox of its own"
else
  line FAIL "A2 in \$G, a reply another identity published on _INBOX. did not reach the reader: $leak"
fi

# --- Part B: Redpanda Connect's nats_jetstream input in $G. ---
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
if [ -n "${RIG_REDPANDA_CONNECT:-}" ]; then
  dispatch_count="$(awk -F'\t' '$2 ~ /^notifications\.dispatch\./' "$RIG_DIR/out/global.tsv" | wc -l | tr -d ' ')"
  echo "part B: $("$RIG_REDPANDA_CONNECT" --version 2>&1 | head -1)"
  got="$(rp_run chprefix)"
  if [ "$got" -eq 0 ] && grep -q 'Permissions Violation for Subscription to "_INBOX\.' "$NATS_DIR/global.log"; then
    line PASS "B1 Redpanda Connect in \$G with a grant confined to _INBOX_clickhouse.>: read $got messages (its client takes no inbox prefix)"
  else
    line FAIL "B1 Redpanda Connect in \$G with a grant confined to _INBOX_clickhouse.>: read $got messages"
  fi
  grep -m3 -i 'permission\|error' "$RIG_DIR/out/rp-chprefix.log" | sed 's/^/  log: /' || true
  got="$(rp_run chinbox)"
  if [ "$got" -eq "$dispatch_count" ]; then
    line PASS "B1 control: with a grant of _INBOX.> it read $got of $dispatch_count messages"
  else
    line FAIL "B1 control: with a grant of _INBOX.> it read $got of $dispatch_count messages"
  fi
else
  line UNKNOWN "B RIG_REDPANDA_CONNECT is unset: Redpanda Connect was not run"
fi
kill "${PIDS[global]}" && wait "${PIDS[global]}" 2>/dev/null || true
unset 'PIDS[global]'

# --- Part C: the hub's accounts layout, behind the broker's decision code. ---
"$RIG" keys -dir "$KEYS"
# shellcheck disable=SC1091
source "$KEYS/keys.env"
"$RIG" config -dir "$NATS_DIR" -keys "$KEYS"
for n in 1 2 3; do start_nats "n$n" "$NATS_DIR/n$n.conf"; done
for port in 8222 8223 8224; do
  await_healthz "$port" || { echo "clickhouse-identity-rig: the cluster member on monitoring port $port never came up" >&2; exit 2; }
done
"$CALLOUTD" -keys "$KEYS" -nats "$URLS" -account ENVOY -clickhouse-issuer "$CLICKHOUSE_ISSUER_PUBLIC" >"$NATS_DIR/calloutd.log" 2>&1 &
PIDS[calloutd]=$!
tries=0
until grep -q 'calloutd: ready' "$NATS_DIR/calloutd.log"; do
  tries=$((tries + 1))
  if [ "$tries" -ge 120 ]; then
    echo "clickhouse-identity-rig: calloutd never reached the cluster" >&2
    cat "$NATS_DIR/calloutd.log" >&2
    exit 2
  fi
  sleep 0.5
done
mint() { "$RIG" creds -issuer "$KEYS/clickhouse-issuer.seed" -user "$KEYS/clickhouse-user.seed" -life "$1" -out "$CREDS"; }
mint 720h
"$RIG" setup -urls "$URLS" -seed "$KEYS/admin.seed"

# The table form: a named collection with the durable and its subjects given beside it. The
# collection holds the servers and the credentials file, which only a collection may name.
CH_FORM=collection
if ! ch "CREATE TABLE rig.notifications (body String) ENGINE = NATS(rig_nats, nats_stream = 'ENVOY_NOTIFICATIONS',
      nats_consumer_name = 'clickhouse-notifications', nats_subjects = '$CH_FILTERS', nats_format = 'RawBLOB')" >"$RIG_DIR/out/create.txt" 2>&1; then
  echo "  the collection form with overrides was refused: $(head -c 400 "$RIG_DIR/out/create.txt")"
  CH_FORM=settings
  ch "CREATE TABLE rig.notifications (body String) ENGINE = NATS(rig_nats) SETTINGS nats_stream = 'ENVOY_NOTIFICATIONS',
      nats_consumer_name = 'clickhouse-notifications', nats_subjects = '$CH_FILTERS', nats_format = 'RawBLOB'" >/dev/null
fi
echo "part C: tables made in the $CH_FORM form, nats_subjects '$CH_FILTERS'"
if [ "$CH_FORM" = collection ]; then
  ch "CREATE TABLE rig.ci (body String) ENGINE = NATS(rig_nats, nats_stream = 'ENVOY_CI_EVENTS',
      nats_consumer_name = 'clickhouse-ci', nats_subjects = 'notifications.ci.>', nats_format = 'RawBLOB')" >/dev/null
else
  ch "CREATE TABLE rig.ci (body String) ENGINE = NATS(rig_nats) SETTINGS nats_stream = 'ENVOY_CI_EVENTS',
      nats_consumer_name = 'clickhouse-ci', nats_subjects = 'notifications.ci.>', nats_format = 'RawBLOB'" >/dev/null
fi
for table in notifications:ENVOY_NOTIFICATIONS ci:ENVOY_CI_EVENTS; do
  ch "CREATE MATERIALIZED VIEW rig.${table%%:*}_mv TO rig.bus AS
      SELECT '${table##*:}' AS stream, _subject AS subject, JSONExtractString(body, 'id') AS id, body FROM rig.${table%%:*}" >/dev/null
done

# store_ids writes the ids rig.bus holds with prefix $1 and each one's row count to $2.
store_ids() {
  ch "SELECT id, count() FROM rig.bus WHERE startsWith(id, '$1') GROUP BY id FORMAT TSV" >"$2"
}

# settle waits until rig.bus holds every message of the publisher's file $1 that ClickHouse reads,
# or $WAIT seconds, and prints the judge's line for them.
settle() {
  local want
  want="$(read_count "$1")"
  await_rows "SELECT uniqExact(id) FROM rig.bus WHERE startsWith(id, '$2')" "$want" >/dev/null
  sleep 5
  store_ids "$2" "$RIG_DIR/out/stored-$2.tsv"
  judge "$1" "$RIG_DIR/out/stored-$2.tsv"
}

# A first read, before anything restarts: ClickHouse reads its two durables through CLICKHOUSE.
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c0- -for 5s -every 20ms -out "$RIG_DIR/out/c0.tsv"
verdict="$(settle "$RIG_DIR/out/c0.tsv" c0-)"
line "${verdict%% *}" "C0 ClickHouse admitted by its user JWT into CLICKHOUSE read both streams: ${verdict#* }"
if [ "${verdict%% *}" != PASS ]; then
  grep -i 'nats' "$RIG_DIR/clickhouse/log/clickhouse-server.err.log" | tail -n 20 | sed 's/^/  clickhouse: /' || true
fi

# hosting_ports prints the monitoring port of each member that holds a connection authorized as
# ClickHouse's reader.
hosting_ports() {
  for port in 8222 8223 8224; do
    if curl -sf "http://127.0.0.1:$port/connz?auth=1&limit=1024" | grep -q '"authorized_user": *"clickhouse/'; then
      echo "$port"
    fi
  done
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

# (1) and (2), while the second identity publishes.
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c1- -for 30m -every 50ms -out "$RIG_DIR/out/c1.tsv" &
PIDS[publisher]=$!
sleep 5
for port in 8222 8223 8224; do
  restart_member "$port"
  sleep 10
done
echo "  members holding ClickHouse's connections after the restarts: $(hosting_ports | tr '\n' ' ')"
# expiries counts the servers' log lines of a connection closed at its user's expiry.
expiries() { cat "$NATS_DIR"/n?.log | grep -c 'User Authentication Expired' || true; }
expired_before="$(expiries)"
mint 60s
rotated_at=$(date +%s)
hosts="$(hosting_ports)"
for port in $hosts; do restart_member "$port"; done
sleep 15
mint 720h
echo "  replaced the expiring JWT at $(date -u +%H:%M:%S), $(($(date +%s) - rotated_at)) s after it was written"
left=$((75 - ($(date +%s) - rotated_at)))
if [ "$left" -gt 0 ]; then sleep "$left"; fi
sleep 20
kill "${PIDS[publisher]}" && wait "${PIDS[publisher]}" 2>/dev/null || true
unset 'PIDS[publisher]'
expired_after="$(expiries)"
if [ -n "$hosts" ] && [ "$expired_after" -gt "$expired_before" ]; then
  line PASS "C2 the rotation ran: ClickHouse reconnected on the expiring JWT, and $((expired_after - expired_before)) of its connections were closed at that JWT's expiry"
else
  line UNKNOWN "C2 the rotation was not exercised: members holding ClickHouse's connections '$hosts', expiries before $expired_before and after $expired_after"
fi
verdict="$(settle "$RIG_DIR/out/c1.tsv" c1-)"
line "${verdict%% *}" "C1+C2 every message published during the three restarts and the rotation is in the store once: ${verdict#* }"

# The rotation's control: the expiring JWT stays in place. Reads stop at its expiry and resume once
# the file is replaced.
mint 45s
control_at=$(date +%s)
for port in $(hosting_ports); do restart_member "$port"; done
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c2- -for 75s -every 50ms -out "$RIG_DIR/out/c2.tsv"
want="$(read_count "$RIG_DIR/out/c2.tsv")"
sleep 10
stalled="$(ch "SELECT uniqExact(id) FROM rig.bus WHERE startsWith(id, 'c2-')")"
if [ "$stalled" -lt "$want" ]; then
  line PASS "C2 control: with the expired JWT left in the file, the store held $stalled of $want messages $(($(date +%s) - control_at)) s after it was written; the rotation check can fail"
else
  line FAIL "C2 control: with the expired JWT left in the file, the store still held all $want messages"
fi
grep -m3 'user JWT not live' "$NATS_DIR/calloutd.log" | sed 's/^/  calloutd: /' || true
mint 720h
verdict="$(settle "$RIG_DIR/out/c2.tsv" c2-)"
line "${verdict%% *}" "C2 control: once the file was replaced, reads resumed: ${verdict#* }"

# (3) the reply inbox.
own="$("$RIG" nonce -urls "$URLS" -creds "$CREDS" -peer-seed "$KEYS/peer.seed" -foreign-seed "$KEYS/other.seed")"
echo "  $own"
if [[ "$own" == *"isolation assertion holds"* ]]; then
  line PASS "C3 ClickHouse in CLICKHOUSE received its own nonce and no copy of the nonce published on the same subject from ENVOY"
else
  line FAIL "C3 $own"
fi
shared="$("$RIG" nonce -urls "$URLS" -seed "$KEYS/control.seed" -peer-seed "$KEYS/admin.seed" -foreign-seed "$KEYS/other.seed")"
echo "  $shared"
if [[ "$shared" == *"foreign nonce received 1"* && "$shared" == *"isolation assertion fails"* ]]; then
  line PASS "C3 negative control: ClickHouse's grant in the shared account ENVOY received the foreign nonce, and the isolation assertion failed"
else
  line FAIL "C3 negative control did not fail: $shared"
fi

# (4) the durables. ClickHouse's own reads are paused, so its durable holds the new messages.
ch 'DETACH TABLE rig.notifications_mv' >/dev/null
"$RIG" publish -urls "$URLS" -seed "$KEYS/other.seed" -run c4- -for 2s -every 50ms -out "$RIG_DIR/out/c4.tsv"
foreign="$("$RIG" pull -urls "$URLS" -creds "$CREDS" -durable other-durable)"
owned="$("$RIG" pull -urls "$URLS" -creds "$CREDS" -durable clickhouse-notifications)"
owner="$("$RIG" pull -urls "$URLS" -seed "$KEYS/other.seed" -durable other-durable)"
echo "  as ClickHouse: $foreign"
echo "  as ClickHouse: $owned"
echo "  as the second identity: $owner"
if [[ "$foreign" == *"drew 0 messages"* && "$owned" != *"drew 0 messages"* && "$owner" != *"drew 0 messages"* ]]; then
  line PASS "C4 ClickHouse's pull from the second identity's durable drew nothing, its own drew messages, and the second identity's own pull of that durable drew messages"
else
  line FAIL "C4 foreign pull, own pull, owner's pull: $foreign | $owned | $owner"
fi
ch 'ATTACH TABLE rig.notifications_mv' >/dev/null
verdict="$(settle "$RIG_DIR/out/c4.tsv" c4-)"
line "${verdict%% *}" "C4 the messages given back after the pulls reached the store: ${verdict#* }"

# The subjects ClickHouse's connections sent, against its grant.
"$RIG" subjects "$NATS_DIR"/n1.log "$NATS_DIR"/n2.log "$NATS_DIR"/n3.log | tee "$RIG_DIR/out/subjects.txt"
# shellcheck disable=SC2016 # the pattern's $ are subject characters, not expansions
outside="$(awk '/^subjects: PUB /{print $3}' "$RIG_DIR/out/subjects.txt" | grep -v -E '^\$JS\.(API\.CONSUMER\.(INFO|MSG\.NEXT)\.(ENVOY_NOTIFICATIONS\.clickhouse-notifications|ENVOY_CI_EVENTS\.clickhouse-ci)|ACK\.(ENVOY_NOTIFICATIONS\.clickhouse-notifications|ENVOY_CI_EVENTS\.clickhouse-ci)\.>)$' || true)"
if grep -q '^subjects: UNKNOWN' "$RIG_DIR/out/subjects.txt"; then
  line UNKNOWN "C5 no ClickHouse connection was found in the trace logs"
elif [ -z "$outside" ]; then
  line PASS "C5 every subject ClickHouse published is in its grant"
else
  line FAIL "C5 ClickHouse published subjects outside its grant: $(echo "$outside" | tr '\n' ' ')"
fi
violations="$(cat "$NATS_DIR"/n?.log | grep 'Permissions Violation' | grep -c 'clickhouse/' || true)"
echo "  permissions violations of ClickHouse's user in the servers' logs: $violations (the foreign pull of C4 is one)"

echo "$passed passed, $failed failed or unknown"
touch "$RIG_DIR/done"
[ "$failed" -eq 0 ]
