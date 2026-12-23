#!/usr/bin/env bash
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly check="${project_root}/packages/envoy/scripts/callout-check.sh"
temporary_dir="$(mktemp -d "${TMPDIR:-/tmp}/callout-check-test.XXXXXX")"
readonly temporary_dir
readonly fake_bin_dir="${temporary_dir}/bin"
readonly control_dir="${temporary_dir}/control"
mkdir -p "$fake_bin_dir" "$control_dir"

broker_stand_in=""
cleanup() {
  if [ -n "$broker_stand_in" ] && kill -0 "$broker_stand_in" 2>/dev/null; then
    kill "$broker_stand_in" 2>/dev/null || true
  fi
  rm -rf "$temporary_dir"
}
trap cleanup EXIT

readonly stack_broker="http://127.0.0.1:7001"
readonly session="example-worker-session"

fake() {
  { printf '#!/usr/bin/env bash\ncontrol=%q\n' "$control_dir" && cat; } >"${fake_bin_dir}/$1"
  chmod +x "${fake_bin_dir}/$1"
}

fake date <<'EOF'
if [ "$#" -ne 1 ] || [ "$1" != +%s%N ]; then
  echo "fake date: called as date $*; callout-check.sh reads time only as date +%s%N" >&2
  exit 2
fi
read -r now <"$control/clock"
echo "${now}000000"
EOF
fake tick <<'EOF'
read -r now <"$control/clock"
printf '%s' "$((now + $1))" >"$control/clock"
EOF

fake hub-state <<'EOF'
read -r broker <"$control/second-broker"
state=""
{ read -r _ _ state _ <"/proc/$broker/stat"; } 2>/dev/null
if [ -n "$state" ] && [ "$state" != Z ]; then
  echo alive
  exit 0
fi
read -r now <"$control/clock"
if [ ! -e "$control/dead-at.$broker" ]; then
  printf '%s' "$now" >"$control/dead-at.$broker"
fi
read -r dead_at <"$control/dead-at.$broker"
read -r drop_ms <"$control/drop-ms"
if [ -e "$control/no-drop" ] || [ $((now - dead_at)) -lt "$drop_ms" ]; then
  echo listed
else
  echo dropped
fi
EOF

fake natsprobe <<'EOF'
subject="" none=false
while [ "$#" -gt 0 ]; do
  case "$1" in
    --subscribe) subject="$2"; shift 2 ;;
    --no-credential) none=true; shift ;;
    *) shift ;;
  esac
done
[ -e "$control/silent" ] && exit 1
state="$(hub-state)"
if [ -e "$control/slow" ] && [ "$state" != alive ]; then
  tick 2500
  state="$(hub-state)"
fi
if [ "$state" = listed ]; then
  tick 2000
  echo "not admitted: Authorization Violation"
  exit 4
fi
tick 50
read -r stack_broker <"$control/stack-broker"
if [ "$none" = true ] || [ "${AGENT_SECRETS_URL:-}" != "$stack_broker" ]; then
  if [ -e "$control/other-words" ]; then
    echo "not admitted: nats: no servers available for connection"
  else
    echo "not admitted: Authorization Violation"
  fi
  exit 4
fi
echo "connected as session/${AGENT_SECRETS_SESSION:-}"
if [ "$subject" = "notifications.envoy.deliver.${AGENT_SECRETS_SESSION:-}" ] || [ -e "$control/grant-all" ]; then
  echo "served $subject"
  exit 0
fi
echo "refused: Permissions Violation for Subscription to \"$subject\""
exit 3
EOF

fake curl <<'EOF'
tick 20
if [ -e "$control/no-connections" ]; then
  echo '{"connections": []}'
  exit 0
fi
state="$(hub-state)"
if [ "$state" != alive ]; then
  [ -e "$control/connz-down-after-kill" ] && exit 7
  if [ -e "$control/connz-down-late" ]; then
    [ -e "$control/read-after-kill" ] && exit 7
    : >"$control/read-after-kill"
  fi
fi
callouts=2
[ -e "$control/one-broker" ] && callouts=1
[ "$state" = dropped ] && callouts=$((callouts - 1))
entries='{"name": "dispatch", "authorized_user": "dispatch/dev-stack-dispatch"}, {"name": "listener", "authorized_user": "listener/dev-stack-test"}, {"authorized_user": "UNNAMED"}'
callout_name="envoy-broker-callout"
[ -e "$control/built-names" ] && callout_name="envoy-broker-callout legion@0123456789abcdef0123456789abcdef01234567"
for _ in $(seq 1 "$callouts"); do
  entries="$entries"', {"name": "'"$callout_name"'", "authorized_user": "UAUTHSERVICE"}'
