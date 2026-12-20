#!/usr/bin/env bash
# Run in a builds Job with a pgvector PostgreSQL sidecar, never in an issue pod.
# Dependencies: bash, go, bun, jj, nats-server (or Go module download access),
# curl, jq, flock, python3 and GNU coreutils. Every service binds a kernel-chosen
# loopback port: the NATS client, route and monitoring ports, the route fronts
# (dev-airlock-stands front), the fault proxy, the control service and both
# listener HTTP sockets. LEGION_TEST_PG_DSN must name a disposable loopback test server
# with permission to create and drop databases; never use the live sessions database.
# ROLE_PUBLISH_WORK optionally names the build scratch (binaries, NATS stores, configs), and
# ROLE_PUBLISH_EVIDENCE the directory of logs and verdicts alone (default $work/evidence), so a
# Job uploads ROLE_PUBLISH_EVIDENCE and not the build scratch. From the cluster's boot to the rig's
# exit, ROLE_PUBLISH_EVIDENCE/load.log holds a load sample every 2 s and each row's start and end
# (start_load_sampler, load_mark); it decides no verdict.
#
#   role-publishers-retry.sh               the whole rig: rows a to e through each publisher's own client
#                                          (the daemon's outbox, the stall teller, the phase reminder),
#                                          and row f
#   role-publishers-retry.sh --auth-only   row f alone: each publisher built by its production
#                                          constructor over a real credential (a broker token the
#                                          control service trades and ends, a fixed bearer, none)
#                                          against the real listener. The control service lists and
#                                          begins no other row, the runner drives no other row, and
#                                          the live clients refuse another row
set -uo pipefail

auth_only=false
case "${1:-}" in
  '') ;;
  --auth-only) auth_only=true ;;
  *)
    echo "usage: role-publishers-retry.sh [--auth-only]" >&2
    exit 2
    ;;
esac
unset ROLE_PUBLISH_AUTH_ONLY
if [ "$auth_only" = true ]; then export ROLE_PUBLISH_AUTH_ONLY=1; fi

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
if [ -n "${ROLE_PUBLISH_WORK:-}" ]; then
  work=$ROLE_PUBLISH_WORK
else
  if [ -z "${TMPDIR:-}" ] || ! work=$(mktemp -d "$TMPDIR/role-publishers.XXXXXX") || [ -z "$work" ]; then
    echo "role-publishers: set ROLE_PUBLISH_WORK or TMPDIR to a writable scratch volume" >&2
    exit 2
  fi
