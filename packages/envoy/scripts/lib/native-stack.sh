# shellcheck shell=bash disable=SC2034 # the script that sources this file reads what it sets

NATIVE_START_SECONDS=60

declare -A native_pids=()

native_stack_setup() {
  local audience=$1 account=system:serviceaccount:example-ns:example program
  native_token_dir=$2
  native_operator_token=$native_token_dir/operator-nats-token
  native_issuer_args=()
  for program in catchup fanout operator role-service; do
    native_issuer_args+=(--token "$audience=$account-$program=$native_token_dir/$program-nats-token")
  done
  native_services="catchup-store/-/*=$account-catchup catchup-answer/-/*=$account-catchup"
  native_services+=" fanout/-/*=$account-fanout fanout-answer/-/*=$account-fanout"
  native_services+=" role-service/-/*=$account-role-service role-storage/-/*=$account-role-service"
  native_services+=" operator/-/*=$account-operator"
  native_broker_env=(
    BROKER_NATS_SESSION_PROFILES=legacy,native
    BROKER_NATS_NEW_SESSION_PATH=native
    BROKER_NATS_NATIVE_INSTALL='install the plugins of this checkout'
  )
}

native_stack_start() {
  local program
  for program in catchup fanout role-service; do
    native_start_one "$1" "$2" "$3" "$program" || return 1
  done
}

native_start_one() {
  local bin=$1 url=$2 log=$3/$4.log program=$4 port said='no answer' deadline=$((SECONDS + NATIVE_START_SECONDS))
  local token=$native_token_dir/$program-nats-token
  local -a settings
  while :; do
    port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("", 0)); print(s.getsockname()[1])') || return 1
    case $program in
      catchup) settings=(ENVOY_CATCHUP_NATS_URLS="$url" ENVOY_CATCHUP_NATS_TOKEN_FILE="$token" ENVOY_CATCHUP_HEALTH_PORT="$port") ;;
      fanout) settings=(NATS_URLS="$url" ENVOY_FANOUT_NATS_TOKEN_FILE="$token" ENVOY_FANOUT_HEALTH_PORT="$port") ;;
      role-service) settings=(NATS_URLS="$url" NATS_SERVICE_TOKEN_FILE="$token" ENVOY_ROLE_LISTEN_ADDR="127.0.0.1:$port") ;;
    esac
    env -i PATH="$PATH" "${settings[@]}" "$bin/$program" >"$log" 2>&1 &
    native_pids[$program]=$!
    while kill -0 "${native_pids[$program]}" 2>/dev/null; do
      if said=$(curl -s --fail-with-body --max-time 5 "http://127.0.0.1:$port/readyz"); then
        return 0
      fi
      if ((SECONDS >= deadline)); then
        echo "native-stack: $program was not ready within $NATIVE_START_SECONDS s: $said" >&2
        cat "$log" >&2
        return 1
      fi
      sleep 0.2
    done
    grep -q 'address already in use' "$log" || {
      echo "native-stack: $program stopped before it was ready" >&2
      cat "$log" >&2
      return 1
    }
  done
}