done
echo "{\"connections\": [$entries]}"
EOF
printf '%s' "$stack_broker" >"${control_dir}/stack-broker"
printf '300' >"${control_dir}/drop-ms"
: >"${temporary_dir}/exchange-token"

fail() {
  echo "FAIL: $*" >&2
  if [ -n "${output:-}" ]; then
    printf 'the check printed:\n%s\n' "$output" >&2
  fi
  exit 1
}

prepare_case() {
  local name
  for name in grant-all no-connections silent slow other-words no-drop connz-down-after-kill connz-down-late read-after-kill one-broker built-names; do
    rm -f "${control_dir}/${name}"
  done
  if [ "${CALLOUT_CHECK_GRANT_ALL:-}" = 1 ]; then
    : >"${control_dir}/grant-all"
  fi
  for name in "$@"; do
    : >"${control_dir}/${name}"
  done
  printf '1700000000000' >"${control_dir}/clock"
  if [ -n "$broker_stand_in" ] && kill -0 "$broker_stand_in" 2>/dev/null; then
    kill "$broker_stand_in" 2>/dev/null || true
  fi
  sleep 600 &
  broker_stand_in=$!
  disown "$broker_stand_in"
  printf '%s' "$broker_stand_in" >"${control_dir}/second-broker"
}

output=""
status=0
run_check() {
  prepare_case "$@"
  status=0
  output="$(env PATH="${fake_bin_dir}:${PATH}" TMPDIR="$temporary_dir" \
    CALLOUT_CHECK_POLL_SECONDS=0 \
    DEV_STACK_CALLOUT=1 \
    AGENT_SECRETS_URL="$stack_broker" \
    NATS_URLS="nats://127.0.0.1:7002" \
    DEV_STACK_EXCHANGE_TOKEN_FILE="${temporary_dir}/exchange-token" \
    DEV_STACK_EXCHANGE_SESSION="$session" \
    DEV_STACK_BROKER_PIDS="1 $broker_stand_in" \
    DEV_STACK_NATS_MONITOR_URL="http://127.0.0.1:7003" \
    bash "$check" 2>&1)" || status=$?
}
line() { printf '%s\n' "$output" | sed -n "${1}p"; }

run_check
want=(
  "PASS a session subscribes its own delivery channel"
  "PASS a session is refused another session's delivery channel: Permissions Violation for Subscription to \"notifications.envoy.deliver.${session}-other\""
  "PASS a connection with no credential is refused: Authorization Violation"
  "PASS a token another broker issued is refused: Authorization Violation"
  "PASS the listener is connected by its service token: the hub lists a connection authorized as listener/dev-stack-test"
)
for index in "${!want[@]}"; do
  [ "$(line $((index + 1)))" = "${want[$index]}" ] || fail "line $((index + 1)) is '$(line $((index + 1)))', want '${want[$index]}'"
done
line6="$(line 6)"
[[ "$line6" =~ ^"PASS one broker killed and a new session admitted within 2 s: the hub dropped the killed broker's connection after "([0-9]+)" ms; three sessions, the slowest "([0-9]+)" ms, the first counted from the kill"$ ]] ||
  fail "line 6 is '$line6'"
[ "${BASH_REMATCH[1]}" -ge 300 ] && [ "${BASH_REMATCH[2]}" -ge "${BASH_REMATCH[1]}" ] ||
  fail "line 6 has the hub drop the killed broker's connection after ${BASH_REMATCH[1]} ms and its slowest session at ${BASH_REMATCH[2]} ms: the fake hub keeps that connection for 300 ms, so the check did not wait for the drop, or did not count the first session from the kill"
[ "$(line 7)" = "all 6 assertions passed" ] && [ "$status" -eq 0 ] || fail "want 'all 6 assertions passed' and exit 0, got exit $status"
[ "$("${fake_bin_dir}/hub-state")" != alive ] || fail "the check did not kill the second broker $broker_stand_in"
echo "PASS: a hub that answers as the auth service does passes all six lines, the second broker is killed, and no session is opened before the hub drops its connection"

CALLOUT_CHECK_GRANT_ALL=1 run_check
[ "$(line 2)" = "FAIL a session is refused another session's delivery channel: it was served notifications.envoy.deliver.${session}-other" ] ||
  fail "with CALLOUT_CHECK_GRANT_ALL=1 line 2 is '$(line 2)'"
