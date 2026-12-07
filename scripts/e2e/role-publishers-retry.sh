#!/usr/bin/env bash
# Run in a builds Job with a pgvector PostgreSQL sidecar, never in an issue pod.
# Dependencies: bash, go, bun, nats-server (or Go module download access), curl,
# jq, flock, python3 and GNU coreutils. All services bind kernel-chosen loopback
# ports. LEGION_TEST_PG_DSN must name a disposable loopback test server with
# permission to create and drop databases; never use the live sessions database.
# ROLE_PUBLISH_WORK optionally names the build scratch (binaries, NATS stores, configs), and
# ROLE_PUBLISH_EVIDENCE the directory of logs and verdicts alone (default $work/evidence), so a
# Job uploads ROLE_PUBLISH_EVIDENCE and not the build scratch.
#
#   role-publishers-retry.sh               the whole rig
#   role-publishers-retry.sh --nats-only   boot the three-server JetStream cluster alone, prove
#                                          it formed (each member's /jsz names one meta leader of
#                                          three peers), and stop it; needs no Go build, Bun or
#                                          PostgreSQL when ROLE_PUBLISH_NATS_BIN names a nats-server
set -uo pipefail

nats_only=false
case "${1:-}" in
  '') ;;
  --nats-only) nats_only=true ;;
  *)
    echo "usage: role-publishers-retry.sh [--nats-only]" >&2
    exit 2
    ;;
esac

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
work=${ROLE_PUBLISH_WORK:-$(mktemp -d "${TMPDIR:?set TMPDIR to a scratch volume}/role-publishers.XXXXXX")}
evidence=${ROLE_PUBLISH_EVIDENCE:-$work/evidence}
timeout_hook=
db_host='' control_pid='' listener_pid='' open_listener_pid='' listener_port='' open_port=''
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
fail() { note "FAIL: $*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"

required=(curl jq python3)
if [ "$nats_only" = false ]; then
  : "${LEGION_TEST_PG_DSN:?set LEGION_TEST_PG_DSN to the Job test PostgreSQL sidecar}"
  required+=(go bun flock)
fi
for tool in "${required[@]}"; do
  command -v "$tool" >/dev/null || fail "$tool is required"
done
if [ "$nats_only" = false ]; then
  require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops its test databases" || fail "$db_host"
fi
pids=()
cleanup() {
  local pid
  for pid in "${pids[@]}"; do stop_pid "$pid"; done
  # Scratch and evidence are deliberately retained. Remove only this run's exact
  # ROLE_PUBLISH_WORK path after collecting ROLE_PUBLISH_EVIDENCE.
}
trap cleanup EXIT

go_lock=${ROLE_PUBLISH_GO_LOCK:-$work/go.lock}
go_low() {
  local subcommand=$1
  shift
  flock "$go_lock" env GOGC=20 GOMAXPROCS=2 go "$subcommand" -p 1 \
    '-gcflags=all=-N -l -dwarf=false' -ldflags='-w -s' "$@"
}
if [ "$nats_only" = false ]; then
  (cd "$root" && bun install --frozen-lockfile) || fail "install the checkout's Bun dependencies"
  note "building this checkout's listener and e2e control/daemon driver"
  (cd "$root/packages/envoy" && go_low build -o "$work/bin/listener" ./cmd/listener/) || fail "listener build"
  (cd "$root/packages/daemon" && go_low test -tags e2e -c -o "$work/bin/publishers.test" ./internal/daemon/) || fail "e2e driver build"
fi
nats_bin=${ROLE_PUBLISH_NATS_BIN:-}
if [ -z "$nats_bin" ]; then
  command -v go >/dev/null || fail "go is required to build nats-server when ROLE_PUBLISH_NATS_BIN is unset"
  version=$(cd "$root/packages/envoy" && go list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2) || fail "read the checkout's NATS version"
  (cd "$work" && GOBIN="$work/bin" go_low install "github.com/nats-io/nats-server/v2@$version") || fail "build nats-server $version"
  nats_bin=$work/bin/nats-server
fi

# pick_route_port: a loopback port nothing answers on, below the kernel's ephemeral range (which
# every connection's own local port comes from) and new to this run, appended to route_ports, as
# envoy-session-delivery.sh's pick_port picks one. A clustered JetStream member must know every
# member's route at its start: nats-server refuses to start JetStream on a member with no route
# ("JetStream cluster requires configured routes"), and counts the routes to size the meta group.
# So the route ports are numbers given to the servers, where each client and monitoring port is
# the kernel's pick, read back from the server's log.
route_ports=()
pick_route_port() {
  local candidate i low
  read -r low _ </proc/sys/net/ipv4/ip_local_port_range
  ((low > 11000)) || fail "the kernel's ephemeral range starts at ${low}, leaving no ports below it above 10000"
  for ((i = 0; i < 100; i++)); do
    candidate=$((10000 + RANDOM % (low - 10000)))
    [[ " ${route_ports[*]} " != *" ${candidate} "* ]] || continue
    (exec 3<>"/dev/tcp/127.0.0.1/$candidate") 2>/dev/null && continue
    route_ports+=("$candidate")
    return 0
  done
  fail "no free loopback port below ${low} for a NATS route"
}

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

# boot_nats_cluster starts the three members, each naming all three routes (nats-server ignores a
# route to itself), waits for each to listen and for JetStream's meta group to form on every member,
# keeps each member's /jsz under the evidence, and sets nats_url to member 1's client URL.
boot_nats_cluster() {
  local i name pid_var routes='' client_port http_port
  local -a http_ports=()
  for i in 1 2 3; do pick_route_port; done
  for i in 0 1 2; do
    routes+="${routes:+, }nats-route://127.0.0.1:${route_ports[$i]}"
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
  listen: 127.0.0.1:${route_ports[$((i - 1))]}
  no_advertise: true
  routes: [ $routes ]
}
authorization {
  users: [{user: publisher, permissions: {publish: {deny: ["notifications.agent.role_publish_denied"]}}}]
}
EOF
    start_process "$name" "$nats_bin" -c "$work/$name.conf"
    pid_var=${name}_pid
    pids+=("${!pid_var}")
  done
  for i in 1 2 3; do
    name=nats$i
    pid_var=${name}_pid
    await_start "$name" "${!pid_var}" 60 "$name to listen for clients" \
      report_port "$evidence/logs/$name.log" 'Listening for client connections on [^ ]*:'
    client_port=$(report_port "$evidence/logs/$name.log" 'Listening for client connections on [^ ]*:') || fail "read $name's client port"
    await_start "$name" "${!pid_var}" 60 "$name to serve its monitoring port" \
      report_port "$evidence/logs/$name.log" 'Starting http monitor on [^ ]*:'
    http_port=$(report_port "$evidence/logs/$name.log" 'Starting http monitor on [^ ]*:') || fail "read $name's monitoring port"
    http_ports+=("$http_port")
    if [ "$i" = 1 ]; then nats_url=nats://127.0.0.1:$client_port; fi
  done
  for i in 1 2 3; do
    name=nats$i
    pid_var=${name}_pid
    await_start "$name" "${!pid_var}" 120 "$name to read JetStream's meta group of three formed" \
      js_meta_formed "${http_ports[$((i - 1))]}" "role-publishers-$i"
    curl -fsS --max-time 5 "http://127.0.0.1:${http_ports[$((i - 1))]}/jsz" >"$evidence/$name-jsz.json" || fail "read $name's /jsz"
    note "$name (role-publishers-$i): $(jq -c '{meta_leader: .meta_cluster.leader, cluster_size: .meta_cluster.cluster_size, peers: [.meta_cluster.replicas[] | {name, current}]}' "$evidence/$name-jsz.json")"
  done
  note "the JetStream cluster formed: routes ${route_ports[*]}, clients through $nats_url"
}

