# shellcheck shell=bash disable=SC2154,SC2034 # the variables named below are the caller's to set or read

poll_until() {
  local deadline=$((SECONDS + $1)) interval=$2
  shift 2
  while ((SECONDS < deadline)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep "$interval"
  done
  "$@" >/dev/null 2>&1
}

build_natsd() {
  (cd -- "$1" && go build $(scripts/nats-server-stamp.sh) -o "$2" ./internal/testnats/cmd/natsd)
}

build_listener() {
  (cd -- "$1" && go build -o "$2" ./cmd/listener)
}

build_fixturebuckets() {
  (cd -- "$1" && go build $(scripts/nats-server-stamp.sh) -o "$2" ./internal/testnats/cmd/fixturebuckets)
}

provision_natsd() {
  env -i PATH="$PATH" "$1" -url "$2" -private-projects-synced >"$3" 2>&1
}

set_natsd_argv() {
  natsd_argv=("$1" -p -1)
  [[ "${3:-}" != monitor ]] || natsd_argv+=(-m -1)
  natsd_argv+=(-js -store_dir "$2")
}

set_listener_env() {
  listener_env=(PORT=0 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID="$2" NATS_URLS="$1")
}

natsd_serving() {
  grep -q 'Server is ready' "$1"
}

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

listener_addr() {
  local addr
  addr=$(jq -Rnr '[inputs | fromjson? | objects | select(.msg == "envoy-listener listening") | .addr][0] // empty' "$1" 2>/dev/null)
  [[ "$addr" =~ ^127\.0\.0\.1:[1-9][0-9]*$ ]] || return 1
  printf '%s\n' "$addr"
}

listener_healthy() {
  curl -fsS --max-time 2 "${1}/healthz" | jq -e '.status == "healthy"' >/dev/null 2>&1
}