[ "$status" -eq 1 ] && [ "$(line 7)" = "1 of 6 assertions failed" ] || fail "with CALLOUT_CHECK_GRANT_ALL=1: exit $status, last line '$(line 7)'"
echo "PASS: CALLOUT_CHECK_GRANT_ALL=1 FAILs line 2, naming the channel it was served, and the run exits 1"

run_check no-connections
[[ "$(line 5)" == "UNKNOWN the listener is connected by its service token: "*"named no connection" ]] || fail "an empty connection list: line 5 is '$(line 5)'"
[ "$status" -eq 1 ] || fail "an empty connection list: exit $status"
echo "PASS: a hub whose connection list names nothing reads UNKNOWN on line 5 and fails the run"

run_check silent
[[ "$(line 1)" == "UNKNOWN a session subscribes its own delivery channel: natsprobe printed nothing"* ]] || fail "a silent probe: line 1 is '$(line 1)'"
[ "$status" -eq 1 ] || fail "a silent probe: exit $status"
echo "PASS: a probe that prints nothing reads UNKNOWN and fails the run"

run_check slow
[[ "$(line 6)" == "FAIL one broker killed and a new session admitted within 2 s: attempt 1 took "*" ms" ]] || fail "a slow admission: line 6 is '$(line 6)'"
[ "$status" -eq 1 ] || fail "a slow admission: exit $status"
echo "PASS: an admission slower than 2 s after the kill FAILs line 6"

status=0
output="$(env PATH="${fake_bin_dir}:${PATH}" TMPDIR="$temporary_dir" DEV_STACK_CALLOUT=1 \
  AGENT_SECRETS_URL="$stack_broker" NATS_URLS="nats://127.0.0.1:7002" \
  DEV_STACK_EXCHANGE_TOKEN_FILE="${temporary_dir}/exchange-token" DEV_STACK_EXCHANGE_SESSION="$session" \
  DEV_STACK_BROKER_PIDS="1 2" bash "$check" 2>&1)" || status=$?
[ "$status" -eq 2 ] && [[ "$output" == *"DEV_STACK_NATS_MONITOR_URL is not set"* ]] ||
  fail "a stack without DEV_STACK_NATS_MONITOR_URL: exit $status"
echo "PASS: an exported stack missing DEV_STACK_NATS_MONITOR_URL is refused with exit 2, naming it"

run_check no-drop
[ "$(line 6)" = "FAIL one broker killed and a new session admitted within 2 s: the hub still listed 2 connections named envoy-broker-callout 2000 ms after the kill" ] ||
  fail "a hub that never drops the killed broker's connection: line 6 is '$(line 6)'"
[ "$status" -eq 1 ] || fail "a hub that never drops the killed broker's connection: exit $status"
echo "PASS: a hub that never drops the killed broker's connection FAILs line 6"

run_check connz-down-after-kill
[ "$(line 6)" = "UNKNOWN one broker killed and a new session admitted within 2 s: the hub's connection list (http://127.0.0.1:7003/connz) could not be read after the kill" ] ||
  fail "a connection list unreadable after the kill: line 6 is '$(line 6)'"
[ "$status" -eq 1 ] || fail "a connection list unreadable after the kill: exit $status"
echo "PASS: a connection list that cannot be read after the kill reads UNKNOWN on line 6 and fails the run"

run_check one-broker
[ "$(line 6)" = "UNKNOWN one broker killed and a new session admitted within 2 s: the hub lists 1 connection named envoy-broker-callout before the kill, not one for each of the two brokers" ] ||
  fail "one auth service connection before the kill: line 6 is '$(line 6)'"
[ "$status" -eq 1 ] || fail "one auth service connection before the kill: exit $status"
[ "$("${fake_bin_dir}/hub-state")" = alive ] || fail "with one auth service connection listed the check killed the second broker anyway"
echo "PASS: a hub listing one auth service connection before the kill reads UNKNOWN on line 6, and nothing is killed"

run_check no-drop connz-down-late
[ "$(line 6)" = "FAIL one broker killed and a new session admitted within 2 s: the hub still listed 2 connections named envoy-broker-callout 2000 ms after the kill" ] ||
  fail "a list read once after the kill and then unreadable: line 6 is '$(line 6)'"
[ "$status" -eq 1 ] || fail "a list read once after the kill and then unreadable: exit $status"
echo "PASS: a list read once after the kill and then unreadable FAILs line 6 with the count it last read"

run_check other-words
[[ "$(line 3)" == "FAIL a connection with no credential is refused: natsprobe exit 4: not admitted: nats: no servers available for connection" ]] ||
  fail "a probe not admitted in other words: line 3 is '$(line 3)'"