boot_nats_cluster
if [ "$nats_only" = true ]; then
  note "--nats-only: stopping the cluster; evidence in $evidence"
  exit 0
fi

export ROLE_PUBLISH_NATS_URL=$nats_url ROLE_PUBLISH_SERVICE_FILE=$work/service.json ROLE_PUBLISH_BEARER_FILE=$work/bearer
start_process control "$work/bin/publishers.test" -test.v -test.timeout=40m -test.run '^TestRolePublishersLiveControl$'
pids+=("$control_pid")
until_true 120 "the control service to bind its HTTP and NATS proxy sockets" test -s "$ROLE_PUBLISH_SERVICE_FILE"
control_url=$(jq -er .controlUrl "$ROLE_PUBLISH_SERVICE_FILE") || fail "read control URL"
proxy_url=$(jq -er .proxyNatsUrl "$ROLE_PUBLISH_SERVICE_FILE") || fail "read NATS proxy URL"
start_held listener listener_port ENVOY_LISTEN_FD -- env -i PATH="$PATH" HOME="$work/home" ENVOY_LISTEN_FD=3 \
  ENVOY_LISTEN_HOST=127.0.0.1 NATS_URLS="$proxy_url" ENVOY_MACHINE_ID=role-publishers \
  ENVOY_NATS_REPLICAS=3 ENVOY_API_TOKEN="$bearer" \
  ENVOY_SENDER_MESSAGES_PER_MINUTE=60 ENVOY_SENDER_MESSAGE_BURST=1 \
  ENVOY_AGENT_SECRETS_URL="$control_url" ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$work/account-token" \
  ENVOY_PUBLIC_URL=http://127.0.0.1 LEGION_E2E_RUN="$work" "$work/bin/listener"
