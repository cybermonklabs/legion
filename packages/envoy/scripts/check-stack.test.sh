#!/usr/bin/env bash
# packages/envoy/scripts/check-stack.test.sh
#
# Proves, with no stack, no broker build and no Postgres, how lib/check-stack.sh starts the stack
# and a broker of its own, the helpers proxy-chain-check.sh sources:
#   (a) start_extra_broker gives the broker exactly the stack broker's environment and the
#       overrides it names, copied from a stand-in stack broker whose BROKER_DATABASE_URL holds a
#       password, and that password is in no process's arguments: not the broker's own, and not
#       those of any env the start ran, which a recording env first on PATH would show (env -i
#       once carried every setting there);
#   (b) a stack broker whose environment holds SHELLOPTS and BASHOPTS, bash's own readonly
#       variables, still gives an extra broker that starts, holding neither;
#   (c) stack_start passes its options to dev-airlock.sh and reads its banner: every export, each
#       broker's API and proxy address, pid and log, and the broker binary;
#   (d) proxy-chain-check.sh sources lib/check-stack.sh and defines none of its six functions
#       itself, so a copy that comes back is caught here;
#   (e) log_records returns the complete JSON lines of its named message alone, omits malformed
#       lines and answers one empty array for a missing log.
# The lib is sourced into this shell and its functions run here. lib/exec-env.sh, which it starts
# each broker through, has a harness of its own: exec-env.test.sh. Needs bash, jq and Linux's
# /proc.
set -euo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/check-stack-test.XXXXXX")"
stand_in=""
trap '[[ -z "$stand_in" ]] || kill "$stand_in" 2>/dev/null || true; rm -rf "$work"' EXIT
failed=0
check() { # <label> <command>...
  local label="$1"
  shift
  if "$@"; then
    printf 'PASS: %s\n' "$label"
  else
    printf 'FAIL: %s\n' "$label"
    failed=$((failed + 1))
  fi
}

# shellcheck source-path=SCRIPTDIR source=lib/exec-env.sh
. "$script_dir/lib/exec-env.sh"
CHECK_NAME=check-stack-test
# shellcheck source-path=SCRIPTDIR source=lib/check-stack.sh
. "$script_dir/lib/check-stack.sh"

# --- (e) log_records. ---
# log_records is the one JSON-lines reader every shared helper and proxy-chain check takes.
# A malformed line is ignored, and only the named message reaches its caller.
cat >"$work/log-records.log" <<'EOF'
{"message":"broker listening","addr":"127.0.0.1:1"}
not JSON
{"message":"watch","count":2}
EOF
log_records_filters() {
  local got
  got="$(log_records watch "$work/log-records.log")" || return 1
  jq -e 'length == 1 and .[0].count == 2' <<<"$got" >/dev/null
}
check "log_records reads the complete JSON lines of its named message alone" log_records_filters
log_records_missing_is_one_empty_array() {
  local got
  got="$(log_records watch "$work/no-such-log")"
  test "$got" = '[]'
}
check "log_records reads a missing log as one empty array" log_records_missing_is_one_empty_array

# --- (a) start_extra_broker, on a stand-in stack broker whose database URL holds a password. ---
mkdir -p "$work/bin"
real_env="$(command -v env)"
cat >"$work/bin/env" <<EOF
#!/usr/bin/env bash
printf 'env %s\n' "\$*" >>"$work/argv"
exec ${real_env} "\$@"
EOF
cat >"$work/broker" <<EOF
#!/usr/bin/env bash
tr '\0' ' ' </proc/\$\$/cmdline >"$work/broker-cmdline"
tr '\0' '\n' </proc/\$\$/environ | sed 's/=.*//' | sort >"$work/broker-environ"
echo '{"message":"broker listening","addr":"127.0.0.1:1"}'
echo '{"message":"airlock proxy listening","addr":"127.0.0.1:2"}'
exec sleep 60
EOF
chmod +x "$work/bin/env" "$work/broker"
# The stand-in's environment is exactly these three; the real env starts it, not the recording one.
"$real_env" -i PATH="$work/bin:/usr/bin:/bin" BROKER_DATABASE_URL='postgres://broker:not-a-secret@127.0.0.1:5999/db' \
  STAND_IN=1 sleep 60 &
