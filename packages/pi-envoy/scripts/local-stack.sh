# shellcheck shell=bash disable=SC2154,SC2034 # the variables named below are the caller's to set or read
# local-stack.sh — the loopback Envoy stack the smokes beside it each bring up: natsd
# (packages/envoy/internal/testnats/cmd/natsd), the fixturebuckets command that gives it the
# buckets a listener copies (packages/envoy/internal/testnats/cmd/fixturebuckets) and the listener
# (packages/envoy/cmd/listener), built from a checkout with `go build`, natsd and the listener each
# on loopback ports the kernel chooses when the service binds them, read back from what the service
# logs. natsd listens on a loopback address it claims for itself (127.0.0.1 off Linux), and names
# it with each port in its log, which the caller reads (natsd_address).
# smoke-role-takeover.sh and smoke-registration-stall.sh (--local-stack) source it, so what those
# two know about the stack is written once; packages/envoy-client/test/envoy-stack.ts is the same
# stack for the TypeScript suite.
#
# Sourced, never run: it defines functions, sets no trap, starts no process and writes no file.
# Each caller keeps its own process bookkeeping — how it isolates the environment (`env -i`, bare
# or under `exec` in a subshell), where each log goes, which pids its trap stops and how long it
# waits for what — so this hands out an argv and a set of assignments rather than starting
# anything, and each script's own messages, exit codes and timeouts stay its own.
#
# No port is picked here and handed to a service: a port found free and bound later is any other
# process's to take in between, and the service then exits with "address already in use". Each
# service binds port 0 and names the port it got, and a caller reads it from the service's log
# once the service is up (natsd_address, listener_addr).

# poll_until SECONDS INTERVAL COMMAND...: polls COMMAND every INTERVAL seconds, quietly; its last
# run's own status once SECONDS have passed.
poll_until() {
  local deadline=$((SECONDS + $1)) interval=$2
  shift 2
  while ((SECONDS < deadline)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep "$interval"
  done
  "$@" >/dev/null 2>&1
}

# build_natsd SOURCE OUT: natsd built from SOURCE, a packages/envoy directory — the checkout's, or
# an older revision's extracted beside it (smoke-role-takeover.sh's --base-rev). Non-zero when the
# build fails, having let `go build` say why, so the caller refuses in its own words.
build_natsd() {
  (cd -- "$1" && go build -o "$2" ./internal/testnats/cmd/natsd)
}

# build_listener SOURCE OUT: the listener built from SOURCE, the same way.
build_listener() {
  (cd -- "$1" && go build -o "$2" ./cmd/listener)
}

# build_fixturebuckets SOURCE OUT: the fixturebuckets command built from SOURCE, the same way.
build_fixturebuckets() {
  (cd -- "$1" && go build -o "$2" ./internal/testnats/cmd/fixturebuckets)
}

# provision_natsd BIN NATS_URL LOG: BIN, a fixturebuckets build, gives natsd at NATS_URL the
# buckets a listener copies, which no listener creates, its output in LOG. A caller
# runs it once natsd serves and before the listener starts; non-zero when it failed, so the
# caller refuses in its own words.
provision_natsd() {
  env -i PATH="$PATH" "$1" -url "$2" >"$3" 2>&1
}

# set_natsd_argv BIN STORE_DIR [monitor]: sets the array `natsd_argv` to natsd serving a client
# port the kernel chooses, with JetStream stored under STORE_DIR, and with `monitor` a monitoring
# port the kernel chooses too. -1 is nats-server's RANDOM_PORT: a -p of 0 would be its default
# 4222, and an -m of 0 no monitoring at all. Given no -a, natsd listens on a loopback address it
# claims for itself, so no client of another stack on the machine reaches it. The caller runs it
# under its own environment isolation and redirection, and reads the address with natsd_address
# once it serves.
set_natsd_argv() {
  natsd_argv=("$1" -p -1)
  [[ "${3:-}" != monitor ]] || natsd_argv+=(-m -1)
  natsd_argv+=(-js -store_dir "$2")
}

# set_listener_env NATS_URL MACHINE_ID: sets the array `listener_env` to the assignments the
# listener is run with, to serve a port of 127.0.0.1 the kernel chooses (PORT=0) against NATS_URL
# as MACHINE_ID. HOME is the caller's to add: each run gives the listener a scratch home of its
# own. The caller reads the address with listener_addr once the listener logs it.
set_listener_env() {
  listener_env=(PORT=0 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID="$2" NATS_URLS="$1")
}

# natsd_serving LOG: natsd's log says it is serving, which it logs after the addresses it bound.
natsd_serving() {
  grep -q 'Server is ready' "$1"
}

# natsd_address LOG client|monitor VAR: sets VAR to the `<address>:<port>` natsd's log LOG names for
# its client listener (`Listening for client connections on ...`) or its monitor (`Starting http
# monitor on ...`), and is non-zero when LOG names none. natsd logs both before `Server is ready`,
# so it is read once natsd_serving holds.
natsd_address() {
  local line found
  case "$2" in
    client) line='Listening for client connections on' ;;
    monitor) line='Starting http monitor on' ;;
    *) return 2 ;;
  esac
  found=$(sed -n "s/.*${line} \([^ ]*:[0-9][0-9]*\).*/\1/p" "$1")
  found=${found%%$'\n'*}
  [[ -n "$found" ]] || return 1
  printf -v "$3" '%s' "$found"
}

# listener_addr LOG: prints the address the listener reports in LOG that it serves on, the `addr`
# of its JSON "envoy-listener listening" line, which names the bound address, not the configured
# one. Non-zero, printing nothing, while LOG holds no such line or names port 0.
listener_addr() {
  local addr
  addr=$(jq -Rnr '[inputs | fromjson? | select(.msg == "envoy-listener listening") | .addr][0] // empty' "$1" 2>/dev/null)
  [[ "$addr" =~ ^127\.0\.0\.1:[1-9][0-9]*$ ]] || return 1
  printf '%s\n' "$addr"
}

# listener_healthy URL: the listener at URL answers /healthz healthy.
listener_healthy() {
  curl -fsS --max-time 2 "${1}/healthz" | jq -e '.status == "healthy"' >/dev/null 2>&1
}
