#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=packages/envoy/scripts/lib/rig-banner.sh
source "$SCRIPT_DIR/lib/rig-banner.sh"
LEASE_SECONDS=91
WAIT_SECONDS=$((3 * LEASE_SECONDS))
GRANT_TTL="30m"

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/dev-airlock-lease.XXXXXX")"
STACK_LOG="$WORK_DIR/stack.log"
STACK_PID=""

cleanup() {
  if [ -n "$STACK_PID" ] && kill -0 "$STACK_PID" 2>/dev/null; then
    kill "$STACK_PID" 2>/dev/null || true
    wait "$STACK_PID" 2>/dev/null || true
  fi
  echo "dev-airlock-lease: work directory kept at $WORK_DIR (rm -rf it once nothing reads it)" >&2
}
trap cleanup EXIT

digest() { printf '%s' "$1" | sha256sum | cut -c1-16; }
shape() { printf 'len=%d sha256=%s' "${#1}" "$(digest "$1")"; }

PASSED=0
FAILED=0
judge() {
  if [ "$1" = 0 ]; then
    PASSED=$((PASSED + 1))
    printf 'PASS: %s — %s\n' "$2" "$3"
  else
    FAILED=$((FAILED + 1))
    printf 'FAIL: %s — %s\n' "$2" "$3"
  fi
}

echo "dev-airlock-lease: starting the stack with BROKER_LEASE_SECONDS=$LEASE_SECONDS..." >&2
BROKER_LEASE_SECONDS="$LEASE_SECONDS" bash "$SCRIPT_DIR/dev-airlock.sh" --one-broker >"$STACK_LOG" 2>&1 &
STACK_PID=$!
ready=false
for _ in $(seq 1 1800); do
  if rig_banner_complete "$STACK_LOG" "${DEV_AIRLOCK_BANNER[@]}"; then
    ready=true
    break
  fi
  if ! kill -0 "$STACK_PID" 2>/dev/null; then
    break
  fi
  sleep 0.5
done
if [ "$ready" != true ]; then
  echo "dev-airlock-lease: the stack did not come up; see $STACK_LOG" >&2
  tail -n 20 "$STACK_LOG" >&2 || true
  exit 1
fi
rig_banner_export "$STACK_LOG" "${DEV_BROKER_BANNER[@]}"
rig_banner_export "$STACK_LOG" "${DEV_AIRLOCK_BANNER[@]}"
echo "dev-airlock-lease: the stack is up (work directory $AIRLOCK_DIR)" >&2

session_field() { agent-secrets whoami | jq -r --arg f "$1" '.[$f] // ""'; }
seconds_until() { echo $(($(date -u -d "$1" +%s) - $(date -u +%s))); }

first_enrollment="$(session_field enrollment_id)"
first_lease="$(session_field lease_expires_at)"
first_left="$(seconds_until "$first_lease")"
judge "$([ -n "$first_lease" ] && [ "$first_left" -le "$LEASE_SECONDS" ] && echo 0 || echo 1)" \
  "the broker gave the session the short lease" \
  "session $first_enrollment's lease ends at $first_lease, $first_left seconds from now, against BROKER_LEASE_SECONDS=$LEASE_SECONDS"

request="$(agent-secrets request AIRLOCK_DEMO_TOKEN --ttl "$GRANT_TTL" --json)"
grant_id="$(printf '%s' "$request" | jq -r '.grant_id // ""')"
if [ -z "$grant_id" ]; then
  echo "dev-airlock-lease: the request was not granted: $(printf '%s' "$request" | jq -r .state)" >&2
  exit 1
fi
values_url="$AGENT_SECRETS_URL/v1/grants/$grant_id/values"
release="$(curl -sS -X POST -H "Proof: $(agent-secrets sign --method POST --url "$values_url")" "$values_url")"
placeholder="$(printf '%s' "$release" | jq -r '.airlock.names.AIRLOCK_DEMO_TOKEN.value // ""')"
proxy_password="$(printf '%s' "$release" | jq -r '.airlock.proxy_password // ""')"
if [ -z "$placeholder" ] || [ -z "$proxy_password" ]; then
  echo "dev-airlock-lease: the release of grant $grant_id carried no placeholder or no proxy password" >&2
  exit 1
fi
demo_value="$(jq -r '.secrets[] | select(.name | endswith("airlock-demo-token")) | .value' "$AIRLOCK_MEMORY_SECRETS_FILE")"

call_s() {
  local before status recorded
  before="$(curl -sS "$AIRLOCK_S_RECORDS" | jq 'length')"
  status="$(printf 'proxy = "http://agent-secrets:%s@%s"\nheader = "Authorization: Bearer %s"\n' \
      "$proxy_password" "${AIRLOCK_PROXY_URL#*://}" "$placeholder" |
    curl -sS -K - -o /dev/null -w '%{http_code}' --noproxy '' --cacert "$AIRLOCK_CA_CERT_FILE" \
      "$AIRLOCK_S_URL/ok" 2>&1 | tr '\n' ' ')" || true
  recorded="$(curl -sS "$AIRLOCK_S_RECORDS" | jq -r --argjson n "$before" '.[$n:] | map(.header.Authorization // [] | .[0]) | .[0] // ""')"
  CALL_STATUS="$status"
  CALL_AUTHORIZATION="$recorded"
}

call_s
judge "$([ "$CALL_STATUS" = 200 ] && [ "$CALL_AUTHORIZATION" = "Bearer $demo_value" ] && echo 0 || echo 1)" \
  "the first call reaches S with the real value" \
  "it answered $CALL_STATUS, and S recorded an Authorization of $(shape "$CALL_AUTHORIZATION") against Bearer and the stored value, $(shape "Bearer $demo_value")"

echo "dev-airlock-lease: holding grant $grant_id for $WAIT_SECONDS seconds, three leases..." >&2
sleep "$WAIT_SECONDS"

call_s
judge "$([ "$CALL_STATUS" = 200 ] && [ "$CALL_AUTHORIZATION" = "Bearer $demo_value" ] && echo 0 || echo 1)" \
  "the call three leases later reaches S with the real value" \
  "it answered $CALL_STATUS, and S recorded an Authorization of $(shape "$CALL_AUTHORIZATION") against Bearer and the stored value, $(shape "Bearer $demo_value")"

last_enrollment="$(session_field enrollment_id 2>/dev/null || true)"
last_lease="$(session_field lease_expires_at 2>/dev/null || true)"
judge "$([ -n "$last_lease" ] && [ "$last_enrollment" = "$first_enrollment" ] && [ "$(date -u -d "$last_lease" +%s)" -gt "$(date -u -d "$first_lease" +%s)" ] && echo 0 || echo 1)" \
  "the session is still the one the stack enrolled, and its lease ends later than its first" \
  "the session is ${last_enrollment:-none} against $first_enrollment, and its lease ends at ${last_lease:-no time, the broker answered no session} against $first_lease"

if [ "$FAILED" -ne 0 ]; then
  echo "dev-airlock-lease: failed ($FAILED of $((PASSED + FAILED)))"
  exit 1
fi
echo "dev-airlock-lease: passed"
