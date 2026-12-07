#!/usr/bin/env bash
# Run in a builds Job with a pgvector PostgreSQL sidecar, never in an issue pod.
# Dependencies: bash, go, bun, nats-server (or Go module download access), curl,
# jq, flock, python3 and GNU coreutils. All services bind kernel-chosen loopback
# ports. LEGION_TEST_PG_DSN must name a disposable loopback test server with
# permission to create and drop databases; never use the live sessions database.
# ROLE_PUBLISH_WORK optionally names a scratch directory to retain all evidence.
set -uo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
work=${ROLE_PUBLISH_WORK:-$(mktemp -d "${TMPDIR:?set TMPDIR to a scratch volume}/role-publishers.XXXXXX")}
evidence=$work/evidence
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

: "${LEGION_TEST_PG_DSN:?set LEGION_TEST_PG_DSN to the Job test PostgreSQL sidecar}"
for tool in go bun curl jq flock python3; do
  command -v "$tool" >/dev/null || fail "$tool is required"
done
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops its test databases" || fail "$db_host"
pids=()
cleanup() {
  local pid
  for pid in "${pids[@]}"; do stop_pid "$pid"; done
  # Scratch and logs are deliberately retained. Remove only this run's exact
  # ROLE_PUBLISH_WORK path after collecting its evidence.
}
trap cleanup EXIT

go_lock=${ROLE_PUBLISH_GO_LOCK:-$work/go.lock}
go_low() {
  local subcommand=$1
  shift
  flock "$go_lock" env GOGC=20 GOMAXPROCS=2 go "$subcommand" -p 1 \
    '-gcflags=all=-N -l -dwarf=false' -ldflags='-w -s' "$@"
}
(cd "$root" && bun install --frozen-lockfile) || fail "install the checkout's Bun dependencies"

note "building this checkout's listener and e2e control/daemon driver"
(cd "$root/packages/envoy" && go_low build -o "$work/bin/listener" ./cmd/listener/) || fail "listener build"
(cd "$root/packages/daemon" && go_low test -tags e2e -c -o "$work/bin/publishers.test" ./internal/daemon/) || fail "e2e driver build"
nats_bin=${ROLE_PUBLISH_NATS_BIN:-}
if [ -z "$nats_bin" ]; then
  version=$(cd "$root/packages/envoy" && go list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2) || fail "read the checkout's NATS version"
  (cd "$work" && GOBIN="$work/bin" go_low install "github.com/nats-io/nats-server/v2@$version") || fail "build nats-server $version"
  nats_bin=$work/bin/nats-server
fi

routes=
for i in 1 2 3; do
  name=nats$i
  cat >"$work/$name.conf" <<EOF
server_name: role-publishers-$i
listen: 127.0.0.1:-1
http: 127.0.0.1:-1
jetstream { store_dir: "$work/$name" }
cluster { name: role-publishers, listen: 127.0.0.1:-1, routes: [ $routes ] }
authorization {
  no_auth_user: publisher
  users: [{user: publisher, permissions: {publish: {deny: ["notifications.agent.role_publish_denied"]}}}]
}
EOF
  start_process "$name" "$nats_bin" -c "$work/$name.conf"
  pid_var=${name}_pid
  pids+=("${!pid_var}")
  until_true 60 "$name to bind its client port" report_port "$evidence/logs/$name.log" 'Listening for client connections on [^ ]*:'
  client_port=$(report_port "$evidence/logs/$name.log" 'Listening for client connections on [^ ]*:') || fail "read $name client port"
  until_true 60 "$name to bind its route port" report_port "$evidence/logs/$name.log" 'Listening for route connections on [^ ]*:'
  route_port=$(report_port "$evidence/logs/$name.log" 'Listening for route connections on [^ ]*:') || fail "read $name route port"
  if [ "$i" = 1 ]; then
    nats_url=nats://127.0.0.1:$client_port
    routes="nats-route://127.0.0.1:$route_port"
  fi
done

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
for row in a b c d e; do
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