stand_in=$!
# broker_env reads the stand-in's environment once it is sleep's, not env's before it execs sleep;
# a stand-in that is not sleep by the end of the wait ends the test, naming what it is.
stand_in_cmdline() { tr '\0' ' ' <"/proc/$stand_in/cmdline" 2>/dev/null; }
for _ in $(seq 1 50); do
  [[ "$(stand_in_cmdline)" == sleep* ]] && break
  sleep 0.1
done
[[ "$(stand_in_cmdline)" == sleep* ]] ||
  { printf 'FAIL: the stand-in broker is not sleep after 5 s: %s\n' "$(stand_in_cmdline)"; exit 1; }
# shellcheck disable=SC2034 # each is read by the lib's functions
BROKER_PIDS=("$stand_in") WORK_DIR="$work" BROKER_BIN="$work/broker" EXTRA_BROKER_PIDS=()
PATH="$work/bin:$PATH" start_extra_broker test BROKER_JUDGE_MODEL=
for pid in "${EXTRA_BROKER_PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
no_password_in_arguments() {
  [[ -s "$work/broker-cmdline" ]] && ! grep -q not-a-secret "$work/broker-cmdline" &&
    ! grep -qs not-a-secret "$work/argv"
}
check "the shared extra broker start puts the stack broker's password in no process's arguments" \
  no_password_in_arguments
if ! no_password_in_arguments; then cat "$work/argv" "$work/broker-cmdline" 2>/dev/null || true; fi
want_environ="$(printf '%s\n' BROKER_AIRLOCK_LISTEN_ADDR BROKER_DATABASE_URL BROKER_JUDGE_MODEL BROKER_LISTEN_ADDR BROKER_METRICS_LISTEN_ADDR PATH STAND_IN | sort)"
got_environ="$(cat "$work/broker-environ" 2>/dev/null || true)"
check "the shared extra broker start gives the broker exactly the stack broker's environment and its overrides" \
  test "$got_environ" = "$want_environ"
[[ "$got_environ" == "$want_environ" ]] || printf 'the broker had: %s\n' "$(tr '\n' ' ' <<<"$got_environ")"
check "the shared extra broker start answers the addresses, the log and the pid of the broker it started" \
  test "${EXTRA_API_ADDR:-} ${EXTRA_PROXY_ADDR:-} ${EXTRA_LOG:-} ${EXTRA_PID:-}" = "127.0.0.1:1 127.0.0.1:2 $work/broker-test.log ${EXTRA_BROKER_PIDS[0]:-none}"

# --- (b) A stack broker started from a shell that exported SHELLOPTS and BASHOPTS carries both,
# bash's own readonly variables; broker_env_of leaves them out of the copy, so the extra broker
# still starts, as env -i once started it. ---
"$real_env" -i PATH="$work/bin:/usr/bin:/bin" SHELLOPTS=braceexpand:hashall:interactive-comments \
  BASHOPTS=checkwinsize BROKER_DATABASE_URL='postgres://broker:not-a-secret@127.0.0.1:5999/db' sleep 60 &
shellopts_stand_in=$!
for _ in $(seq 1 50); do
  [[ "$(tr '\0' ' ' <"/proc/$shellopts_stand_in/cmdline" 2>/dev/null)" == sleep* ]] && break
  sleep 0.1
done
rm -f "$work/broker-environ"
shellopts_status=0
(
  # shellcheck disable=SC2034,SC2030 # start_extra_broker reads it, in this subshell alone
  BROKER_PIDS=("$shellopts_stand_in") EXTRA_BROKER_PIDS=()
  PATH="$work/bin:$PATH" start_extra_broker shellopts
  for pid in "${EXTRA_BROKER_PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
) >"$work/shellopts.out" 2>&1 || shellopts_status=$?
kill "$shellopts_stand_in" 2>/dev/null || true
shellopts_copied="$(grep -c -E '^(SHELLOPTS|BASHOPTS)$' "$work/broker-environ" 2>/dev/null || true)"
check "a stack broker whose environment holds an exported SHELLOPTS and BASHOPTS still gives a broker that starts, without either" \
  test "${shellopts_status}:${shellopts_copied}" = "0:0"
