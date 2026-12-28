#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
usage="usage: scripts/e2e/forward-count-control.sh [--control no-failure]"
control=""
while [ "$#" -gt 0 ]; do
  case $1 in
    --control)
      if [ "$#" -lt 2 ] || [[ -z $2 || $2 == --* ]]; then
        echo "$usage" >&2
        exit 2
      fi
      control=$2
      shift 2
      ;;
    --control=)
      echo "$usage" >&2
      exit 2
      ;;
    --control=*) control=${1#--control=} && shift ;;
    -h | --help)
      echo "$usage"
      exit 0
      ;;
    *)
      echo "$usage" >&2
      exit 2
      ;;
  esac
done
case $control in
  "" | no-failure) ;;
  *)
    echo "forward-count-control: no control is named $control" >&2
    echo "$usage" >&2
    exit 2
    ;;
esac

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
if [ -n "${FORWARD_COUNT_RUNFILE:-}" ]; then
  export FORWARD_COUNT_PROGRAM
  FORWARD_COUNT_PROGRAM=$(runfile "$FORWARD_COUNT_RUNFILE")
  [ -r "$FORWARD_COUNT_PROGRAM" ] || fail "no forward-count bundle at $FORWARD_COUNT_PROGRAM"
else
  require_dispatch_cli
  export FORWARD_COUNT_PROGRAM="$root/packages/pi-legion/scripts/forward-count/forward-count.ts"
fi

evidence=${FORWARD_COUNT_CONTROL_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-forward-count-evidence.XXXXXXXX")}
mkdir -p "$evidence"

driver_nats=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-forward-count-nats.XXXXXXXX")
driver_nats_pid=""
stop_driver_nats() {
  local status=$?
  if [ -n "$driver_nats_pid" ] && kill -0 "$driver_nats_pid" 2>/dev/null; then
    kill -TERM "$driver_nats_pid" 2>/dev/null || true
    wait "$driver_nats_pid" 2>/dev/null || true
  fi
  rm -rf "$driver_nats"
  exit "$status"
}
trap stop_driver_nats EXIT
begin "the driver's nats-server"
nats_version=v2.15.4 work=$driver_nats require_nats_server
driver_nats_log="$evidence/nats-driver.log"
: >"$driver_nats_log"
"$nats_bin" -js -a 127.0.0.1 -p -1 -m -1 -sd "$driver_nats/store" >>"$driver_nats_log" 2>&1 &
driver_nats_pid=$!
for _ in $(seq 1 120); do
  grep -q 'Server is ready' "$driver_nats_log" && break
  kill -0 "$driver_nats_pid" 2>/dev/null || fail "it exited at startup; see $driver_nats_log"
  sleep 0.5
done
grep -q 'Server is ready' "$driver_nats_log" || fail "it was not ready within 60s; see $driver_nats_log"
client_port=$(awk -F: '/Listening for client connections on/ {print $NF; exit}' "$driver_nats_log")
monitor_port=$(awk -F: '/Starting http monitor on/ {print $NF; exit}' "$driver_nats_log")
[ -n "$client_port" ] && [ -n "$monitor_port" ] || fail "its log names no client port or no monitoring port; see $driver_nats_log"
export LEGION_TEST_NATS_URL="nats://127.0.0.1:$client_port"
export LEGION_TEST_NATS_MONITOR_URL="http://127.0.0.1:$monitor_port"
export LEGION_E2E_NATS_BIN=$nats_bin
note "JetStream on $LEGION_TEST_NATS_URL, monitoring on $LEGION_TEST_NATS_MONITOR_URL, log $driver_nats_log"
pass

set +e
(
  set -e
  export FORWARD_COUNT_CONTROL="$control"
  live_daemon_proof 'forward count control' forward-count TestForwardCountControlEventsLive "$evidence" 50m
)
status=$?
set -e
if [ "$status" -ne 0 ]; then
  echo "FAIL the run: the driver exited $status; see $evidence/proof.log and $evidence/daemon.log" >&2
  exit "$status"
fi

count="$evidence/count"
readings="$root/packages/pi-legion/scripts/forward-count/control-readings.jsonl"

echo "== resolve"
if ! bun "$FORWARD_COUNT_PROGRAM" resolve --out "$count" --readings "$readings" \
  >"$evidence/resolve.log" 2>&1; then
  cat "$evidence/resolve.log" >&2
  echo "FAIL resolve: the count's resolve failed; see $evidence/resolve.log" >&2
  exit 1
fi
echo "ok resolve"

classification=exempt:ci
exempt=1
unexplained=0
if [ "$control" = no-failure ]; then
  classification=unexplained
  exempt=0
  unexplained=1
fi

summary="$count/summary-ACME.txt"
for line in "ACME-1 $classification" "exempt ci: $exempt" "unexplained: $unexplained" "against R23: 0"; do
  grep -qxF -- "$line" "$summary" || fail "the summary holds no line '$line'; see $summary"
  echo "   $line"
done
echo "forward count control e2e: PASS (evidence: $evidence)"