pids+=("$listener_pid")
start_held open_listener open_port ENVOY_LISTEN_FD -- env -i PATH="$PATH" HOME="$work/home" ENVOY_LISTEN_FD=3 \
  ENVOY_LISTEN_HOST=127.0.0.1 NATS_URLS="$proxy_url" ENVOY_MACHINE_ID=role-publishers-open \
  ENVOY_NATS_REPLICAS=3 LEGION_E2E_RUN="$work" "$work/bin/listener"
pids+=("$open_listener_pid")
listener_url=http://127.0.0.1:$listener_port
open_url=http://127.0.0.1:$open_port
listener_ready() {
  local status
  status=$(curl --max-time 5 -s -o /dev/null -w '%{http_code}' -H @"$work/bearer.header" "$listener_url/v1/sessions")
  [ "$status" = 200 ]
}
until_true 180 "the listener to serve its publish routes" listener_ready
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
  "$@" 2>&1 | tee "$log"
  command_status=${PIPESTATUS[0]}
  status=$command_status
  if [ "$publisher" = daemon ]; then
    for flow in "${flows[@]}"; do
      expected=$(curl --max-time 10 -fsS "$control_url/cases?row=$row&publisher=$flow" | jq -er '.cases | length') || expected=0
      count=$(grep -cE "^PUBLISHERS row=$row publisher=$flow variant=[^ ]+ PASS$" "$log" || true)
      if [ "$expected" -eq 0 ] || [ "$count" -ne "$expected" ]; then status=1; fi
    done
    grep -q '^--- PASS: TestRolePublishersLive ' "$log" || status=1
  else
    expected=$(curl --max-time 10 -fsS "$control_url/cases?row=$row&publisher=$publisher" | jq -er '.cases | length') || expected=0
    count=$(grep -cE "^PUBLISHERS row=$row publisher=$publisher variant=[^ ]+ PASS$" "$log" || true)
    if [ "$expected" -eq 0 ] || [ "$count" -ne "$expected" ]; then status=1; fi
    grep -q ' 0 fail' "$log" || status=1
  fi
  if [ "$status" = 0 ]; then
    printf 'PUBLISHERS row=%s publisher=%s PASS exit=0\n' "$row" "$publisher"
  else
    printf 'PUBLISHERS row=%s publisher=%s FAIL exit=%s verdict=%s log=%s\n' "$row" "$publisher" "$command_status" "$status" "$log"
    failed=1
  fi
}
daemon_driver() {
  (cd "$root/packages/daemon" && go_low test -tags e2e -count=1 -timeout=10m -v \
    -run '^TestRolePublishersLive$' ./internal/daemon/)
}
teller_driver() {
  (cd "$root/packages/pi-legion" && bun test --preload @legion/test-fixtures/row-deadline --timeout 600000 \
    ./scripts/role-publishers-live.e2e.ts)
}
reminder_driver() {
  (cd "$root/packages/pi-shared" && bun test --preload @legion/test-fixtures/row-deadline --timeout 600000 \
    ./scripts/role-publishers-live.e2e.ts)
}
# Row b runs last: its first case seals the listener's stream, which no later
# case can unseal (rpControl.begin in role_publishers_live_test.go), and each of
# its cases claims a role its holder already holds since row e's /release.
for row in a c d e b; do
  export ROLE_PUBLISH_ROW=$row
  run_driver "$row" daemon "$evidence/daemon-$row.log" daemon_driver
  run_driver "$row" stall-teller "$evidence/teller-$row.log" teller_driver
  run_driver "$row" phase-reminder "$evidence/reminder-$row.log" reminder_driver
done

# B2, B3, B4 and B5 are the historical-404 contract proof beside the live rows.
unit_status=0
(cd "$root/packages/pi-legion" && bun test --preload @legion/test-fixtures/row-deadline --timeout 600000 src/stall-teller.test.ts \
  --test-name-pattern 'a 4xx refusal is final, and only a failure no rule decides is sent again') 2>&1 | tee "$evidence/teller-unit.log"
unit_status=${PIPESTATUS[0]}
[ "$unit_status" = 0 ] && grep -q ' 1 pass' "$evidence/teller-unit.log" && grep -q ' 0 fail' "$evidence/teller-unit.log" || failed=1
(cd "$root/packages/pi-shared" && bun test --preload @legion/test-fixtures/row-deadline --timeout 600000 src/phase-reminder.test.ts \
  --test-name-pattern 'is published again by the run|refuses with a final 4xx is not published again') 2>&1 | tee "$evidence/reminder-unit.log"
unit_status=${PIPESTATUS[0]}
[ "$unit_status" = 0 ] && grep -q ' 3 pass' "$evidence/reminder-unit.log" && grep -q ' 0 fail' "$evidence/reminder-unit.log" || failed=1

curl --max-time 10 -fsS -X POST "$control_url/stop" >/dev/null || failed=1
control_status=0
wait "$control_pid" || control_status=$?
[ "$control_status" = 0 ] || failed=1
note "control exit=$control_status; evidence $evidence"
[ "$failed" = 0 ]