if [[ "${shellopts_status}:${shellopts_copied}" != "0:0" ]]; then
  printf 'the start exited %s and copied %s of the two; it said:\n' "$shellopts_status" "${shellopts_copied:-none}"
  cat "$work/shellopts.out" "$work/broker-shellopts.log" 2>/dev/null || true
fi

# --- (c) stack_start, on a stand-in dev-airlock.sh that prints the banner's shape: dev-broker.sh's
# export block, two brokers, the ready line and the airlock's own exports, then waits as the real
# one waits. ---
mkdir -p "$work/stack-scripts"
cat >"$work/stack-scripts/dev-airlock.sh" <<'EOF'
#!/usr/bin/env bash
printf 'options: %s\n' "$*" >"${0%/*}/options"
cat <<'BANNER'
  export DEV_BROKER_DIR=/stand-in/broker-dir
  export AIRLOCK_PROXY_URL=http://dev-broker-front:1
dev-airlock: ready.

  broker 1:            api 127.0.0.1:4001, proxy 127.0.0.1:5001, pid 101, log /stand in/broker-1.log
  broker 2:            api 127.0.0.1:4002, proxy 127.0.0.1:5002, pid 102, log /stand in/broker-2.log
  export AIRLOCK_PROXY_URL=http://127.0.0.1:13381
BANNER
exec sleep 60
EOF
# shellcheck disable=SC2034 # each is read by stack_start
SCRIPT_DIR="$work/stack-scripts" STACK_LOG="$work/stack.log"
stack_start --one-broker --judge-skip-checks
kill "$STACK_PID" 2>/dev/null || true
check "stack_start passes its options to dev-airlock.sh" \
  test "$(cat "$work/stack-scripts/options" 2>/dev/null)" = "options: --one-broker --judge-skip-checks"
# Each list is joined with "|" and counted, so a reader that split a log path at its space into two
# entries, which a join with spaces would read back unchanged, fails here.
# shellcheck disable=SC2031 # stack_start set BROKER_PIDS in this shell; (b)'s was its subshell's
stack_read="$(IFS='|'; echo "${#BROKER_API_ADDRS[@]} ${BROKER_API_ADDRS[*]}/${#BROKER_PROXY_ADDRS[@]} ${BROKER_PROXY_ADDRS[*]}/${#BROKER_PIDS[@]} ${BROKER_PIDS[*]}/${#BROKER_LOGS[@]} ${BROKER_LOGS[*]}/$BROKER_BIN")"
check "stack_start reads each broker's API and proxy address, pid and log, a log path with a space whole, and the broker binary" \
  test "$stack_read" = "2 127.0.0.1:4001|127.0.0.1:4002/2 127.0.0.1:5001|127.0.0.1:5002/2 101|102/2 /stand in/broker-1.log|/stand in/broker-2.log//stand-in/broker-dir/bin/broker"
[[ "$stack_read" == "2 127.0.0.1:4001|"* && "$stack_read" == *"/2 /stand in/broker-1.log|"* ]] || printf 'stack_start read: %s\n' "$stack_read"
check "stack_start evaluates every export, the airlock's last, so it wins where both name one" \
  test "${AIRLOCK_PROXY_URL:-}" = "http://127.0.0.1:13381"

# --- (d) The check that sources the lib keeps no copy of what it holds. ---
# shellcheck disable=SC2016 # the line as the script writes it, $SCRIPT_DIR unexpanded
check "proxy-chain-check.sh sources lib/check-stack.sh" \
  grep -qxF '. "$SCRIPT_DIR/lib/check-stack.sh"' "$script_dir/proxy-chain-check.sh"
copies="$(grep -cE '^(await|stack_start|broker_env|start_extra_broker|log_records|logged_addr)\(\) \{' "$script_dir/proxy-chain-check.sh" || true)"
check "proxy-chain-check.sh defines none of the lib's six functions itself" test "$copies" = 0

if [[ "$failed" -ne 0 ]]; then
  printf 'check-stack.test: %s failed\n' "$failed"
  exit 1
fi
echo 'check-stack.test: passed'