[[ "$(line 4)" == "FAIL a token another broker issued is refused: natsprobe exit 4: not admitted: nats: no servers available for connection" ]] ||
  fail "a probe not admitted in other words: line 4 is '$(line 4)'"
[ "$status" -eq 1 ] || fail "a probe not admitted in other words: exit $status"
echo "PASS: a probe not admitted in words that are not the server's FAILs lines 3 and 4"

started="${temporary_dir}/started"
stack_dir="${temporary_dir}/a dev-stack's dir"
mkdir -p "$started/lib" "$stack_dir"
cp "$check" "${started}/callout-check.sh"
cp "${check%/*}/lib/rig-banner.sh" "${started}/lib/rig-banner.sh"
ln -s "$fake_bin_dir" "${stack_dir}/bin"
: >"${stack_dir}/exchange-token"
prepare_case
ahead="${started}/an export ahead of the banner ran"
after="${started}/an export after the banner ran"
# shellcheck disable=SC2016 # the decoy lines hold a literal $(...), which only a reader's eval runs
printf '  export DECOY_AHEAD=$(: >%s)\n' "$(printf %q "$ahead")" >"${started}/ahead"
# shellcheck disable=SC2016
printf '  export DECOY_AFTER=$(: >%s)\n' "$(printf %q "$after")" >"${started}/after"
cat >"${started}/banner" <<EOF

dev-stack: ready.

  export PATH=$(printf %q "${stack_dir}/bin"):\$PATH
  export AGENT_SECRETS_URL=$stack_broker
  export NATS_URLS=nats://127.0.0.1:7002
  export DEV_STACK_DIR=$(printf %q "$stack_dir")
  export DEV_STACK_EXCHANGE_TOKEN_FILE=$(printf %q "${stack_dir}/exchange-token")
  export DEV_STACK_CALLOUT=1
  export DEV_STACK_EXCHANGE_SESSION=$session
  export DEV_STACK_BROKER_PIDS="1 $broker_stand_in"
  export DEV_STACK_NATS_MONITOR_URL=http://127.0.0.1:7003

  export AGENT_SECRETS_SESSION=<this process's own session name>

  Press Ctrl-C to stop every process and drop both databases.
EOF
{
  printf '#!/usr/bin/env bash\n'
  printf 'trap %q TERM\n' ": >$(printf %q "${started}/stopped"); exit 0"
  printf 'cat %q %q %q\n' "${started}/ahead" "${started}/banner" "${started}/after"
  printf 'while :; do sleep 0.1; done\n'
} >"${started}/dev-stack.sh"
status=0
output="$(env -u DEV_STACK_CALLOUT -u AGENT_SECRETS_URL -u NATS_URLS -u DEV_STACK_EXCHANGE_TOKEN_FILE \
  -u DEV_STACK_EXCHANGE_SESSION -u DEV_STACK_BROKER_PIDS -u DEV_STACK_NATS_MONITOR_URL \
  TMPDIR="$temporary_dir" bash "${started}/callout-check.sh" 2>"${started}/stderr")" || status=$?
[ ! -e "$ahead" ] || fail "a stack the check starts: a line of the stack's output ahead of its banner was evaluated"
[ ! -e "$after" ] || fail "a stack the check starts: a line of the stack's output after its banner was evaluated"
for index in "${!want[@]}"; do
  [ "$(line $((index + 1)))" = "${want[$index]}" ] ||
    fail "a stack the check starts: line $((index + 1)) is '$(line $((index + 1)))', want '${want[$index]}'; it said: $(cat "${started}/stderr")"
done
[[ "$(line 6)" == "PASS one broker killed and a new session admitted within 2 s: "* ]] || fail "a stack the check starts: line 6 is '$(line 6)'"
[ "$(line 7)" = "all 6 assertions passed" ] && [ "$status" -eq 0 ] ||
  fail "a stack the check starts: want 'all 6 assertions passed' and exit 0, got exit $status; it said: $(cat "${started}/stderr")"
[ -e "${started}/stopped" ] || fail "the check did not stop the stack it started"
echo "PASS: with nothing exported the check starts the stack, reads its banner's own block, each path printed through printf %q as a shell reads it, runs no export line of the log outside it, passes all six lines and stops the stack"