fi
evidence=${ROLE_PUBLISH_EVIDENCE:-$work/evidence}
timeout_hook=
db_host='' control_pid='' listener_pid='' open_listener_pid='' listener_port='' open_port='' load_sampler_pid=''
mkdir -p "$work/bin" "$work/home" "$evidence/logs"
# The listener's bearer and the broker account token are random values of this
# run alone, each in a 0600 file, so no token is written into the repository and
# curl reads the bearer's header from a file rather than its command line.
random_hex() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
bearer=$(random_hex)
(
  umask 077
  printf '%s\n' "$bearer" >"$work/bearer"
  printf 'Authorization: Bearer %s\n' "$bearer" >"$work/bearer.header"
  random_hex >"$work/account-token"
)
export LEGION_E2E_RUN=$work
note() { printf 'role-publishers: %s\n' "$*"; }
fail() { printf 'role-publishers: FAIL: %s\n' "$*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

role_publish_required_tools=(curl jq python3 go bun flock jj)
: "${LEGION_TEST_PG_DSN:?set LEGION_TEST_PG_DSN to the Job test PostgreSQL sidecar}"
for tool in "${role_publish_required_tools[@]}"; do
  command -v "$tool" >/dev/null || fail "$tool is required"
done
# require_loopback_dsn in lib/loopback-dsn.sh says why a caller of the loopback guard clears
# these three, and why the call comes after the tool check above.
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops its test databases" || fail "$db_host"
pids=()
cleanup() {
  local pid
  # The sampler stops first, so its last sample still reads every service.
  stop_pid "$load_sampler_pid"
  for pid in "${pids[@]}"; do stop_pid "$pid"; done
  # Scratch and evidence are deliberately retained. Remove only this run's exact
  # ROLE_PUBLISH_WORK path after collecting ROLE_PUBLISH_EVIDENCE.
}
trap cleanup EXIT
# keep_pid NAME PID puts the service NAME, whose pid is PID, among the pids the cleanup stops, and
# names it to the load sampler (start_load_sampler), which reads $work/load.pids at each sample.
keep_pid() {
  pids+=("$2")
  printf '%s %s\n' "$1" "$2" >>"$work/load.pids"
}
# load_mark KIND TEXT writes one line, its UTC time first, into the sampler's load.log, so a row's
# start and end read beside the samples taken while it ran.
load_mark() { printf '%s %s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)" "$1" "$2" >>"$evidence/load.log"; }

go_lock=${ROLE_PUBLISH_GO_LOCK:-$work/go.lock}
go_low() {
  local subcommand=$1
  shift
  flock "$go_lock" env GOGC=20 GOMAXPROCS=2 go "$subcommand" -p 1 \
    '-gcflags=all=-N -l -dwarf=false' -ldflags='-w -s' "$@"
}
(cd "$root" && bun install --frozen-lockfile) || fail "install the checkout's Bun dependencies"
note "building this checkout's listener, route front and e2e control/daemon driver"
(cd "$root/packages/envoy" && go_low build -tags role_publishers_auth_clock -o "$work/bin/listener" ./cmd/listener/) || fail "listener build"
(cd "$root/packages/envoy" && go_low build -o "$work/bin/dev-airlock-stands" ./cmd/dev-proxy-stands/) || fail "dev-airlock-stands build"
(cd "$root/packages/envoy" && go_low build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets) || fail "fixturebuckets build"
(cd "$root/packages/daemon" && go_low test -tags e2e -c -o "$work/bin/publishers.test" ./internal/daemon/) || fail "e2e driver build"
# Every recorded auth response came from this listener binary. The external Job records the
# immutable checkout/overlay inputs; this nonsensitive digest identifies the producer actually run.
sha256sum "$work/bin/listener" "$work/bin/publishers.test" >"$evidence/producer-binaries.sha256" ||
  fail "record the listener and control producer identities"
nats_bin=${ROLE_PUBLISH_NATS_BIN:-}
if [ -z "$nats_bin" ]; then
  version=$(cd "$root/packages/envoy" && go list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2) || fail "read the checkout's NATS version"
  (cd "$work" && GOBIN="$work/bin" go_low install "github.com/nats-io/nats-server/v2@$version") || fail "build nats-server $version"
  nats_bin=$work/bin/nats-server
fi

# js_meta_formed PORT NAME: the member NAME, whose monitoring port is PORT, names a JetStream meta
# leader of a meta group of three. Only the leader tracks whether its followers are current: the
# leader reads both other peers current, and a follower reads the leader current.
js_meta_formed() {
  curl -fsS --max-time 5 "http://127.0.0.1:$1/jsz" | jq -e --arg self "$2" '
    .meta_cluster as $meta
    | ($meta.leader // "") as $leader
    | $leader != "" and $meta.cluster_size == 3
      and (if $leader == $self
        then ([$meta.replicas[]? | select(.current)] | length) == 2
        else ([$meta.replicas[]? | select(.name == $leader and .current)] | length) == 1
        end)' >/dev/null
}

# boot_nats_cluster binds three TCP fronts first (dev-airlock-stands front on
# 127.0.0.1:0) so every NATS member can name all three routes at startup while
# listening for routes on a kernel-chosen port (127.0.0.1:-1). Each front is then
# pointed at its member's reported route port, and each member's /jsz is kept
# under the evidence.
boot_nats_cluster() {
  local i name front_name route_front_pid member_pid routes='' front_port route_port client_port http_port
  local -a route_fronts=() nats_member_pids=()
  nats_http_ports=()
  for i in 1 2 3; do
    front_name=route_front$i
    : >"$work/$front_name.backends"
    start_process "$front_name" "$work/bin/dev-airlock-stands" front --listen 127.0.0.1:0 --backends-file "$work/$front_name.backends"
    route_front_pid=$!
    keep_pid "$front_name" "$route_front_pid"
    await_start "$front_name" "$route_front_pid" 60 "$front_name to bind its route front" \
      report_port "$evidence/logs/$front_name.log" 'front listening addr=[^ ]*:'
    front_port=$(report_port "$evidence/logs/$front_name.log" 'front listening addr=[^ ]*:') || fail "read $front_name's port"
    route_fronts+=("127.0.0.1:$front_port")
  done
  for i in 0 1 2; do
    routes+="${routes:+, }nats-route://${route_fronts[$i]}"
  done
  for i in 1 2 3; do
    name=nats$i
    cat >"$work/$name.conf" <<EOF
server_name: role-publishers-$i
listen: 127.0.0.1:-1
http: 127.0.0.1:-1
no_auth_user: publisher
jetstream { store_dir: "$work/$name" }
cluster {
  name: role-publishers
  listen: 127.0.0.1:-1
  advertise: ${route_fronts[$((i - 1))]}
  no_advertise: true
  routes: [ $routes ]
}
authorization {
  users: [{user: publisher, permissions: {publish: {deny: ["notifications.agent.role_publish_denied"]}}}]
}
EOF
    start_process "$name" "$nats_bin" -c "$work/$name.conf"
    nats_member_pids+=("$!")
    keep_pid "$name" "${nats_member_pids[$((i - 1))]}"
  done
  for i in 1 2 3; do
    name=nats$i
    member_pid=${nats_member_pids[$((i - 1))]}
    await_start "$name" "$member_pid" 60 "$name to listen for routes" \
      report_port "$evidence/logs/$name.log" 'Listening for route connections on [^ ]*:'
    route_port=$(report_port "$evidence/logs/$name.log" 'Listening for route connections on [^ ]*:') || fail "read $name's route port"
    printf '127.0.0.1:%s\n' "$route_port" >"$work/route_front$i.backends"
    await_start "$name" "$member_pid" 60 "$name to listen for clients" \
      report_port "$evidence/logs/$name.log" 'Listening for client connections on [^ ]*:'
    client_port=$(report_port "$evidence/logs/$name.log" 'Listening for client connections on [^ ]*:') || fail "read $name's client port"
    await_start "$name" "$member_pid" 60 "$name to serve its monitoring port" \
      report_port "$evidence/logs/$name.log" 'Starting http monitor on [^ ]*:'
    http_port=$(report_port "$evidence/logs/$name.log" 'Starting http monitor on [^ ]*:') || fail "read $name's monitoring port"
    nats_http_ports+=("$http_port")
    if [ "$i" = 1 ]; then nats_url=nats://127.0.0.1:$client_port; fi
  done
  for i in 1 2 3; do
    name=nats$i
    member_pid=${nats_member_pids[$((i - 1))]}
    await_start "$name" "$member_pid" 120 "$name to read JetStream's meta group of three formed" \
      js_meta_formed "${nats_http_ports[$((i - 1))]}" "role-publishers-$i"
    curl -fsS --max-time 5 "http://127.0.0.1:${nats_http_ports[$((i - 1))]}/jsz" >"$evidence/$name-jsz.json" || fail "read $name's /jsz"
    note "$name (role-publishers-$i): $(jq -c '{meta_leader: .meta_cluster.leader, cluster_size: .meta_cluster.cluster_size, peers: [.meta_cluster.replicas[] | {name, current}]}' "$evidence/$name-jsz.json")"
  done
  note "the JetStream cluster formed: route fronts ${route_fronts[*]}, clients through $nats_url"
  # No listener creates a bucket it copies (lib/rig.sh, provision_fixture_buckets): the cluster
  # holds them, at the listener's three copies, before any listener starts on it.
  "$work/bin/fixturebuckets" -url "$nats_url" -replicas 3 >"$evidence/logs/fixturebuckets.log" 2>&1 ||
    fail "fixturebuckets could not provision $nats_url with the buckets a listener copies; see $evidence/logs/fixturebuckets.log"
}

# start_load_sampler starts the rig's load sampler, a process of its own the cleanup stops first
# (load_sampler_pid). Every 2 s it appends to $evidence/load.log one `nats` line per member, one
# `procs` line and one `node` line (the program's header says what each holds), and it ends itself
# when the rig's shell is gone or after 4 hours. Nothing reads it for a verdict.
start_load_sampler() {
  local i
  for i in 1 2 3; do printf 'nats%s %s\n' "$i" "${nats_http_ports[$((i - 1))]}"; done >"$work/load.servers"
  cat >"$work/load_sampler.py" <<'PY'
# The load sampler of role-publishers-retry.sh, which writes this file each run. Every 2 s it
# appends to OUT one `nats` line per NATS server: jsz's api.total, api.errors, consumers and
# messages, and how long /jsz took to answer; one `procs` line: the CPU (seconds so far, and the
# percent of one CPU since the last sample) and the RSS of each process under the rig's shell,
# named from NAMES or else by its command, and of the postgres processes this pod sees; and one
# `node` line: the load average, the machine's CPU busy percent, and this cgroup's CPU use,
# throttling and memory. A read that fails is written as its line's error. At SIGTERM (the rig's
# cleanup) it takes one last sample and stops; it stops too when the rig's shell is gone, or
# after 4 hours.
import json
import os
import signal
import sys
import time
import urllib.request
from datetime import datetime, timezone

INTERVAL, LIMIT = 2.0, 4 * 3600
out_path, names_path, rig = sys.argv[1], sys.argv[2], int(sys.argv[3])
with open(sys.argv[4]) as servers_file:
    servers = [line.split() for line in servers_file if line.strip()]
TICK, PAGE, ME, PARENT = os.sysconf("SC_CLK_TCK"), os.sysconf("SC_PAGE_SIZE"), os.getpid(), os.getppid()
http = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def utc():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"


def one_line(value):
    return " ".join(str(value).split())


def read(path):
    with open(path) as source:
        return source.read()


def optional(read_value):
    try:
        return read_value()
    except (OSError, ValueError, IndexError, KeyError):
        return None


def nats_line(name, port):
    began = time.monotonic()
    try:
        with http.open(f"http://127.0.0.1:{port}/jsz", timeout=1) as response:
            jsz = json.load(response)
    except Exception as error:
        return f"{name} error={one_line(error)}"
    api = jsz.get("api") or {}
    return (f"{name} api_total={api.get('total')} api_errors={api.get('errors')} consumers={jsz.get('consumers')} "
            f"messages={jsz.get('messages')} jsz_ms={round((time.monotonic() - began) * 1000)}")


def processes():
    table = {}
    for entry in os.listdir("/proc"):
        if not entry.isdigit():
            continue
        try:
            stat = read(f"/proc/{entry}/stat")
        except OSError:
            continue  # It ended after the listing.
        head, _, tail = stat.rpartition(")")
        fields = tail.split()
        table[int(entry)] = {"comm": head.partition("(")[2], "ppid": int(fields[1]), "start": fields[19],
                             "ticks": int(fields[11]) + int(fields[12]), "rss": int(fields[21]) * PAGE}
    return table


def names():
    named = {}
    for line in optional(lambda: read(names_path).splitlines()) or []:
        name, _, pid = line.partition(" ")
        if pid.isdigit():
            named[int(pid)] = name
    return named


def procs_line(table, last, elapsed):
    children = {}
    for pid, proc in table.items():
        children.setdefault(proc["ppid"], []).append(pid)
    under, todo = set(), list(children.get(rig, []))
    while todo:
        pid = todo.pop()
        if pid != ME and pid not in under:
            under.add(pid)
            todo.extend(children.get(pid, []))

    def usage(pids):
        ticks = sum(table[pid]["ticks"] for pid in pids)
        fresh = sum(table[pid]["ticks"] - last.get((pid, table[pid]["start"]), 0) for pid in pids)
        percent = "-" if elapsed is None else f"{100 * fresh / TICK / elapsed:.0f}"
        return f"cpu_s={ticks / TICK:.2f} cpu_pct={percent} rss_kib={sum(table[pid]['rss'] for pid in pids) // 1024}"

    named = names()
    parts = [f"{named.get(pid, table[pid]['comm'])}:{pid} {usage([pid])}"
             for pid in sorted(under, key=lambda pid: (pid not in named, named.get(pid, ""), pid))]
    postgres = [pid for pid, proc in table.items() if proc["comm"].startswith("postgres") and pid not in under]
    if postgres:
        parts.append(f"postgres(n={len(postgres)}) {usage(postgres)}")
    return "; ".join(parts) or "none"


def stat_file(path):
    return dict(line.split() for line in read(path).splitlines())


def counters():
    def node_cpu():
        values = [int(value) for value in read("/proc/stat").splitlines()[0].split()[1:9]]
        return sum(values), values[3] + values[4]

    v2 = optional(lambda: stat_file("/sys/fs/cgroup/cpu.stat"))
    if v2 is not None:
        usage = optional(lambda: int(v2["usage_usec"]) * 1000)
        throttled = optional(lambda: (int(v2["nr_throttled"]), int(v2["throttled_usec"]) * 1000))
        memory = optional(lambda: int(read("/sys/fs/cgroup/memory.current")))
    else:
        usage = optional(lambda: int(read("/sys/fs/cgroup/cpuacct/cpuacct.usage")))
        v1 = optional(lambda: stat_file("/sys/fs/cgroup/cpu/cpu.stat"))
        throttled = None if v1 is None else optional(lambda: (int(v1["nr_throttled"]), int(v1["throttled_time"])))
        memory = optional(lambda: int(read("/sys/fs/cgroup/memory/memory.usage_in_bytes")))
    return {"load": optional(lambda: "/".join(read("/proc/loadavg").split()[:3])), "cpu": optional(node_cpu),
            "usage_ns": usage, "throttled": throttled, "memory": memory}


def node_line(now, last, elapsed):
    parts = [f"load={now['load']}"]
    if last is not None and elapsed:
        if now["cpu"] and last["cpu"]:
            total, idle = now["cpu"][0] - last["cpu"][0], now["cpu"][1] - last["cpu"][1]
            if total > 0:
                parts.append(f"node_cpu_busy_pct={100 * (total - idle) / total:.0f}")
        if now["usage_ns"] is not None and last["usage_ns"] is not None:
            parts.append(f"cgroup_cpu_cores={(now['usage_ns'] - last['usage_ns']) / 1e9 / elapsed:.2f}")
        if now["throttled"] and last["throttled"]:
            parts.append(f"cgroup_throttled={now['throttled'][0] - last['throttled'][0]} "
                         f"cgroup_throttled_ms={(now['throttled'][1] - last['throttled'][1]) / 1e6:.0f}")
    if now["memory"] is not None:
        parts.append(f"cgroup_mem_mib={now['memory'] // 2**20}")
    return " ".join(parts)


def main():
    # SIGTERM stays blocked and is taken only by the wait between samples, so it never cuts a
    # sample short: one that comes during a sample is taken by the next wait, at once.
    signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGTERM})
    began = time.monotonic()
    last_procs, last_node, last_at, taken, stopping = {}, None, None, 0, False
    with open(out_path, "a", buffering=1) as out:
        def emit(kind, text):
            out.write(f"{utc()} {kind} {text}\n")

        emit("sampler", f"start pid={ME} every={INTERVAL:g}s limit={LIMIT}s")
        while True:
            now = time.monotonic()
            elapsed = None if last_at is None else now - last_at
            for name, port in servers:
                emit("nats", nats_line(name, port))
            try:
                table = processes()
                emit("procs", procs_line(table, last_procs, elapsed))
                last_procs = {(pid, proc["start"]): proc["ticks"] for pid, proc in table.items()}
            except Exception as error:
                emit("procs", f"error={one_line(error)}")
            try:
                node = counters()
                emit("node", node_line(node, last_node, elapsed))
                last_node = node
            except Exception as error:
                emit("node", f"error={one_line(error)}")
            last_at, taken = now, taken + 1
            if stopping:
                reason = "the rig stopped it"
                break
            if os.getppid() != PARENT:
                reason = "the rig's shell is gone"
                break
            if taken * INTERVAL >= LIMIT:
                reason = f"its limit of {LIMIT} s"
                break
            if signal.sigtimedwait({signal.SIGTERM}, max(0.0, began + taken * INTERVAL - time.monotonic())) is not None:
                stopping = True
        emit("sampler", f"stop after {taken} samples: {reason}")


main()
PY
  start_process load_sampler python3 "$work/load_sampler.py" "$evidence/load.log" "$work/load.pids" "$$" "$work/load.servers"
  note "sampling load every 2 s into $evidence/load.log"
}

boot_nats_cluster
start_load_sampler

export ROLE_PUBLISH_NATS_URL=$nats_url ROLE_PUBLISH_SERVICE_FILE=$work/service.json ROLE_PUBLISH_BEARER_FILE=$work/bearer
start_process control "$work/bin/publishers.test" -test.v -test.timeout=40m -test.run '^TestRolePublishersLiveControl$'
keep_pid control "$control_pid"
until_true 120 "the control service to bind its HTTP and NATS proxy sockets" test -s "$ROLE_PUBLISH_SERVICE_FILE"
control_url=$(jq -er .controlUrl "$ROLE_PUBLISH_SERVICE_FILE") || fail "read control URL"
proxy_url=$(jq -er .proxyNatsUrl "$ROLE_PUBLISH_SERVICE_FILE") || fail "read NATS proxy URL"
# Each setting is a --setting, so it is the listener's environment and nothing else's: the bearer
# is in no process's arguments, where every user of the machine would read it.
role_publish_listener_settings=(PATH="$PATH" HOME="$work/home" ENVOY_LISTEN_HOST=127.0.0.1
  NATS_URLS="$proxy_url" ENVOY_MACHINE_ID=role-publishers ENVOY_NATS_REPLICAS=3
  ENVOY_API_TOKEN="$(cat "$work/bearer")" ENVOY_SENDER_MESSAGES_PER_MINUTE=60 ENVOY_SENDER_MESSAGE_BURST=1
  ENVOY_AGENT_SECRETS_URL="$control_url" ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$work/account-token"
  ENVOY_PUBLIC_URL="$control_url" LEGION_E2E_RUN="$work")
setting_flags "${role_publish_listener_settings[@]}"
start_held listener listener_port ENVOY_LISTEN_FD "${setting_flags[@]}" -- "$work/bin/listener"
keep_pid listener "$listener_pid"
listener_url=http://127.0.0.1:$listener_port
listener_ready() {
  local status
  status=$(curl --max-time 5 -s -o /dev/null -w '%{http_code}' -H @"$work/bearer.header" "$listener_url/v1/sessions")
  [ "$status" = 200 ]
}
until_true 180 "the listener to serve its publish routes" listener_ready

# The open listener starts only once every NATS member shows each stream the listener's start
# reads: the stream its connect reconciles (openListenerBus), the spent-proof bucket
# (brokerTokenAuth.open), the registry's interest and role-claim buckets and the session bucket,
# which fixturebuckets made (boot_nats_cluster), and the Legion agent registry and the
# known-session store, whose failed open is logged and retried. A start whose create meets the
# other start's reads the stream again, and a member that has not yet applied that create answers
# "stream not found", which ends the start (internal/bus/stream.go, ensureStreamWithConfig), so an
# open listener started before every member applied those creates can end its start so.
listener_streams=(ENVOY_NOTIFICATIONS KV_envoy_dpop_proofs KV_envoy_interests KV_envoy_roles KV_envoy_sessions KV_legion_agents KV_envoy_known_sessions)
# cluster_assets_stand: each member's /jsz?streams=true lists every stream of listener_streams with
# a leader and three members in all. A member lists only a stream it holds a copy of, once it has
# applied the stream's create, and names the leader and every copy but its own, so the members are
# the member itself (role-publishers-N), the leader and those copies. Each member's last read is
# written to $evidence/listener-streams.txt, which report_cluster_assets prints when the wait runs
# out.
cluster_assets_stand() {
  local i body seen stands=0
  : >"$evidence/listener-streams.txt"
  for i in 1 2 3; do
    if ! body=$(curl -fsS --max-time 5 "http://127.0.0.1:${nats_http_ports[$((i - 1))]}/jsz?streams=true" 2>&1); then
      printf 'nats%s %s\n' "$i" "$body" >>"$evidence/listener-streams.txt"
      stands=1
      continue
    fi
    seen=$(jq -c --arg names "${listener_streams[*]}" --arg self "role-publishers-$i" '
      [.account_details[]?.stream_detail[]?] as $streams
      | [$names | split(" ")[] as $name
        | ([$streams[] | select(.name == $name)][0]) as $stream
        | {name: $name, leader: ($stream.cluster.leader // ""),
           members: (if $stream == null then []
             else [$self, $stream.cluster.leader // empty, $stream.cluster.replicas[]?.name] | unique end)}]' <<<"$body" 2>&1) ||
      stands=1
    printf 'nats%s %s\n' "$i" "$seen" >>"$evidence/listener-streams.txt"
    jq -e 'all(.[]; .leader != "" and (.members | length) == 3)' <<<"$seen" >/dev/null 2>&1 || stands=1
  done
  return "$stands"
}
report_cluster_assets() {
  local line
  note "the NATS members' last read of the listener's streams:"
  while IFS= read -r line; do note "  $line"; done <"$evidence/listener-streams.txt"
}
timeout_hook=report_cluster_assets
until_true 60 "every NATS member to show each stream the listener made, with its leader and both copies" cluster_assets_stand
timeout_hook=

start_held open_listener open_port ENVOY_LISTEN_FD -- env -i PATH="$PATH" HOME="$work/home" ENVOY_LISTEN_FD=3 \
  ENVOY_LISTEN_HOST=127.0.0.1 NATS_URLS="$proxy_url" ENVOY_MACHINE_ID=role-publishers-open \
  ENVOY_NATS_REPLICAS=3 LEGION_E2E_RUN="$work" "$work/bin/listener"
keep_pid open_listener "$open_listener_pid"
open_url=http://127.0.0.1:$open_port
until_true 180 "the open listener to serve its routes" curl --max-time 5 -fsS "$open_url/v1/sessions"
curl --max-time 10 -fsS -X POST -H 'Content-Type: application/json' \
  --data "$(jq -nc --arg url "$listener_url" --arg open "$open_url" '{url:$url,openUrl:$open}')" \
  "$control_url/listener" >/dev/null || fail "bind the listener to its control service"
export ROLE_PUBLISH_CONTROL_URL=$control_url

flows=(notice role_message role_message_conflict phase_ended hook_prompt cap_prompt update_ask controller_notice merge_queue_removal merge_forward)
failed=0
# Keep each test command's own status, not tee's. A zero status without the
# driver's named per-case verdicts is also a failure (a skip is not a proof).
run_driver() {
  local row=$1 publisher=$2 log=$3 status=0 command_status=0 expected count flow
  shift 3
  load_mark driver "start row=$row publisher=$publisher"
  "$@" 2>&1 | tee "$log"
  command_status=${PIPESTATUS[0]}
  status=$command_status
  if [ "$publisher" = daemon ]; then
    for flow in "${flows[@]}"; do
      expected=$(curl --max-time 10 -fsS "$control_url/cases?row=$row&publisher=$flow" | jq -er '.cases | length') || expected=0
      count=$(grep -cE "^PUBLISHERS row=$row publisher=$flow variant=[^ ]+ PASS$" "$log" || true)
      if [ "$expected" -eq 0 ] || [ "$count" -ne "$expected" ]; then status=1; fi
    done
    go_tests_passed "$log" TestRolePublishersLive >/dev/null || status=1
  else
    expected=$(curl --max-time 10 -fsS "$control_url/cases?row=$row&publisher=$publisher" | jq -er '.cases | length') || expected=0
    count=$(grep -cE "^PUBLISHERS row=$row publisher=$publisher variant=[^ ]+ PASS$" "$log" || true)
    if [ "$expected" -eq 0 ] || [ "$count" -ne "$expected" ]; then status=1; fi
    grep -q ' 0 fail' "$log" || status=1
  fi
  if [ "$status" = 0 ]; then
    printf 'PUBLISHERS row=%s publisher=%s PASS exit=0\n' "$row" "$publisher"
    load_mark driver "end row=$row publisher=$publisher exit=0 verdict=PASS"
  else
    printf 'PUBLISHERS row=%s publisher=%s FAIL exit=%s verdict=%s log=%s\n' "$row" "$publisher" "$command_status" "$status" "$log"
    load_mark driver "end row=$row publisher=$publisher exit=$command_status verdict=FAIL"
    failed=1
  fi
}
daemon_driver() {
  (cd "$root/packages/daemon" && flock "$go_lock" env GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1 \
    "$work/bin/publishers.test" -test.count=1 -test.timeout=10m -test.v -test.run '^TestRolePublishersLive$')
}
# bun_driver PACKAGE [TEST_NAME_PATTERN] runs packages/PACKAGE's live driver of the rows,
# scripts/role-publishers-live.e2e.ts, or only the tests of it whose names the pattern matches.
bun_driver() {
  local package=$1 pattern=${2:-}
  local -a only=()
  if [ -n "$pattern" ]; then only=(--test-name-pattern "$pattern"); fi
  (cd "$root/packages/$package" && bun test --preload @legion/test-fixtures/row-deadline --timeout 600000 \
    ./scripts/role-publishers-live.e2e.ts ${only[@]+"${only[@]}"})
}
# Row f (the auth row) runs before row b: row b runs last, since its first case seals the
# listener's stream, which no later case can unseal (rpControl.begin in
# role_publishers_live_test.go), and each of its cases claims a role its holder already holds
# since row e's /release. Row f's cases need the stream open. Under --auth-only row f is the only
# row, and no other row is listed, begun or driven.
rows=(a c d e f b)
if [ "$auth_only" = true ]; then rows=(f); fi
for row in "${rows[@]}"; do
  export ROLE_PUBLISH_ROW=$row
  load_mark row "start row=$row"
  run_driver "$row" daemon "$evidence/daemon-$row.log" daemon_driver
  if [ "$row" = f ]; then
    # The Oh My Pi stall teller and phase reminder, and the Claude channel server's reminder, each
    # built by the factory its host runs.
    run_driver "$row" stall-teller "$evidence/teller-$row.log" bun_driver pi-legion '^the real listener decides each role publisher live row$'
    run_driver "$row" omp-reminder "$evidence/omp-reminder-$row.log" bun_driver pi-legion '^the real listener decides the Oh My Pi reminder auth row$'
    run_driver "$row" claude-reminder "$evidence/claude-reminder-$row.log" bun_driver claude-envoy
  else
    run_driver "$row" stall-teller "$evidence/teller-$row.log" bun_driver pi-legion '^the real listener decides each role publisher live row$'
    run_driver "$row" phase-reminder "$evidence/reminder-$row.log" bun_driver pi-shared
  fi
  load_mark row "end row=$row"
done

# The live listener keeps the stall teller's and the phase reminder's notice for a role with no
# live holder and answers 202 kept, not the 404 that says no live session holds the role, so their
# answer to that 404 is proven by their unit tests, run here by name. unit_tests PACKAGE FILE
# PATTERN PASSES LOG runs the tests of FILE in packages/PACKAGE whose names PATTERN matches, into
# LOG, and fails the rig unless bun exits 0 and reports PASSES passing tests and no failing one.
unit_tests() {
  local status
  (cd "$root/packages/$1" && bun test --preload @legion/test-fixtures/row-deadline --timeout 600000 "$2" \
    --test-name-pattern "$3") 2>&1 | tee "$5"
  status=${PIPESTATUS[0]}
  [ "$status" = 0 ] && grep -q " $4 pass" "$5" && grep -q ' 0 fail' "$5" || failed=1
}
# Companion contract tests run in both modes. They do not begin another live row.
unit_tests pi-legion src/stall-teller.test.ts 'sent again|sent no more|corrects the teller|rate limited 4 times|past four minutes' \
  13 "$evidence/teller-selected.log"
unit_tests pi-shared src/phase-reminder.test.ts 'is published again by the run|refuses with a final 4xx is not published again' \
  3 "$evidence/reminder-unit.log"
unit_tests pi-legion src/stall-teller.test.ts '^a 4xx refusal is final, and only a failure no rule decides is sent again$' \
  1 "$evidence/teller-finality.log"
unit_tests pi-legion src/stall-teller.test.ts '^a notice refused for the send rate with a 503 among the refusals keeps its one key and named waits, and is stored after them$' \
  1 "$evidence/teller-mixed-failures.log"
unit_tests pi-legion src/stall-teller.test.ts '^an unread refusal body does not finish a stall notice$' \
  1 "$evidence/teller-cut-body.log"
unit_tests pi-legion src/stall-teller.test.ts '^a credential wait cannot start an expired or obsolete notice request$' \
  1 "$evidence/teller-credential-wait.log"
unit_tests pi-legion src/stall-teller.test.ts '^the production notice client checks its guard after credential acquisition$' \
  1 "$evidence/teller-factory.log"
unit_tests pi-legion src/stall-teller.test.ts '^a broker-backed stall notice recovers from an inactive token while fixed credentials stay final$' \
  1 "$evidence/teller-broker.log"
unit_tests pi-shared src/phase-reminder.test.ts '^an unread refusal body leaves an architect reminder pending$' \
  1 "$evidence/reminder-cut-body.log"
unit_tests pi-shared src/phase-reminder.test.ts '^a broker-backed architect notice recovers from an inactive token while fixed credentials stay final$' \
  1 "$evidence/reminder-broker.log"
unit_tests pi-shared src/phase-stall.test.ts '^a record an earlier build wrote, with no last message, still reads$' \
  1 "$evidence/reminder-parser.log"
unit_tests envoy-client src/__tests__/transport.test.ts '^an inactive token is dropped only by its own refreshable credential$' \
  1 "$evidence/transport-broker.log"
unit_tests envoy-client src/__tests__/transport.test.ts '^an HTTP rate limit keeps Retry-After even when its body is unread$' \
  1 "$evidence/transport-retry-after.log"
unit_tests envoy-client src/__tests__/transport.test.ts 'a publish refusal with an unread body stays distinguishable without changing its status$' \
  1 "$evidence/transport-cut-body.log"
unit_tests envoy-client src/__tests__/transport.test.ts 'a refusal whose body does not arrive is still the listener.s refusal, sent once$|a 409 whose body does not arrive stays a typed API error, sent once$' \
  2 "$evidence/transport-cut-compatibility.log"
unit_tests envoy-client src/__tests__/transport.test.ts 'retries a send answered 408 under the same key, and the second attempt delivers it$' \
  1 "$evidence/transport-408.log"
unit_tests envoy-client src/__tests__/transport.test.ts 'a publish whose sender is rate limited is that refusal, with its wait, after one request$' \
  1 "$evidence/transport-body-wait.log"
unit_tests envoy-client src/__tests__/broker-credential.test.ts '^stale\(\)' \
  2 "$evidence/credential-stale-presentations.log"
unit_tests pi-legion extensions/legion.test.ts 'a resumed worker restores its reminder.s rhythm from the transcript entries it wrote, and the daemon says what it owes$' \
  1 "$evidence/omp-transcript-restore.log"
unit_tests claude-envoy tests/legion-phase-hook.test.ts '^the architect notice a resumed worker.s reminder earns names what the worker last said before its relaunch$' \
  1 "$evidence/claude-file-restore.log"
unit_tests pi-legion extensions/legion.test.ts 'a relaunch from the transcript keeps a 429 wait of 400 digits: the worker is still reminded, and its architect is not told before it ends$' \
  1 "$evidence/omp-transcript-overflow.log"
unit_tests claude-envoy tests/legion-phase-hook.test.ts '^a relaunch from the state file keeps a 429 wait of 400 digits: the worker is still reminded, and its architect is not told before it ends$' \
  1 "$evidence/claude-file-overflow.log"

go_companion() {
  local package=$1 name=$2 log=$3 binary status=0
  binary="$work/bin/${package##*/}.test"
  if [ "$package" = internal/daemon ]; then binary="$work/bin/publishers.test"; fi
  if [ ! -f "$binary" ]; then
    (cd "$root/packages/daemon" && go_low test -c -o "$binary" "./$package/") || { failed=1; return; }
  fi
  (cd "$root/packages/daemon/$package" && flock "$go_lock" env GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1 \
    "$binary" -test.count=1 -test.timeout=30m -test.v -test.run "^$name$") 2>&1 | tee "$log"
  status=${PIPESTATUS[0]}
  [ "$status" = 0 ] && go_tests_passed "$log" "$name" || failed=1
}
go_companion internal/daemon TestEveryOutboxKindThatPublishesARoleMessageEndsOnEachFinalAnswer "$evidence/outbox-answers-floors.log"
go_companion internal/daemon TestAReadyArchitectReleasesOnlyItsOwnNotices "$evidence/outbox-ready.log"
go_companion internal/daemon TestOneNoticePublishIsQueuedAgainOnceFromAnswersAndExceptions "$evidence/outbox-rehold.log"
go_companion internal/daemon TestANoticeItsArchitectsSessionDidNotConfirmIsQueuedAgainOnTheReholdSchedule "$evidence/outbox-successful-rehold.log"
go_companion internal/record TestExpediteOutboxReportsWhetherItMovedARow "$evidence/outbox-expedite.log"
go_companion internal/record TestOutboxSendFloorsSurviveLogicalSendTransitions "$evidence/outbox-logical-transitions.log"
go_companion internal/record TestDroppingCatchUpsWaitsOnNoRowAFinishIsDeleting "$evidence/outbox-drop-finish.log"
go_companion internal/store TestTheOutboxRetryFloorMigrationPreservesPendingLogicalSends "$evidence/outbox-floor-upgrade.log"
go_companion internal/notify TestHTTPPublisherTellsTheConfirmedSendAnswersApart "$evidence/notify-answers.log"

load_mark rig "stop"
curl --max-time 10 -fsS -X POST "$control_url/stop" >/dev/null || failed=1
control_status=0
wait "$control_pid" || control_status=$?
[ "$control_status" = 0 ] || failed=1
note "control exit=$control_status; evidence $evidence"
[ "$failed" = 0 ]
