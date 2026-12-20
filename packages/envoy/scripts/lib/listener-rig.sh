# shellcheck shell=bash disable=SC2034,SC2154 # the sourcing script sets what these read and reads what they set
# packages/envoy/scripts/lib/listener-rig.sh
#
# The process helpers of the real-listener rig, which e2e-refill.sh and
# check-session-consumer-list.sh share: start and stop the NATS server (internal/testnats/cmd/natsd)
# and the listener under test, and the cleanup that stops whatever of a run still runs. Sourced,
# never run, after lib/nats-host.sh (claim_nats_host, release_nats_host). Five functions:
#
#   start_nats              starts natsd on the run's claimed address (nats_host), port and store,
#                           its log <run_dir>/nats-<n>.log for its n-th start, and returns once
#                           this server answers at the address it reports. The first start sets
#                           nats_url; a later one that reports another address fails.
#   stop_nats               ends NATS with SIGTERM, continuing it first if it was stopped.
#   start_listener [NAME=value...]
#                           starts the listener on PORT=listener_port, ENVOY_MACHINE_ID=e2e-refill
#                           and NATS_URLS=nats_url, with each NAME=value given after those (a value
#                           given for one of them replaces it), appending to
#                           <run_dir>/listener.log, and sets listener_log, listener_start_offset
#                           and listener_pid.
#   stop_listener           ends the listener with SIGTERM, and with SIGKILL after 40 seconds.
#   cleanup_rig RC PID...   continues and ends each PID that still runs, empties the store,
#                           releases the address claim and exits RC: the body of a script's
#                           EXIT/INT/TERM trap.
#
# What the caller sets before it starts NATS or the listener, and the lib only reads: say (its
# message function), natsd_binary, nats_host (claim_nats_host sets it), nats_port, nats_store_dir,
# listener_binary, listener_port and run_dir, the directory the next start writes its log into.
# Of these, cleanup_rig reads nats_store_dir itself and nats_host through release_nats_host, which
# lib/nats-host.sh sets to "" until a claim, so of these only nats_store_dir must be set before a
# trap that calls cleanup_rig is installed, beside the PIDs that trap passes it. What the lib reads
# and also sets, which the caller starts as given here, since a script that runs under set -u
# fails on a variable it never set: nats_url "" (start_nats sets it at the first start),
# nats_starts 0, nats_pid "" and listener_pid "". What the lib sets for the caller, reading no
# value the caller gave them: listener_log and listener_start_offset (start_listener), which the
# caller reads to follow this start's lines.
#
# Both processes run in a session of their own (setsid): a stopped process in the script's own
# process group can have the whole group hung up (an orphaned group with a stopped member gets
# SIGHUP), which would end the script the moment a scenario stops NATS or the listener.

# start_nats starts NATS on the rig's address, port and store, each start with a log of its own,
# and returns once this server, not another one holding the port, answers at the address it reports
# (e2e-local.sh's wait_for_nats). It refuses a logged host outside the claim before probing it.
# The first start sets nats_url to that address; a later one that reports any other fails, since
# every client of the run was told the first.
start_nats() {
  nats_starts=$((nats_starts + 1))
  local nats_log="${run_dir}/nats-${nats_starts}.log"
  : >"$nats_log"
  setsid "$natsd_binary" -a "$nats_host" -p "$nats_port" -store_dir "$nats_store_dir" >"$nats_log" 2>&1 &
  nats_pid=$!
  local deadline=$((SECONDS + 60)) banner address
  while ((SECONDS < deadline)); do
    if ! kill -0 "$nats_pid" 2>/dev/null; then
      say "ERR: the NATS server this script started ended before it was ready"
      cat "$nats_log" >&2
      return 1
    fi
    if grep -q 'Server is ready' "$nats_log"; then
      address="$(sed -n 's/.*Listening for client connections on \([^ ]*:[0-9][0-9]*\)$/\1/p' "$nats_log" | head -n1)"
      if [[ "${address%:*}" != "$nats_host" ]]; then
        say "ERR: NATS reported host ${address%:*}, not ${nats_host} claimed for this run"
        return 1
      fi
      banner="$(curl -s --max-time 1 "telnet://${address}" </dev/null 2>/dev/null || true)"
      if [[ "$banner" == 'INFO '* ]]; then
        if [[ -z "$nats_url" ]]; then
          nats_url="nats://${address}"
        elif [[ "nats://${address}" != "$nats_url" ]]; then
          say "ERR: NATS came back on ${address}, not ${nats_url#nats://} its clients were told"
          return 1
        fi
        return 0
      fi
    fi
    sleep 0.25
  done
  say "ERR: NATS did not accept connections on ${nats_host}:${nats_port} within 60 seconds"
  return 1
}

# stop_nats ends NATS with SIGTERM, which closes its clients' connections, continuing it first if
# it was stopped.
stop_nats() {
  if [[ -n "$nats_pid" ]] && kill -0 "$nats_pid" 2>/dev/null; then
    kill -CONT "$nats_pid" 2>/dev/null || true
    kill "$nats_pid" 2>/dev/null || true
    wait "$nats_pid" 2>/dev/null || true
  fi
  nats_pid=""
}

# start_listener starts the listener on the rig's NATS. Every start of a run directory appends to
# its one listener.log, so it records where its own lines begin (listener_start_offset). env sets
# the variables and execs setsid, which execs the listener, so listener_pid is the listener's own.
start_listener() {
  listener_log="${run_dir}/listener.log"
  touch "$listener_log"
  listener_start_offset="$(stat -c %s "$listener_log")"
  env PORT="$listener_port" \
    ENVOY_MACHINE_ID=e2e-refill \
    NATS_URLS="$nats_url" \
    "$@" \
    setsid "$listener_binary" >>"$listener_log" 2>&1 &
  listener_pid=$!
}

# stop_listener ends the listener with SIGTERM, and with SIGKILL when its ordered shutdown has not
# ended it within 40 seconds (its own budget is 23), continuing it first if it was stopped.
stop_listener() {
  if [[ -n "$listener_pid" ]] && kill -0 "$listener_pid" 2>/dev/null; then
    kill -CONT "$listener_pid" 2>/dev/null || true
    kill "$listener_pid" 2>/dev/null || true
    local waited=0
    while kill -0 "$listener_pid" 2>/dev/null && ((waited < 160)); do
      sleep 0.25
      waited=$((waited + 1))
    done
    kill -KILL "$listener_pid" 2>/dev/null || true
    wait "$listener_pid" 2>/dev/null || true
  fi
  listener_pid=""
}

# cleanup_rig stops what a run started and exits with rc, the status the trap that ran it passes
# (see e2e-local.sh): a stopped process is continued first, since it takes no TERM while stopped.
cleanup_rig() {
  local rc=$1 pid
  shift
  trap - EXIT INT TERM
  set +e
  for pid in "$@"; do
    if [[ -n "$pid" ]]; then
      if kill -0 "$pid" 2>/dev/null; then
        kill -CONT "$pid" 2>/dev/null
        kill "$pid" 2>/dev/null
      fi
      wait "$pid" 2>/dev/null
    fi
  done
  rm -rf "$nats_store_dir"
  release_nats_host
  exit "$rc"
}