faked="${started}/an export of a fake banner block ran"
rm -f "${started}/stopped"
{
  printf '\n%s\n\n' "dev-stack: ready."
  # shellcheck disable=SC2016 # a literal $(...), which only a reader's eval runs
  printf '  export DEV_STACK_EXCHANGE_SESSION=$(: >%s)\n' "$(printf %q "$faked")"
  printf '\n%s\n' "  Press Ctrl-C to stop every process and drop both databases."
} >"${started}/fake-block"
{
  printf '#!/usr/bin/env bash\nset -e\n'
  printf 'trap %q TERM\n' ": >$(printf %q "${started}/stopped"); exit 0"
  printf 'log="$(readlink "/proc/$$/fd/1")"\n'
  printf 'cat %q %q >"$log.staged"\n' "${started}/fake-block" "${started}/banner"
  printf 'mv "$log.staged" "$log"\n'
  printf 'while :; do sleep 0.1; done\n'
} >"${started}/dev-stack.sh"
prepare_case
status=0
output="$(env -u DEV_STACK_CALLOUT -u AGENT_SECRETS_URL -u NATS_URLS -u DEV_STACK_EXCHANGE_TOKEN_FILE \
  -u DEV_STACK_EXCHANGE_SESSION -u DEV_STACK_BROKER_PIDS -u DEV_STACK_NATS_MONITOR_URL \
  TMPDIR="$temporary_dir" bash "${started}/callout-check.sh" 2>"${started}/stderr")" || status=$?
[ ! -e "$faked" ] || fail "a stack whose log holds a fake banner block: a line of the fake block was evaluated"
[ "$status" -eq 2 ] || fail "a stack whose log holds a fake banner block: exit $status, want 2; it said: $(cat "${started}/stderr")"
grep -qF "holds the line 'dev-stack: ready.' more than once" "${started}/stderr" ||
  fail "a stack whose log holds a fake banner block: the refusal does not name the twice-printed line; it said: $(cat "${started}/stderr")"
[ -z "$output" ] || fail "a stack whose log holds a fake banner block: the check ran its assertions: $output"
[ -e "${started}/stopped" ] || fail "a stack whose log holds a fake banner block: the check did not stop the stack it started"
echo "PASS: a stack whose log holds a whole fake banner block ahead of the real one is refused by name, nothing of either block read or run, exit 2, the stack stopped"

url_copy="${temporary_dir}/url-check"
mkdir -p "$url_copy/lib"
cp "$check" "$url_copy/callout-check.sh"
cp "${check%/*}/lib/rig-banner.sh" "$url_copy/lib/rig-banner.sh"
cat >"$url_copy/dev-stack.sh" <<'EOF'
printf '%s\n' "$*" >"$(dirname "$0")/args"
printf '%s\n' "${LEGION_TEST_PG_DSN-unset}" >"$(dirname "$0")/dsn"
exit 1
EOF
readonly secret_url='postgres://tester:not-a-secret%40canary@127.0.0.1:5999/postgres?sslmode=disable'
url_case() {
  local label="$1" got_args got_dsn
  shift
  rm -f "$url_copy/args" "$url_copy/dsn"
  output=""
  status=0
  DEV_STACK_CALLOUT='' TMPDIR="$temporary_dir" bash "$url_copy/callout-check.sh" "$@" >/dev/null 2>&1 || status=$?
  got_args="$(cat "$url_copy/args" 2>/dev/null || true)"
  got_dsn="$(cat "$url_copy/dsn" 2>/dev/null || true)"
  if [ "$status" -ne 2 ] || [ "$got_args" != "--callout --binaries /nowhere" ] || [ "$got_dsn" != "$secret_url" ]; then
    fail "${label}: dev-stack.sh was started with arguments '${got_args}' and LEGION_TEST_PG_DSN '${got_dsn}' (exit ${status}); want '--callout --binaries /nowhere' and the URL"
  fi
}
url_case "--database-url <url>" --database-url "$secret_url" --binaries /nowhere
url_case "--database-url=<url>" "--database-url=$secret_url" --binaries /nowhere
echo "PASS: a --database-url reaches dev-stack.sh as LEGION_TEST_PG_DSN in either spelling, and no argument of dev-stack.sh holds it"

run_check built-names
[[ "$(line 6)" =~ ^"PASS one broker killed and a new session admitted within 2 s: the hub dropped the killed broker's connection after "[0-9]+" ms" ]] ||
  fail "brokers that name their build: line 6 is '$(line 6)'"
[ "$(line 7)" = "all 6 assertions passed" ] && [ "$status" -eq 0 ] || fail "brokers that name their build: exit $status, last line '$(line 7)'"
echo "PASS: brokers whose connections name their build after envoy-broker-callout pass line 6"
