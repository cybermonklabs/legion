# shellcheck shell=bash disable=SC2034 # dev-stack.sh reads what this file sets
# shellcheck disable=SC2153 # CALLOUT, WORK_DIR and the other capitals read here are dev-stack.sh's

LISTENER_MACHINE_ID="dev-stack-$RUN_SUFFIX"
DISPATCH_MACHINE_ID=$LISTENER_MACHINE_ID
listener_endpoints_env=(ENVOY_DISPATCH_ENDPOINTS=on)
if [ "$CALLOUT" = true ]; then
  DISPATCH_MACHINE_ID=dev-stack-dispatch
  listener_endpoints_env=()
fi

broker_pool_separator="?"
[ -z "$POSTGRES_QUERY" ] || broker_pool_separator="&"
BROKER_POOL_DATABASE_URL="${BROKER_DATABASE_URL}${broker_pool_separator}pool_max_conns=10"

callout_issuer_args=() callout_natsd_args=() callout_broker_env=() callout_listener_env=() callout_dispatch_env=()
callout_buckets_args=() callout_dispatch_services=""
callout_exports=""

callout_audience="envoy-nats"
callout_listener_token="$WORK_DIR/listener-nats-token"
callout_dispatch_token="$WORK_DIR/dispatch-nats-token"
callout_dispatch_listener_token="$WORK_DIR/dispatch-listener-nats-token"
callout_role_service_token="$WORK_DIR/role-service-nats-token"
callout_dir="$WORK_DIR/nats-callout"

if [ "$CALLOUT" = true ]; then
  callout_issuer_args=(--token "$callout_audience=$LISTENER_ACCOUNT=$callout_listener_token"
    --token "$callout_audience=$API_ACCOUNT=$callout_dispatch_token")
  callout_listener_env=(NATS_SERVICE_TOKEN_FILE="$callout_listener_token")
  callout_dispatch_env=(NATS_SERVICE_TOKEN_FILE="$callout_dispatch_token")
  callout_natsd_args=(-callout-keys "$callout_dir")
  if [ "$WITH_DISPATCH" = true ]; then
    callout_dispatch_listener_account="system:serviceaccount:example-ns:example-dispatch-listener"
    callout_role_service_account="system:serviceaccount:example-ns:example-role-service"
    callout_issuer_args+=(--token "$callout_audience=$callout_dispatch_listener_account=$callout_dispatch_listener_token"
      --token "$callout_audience=$callout_role_service_account=$callout_role_service_token")
    callout_buckets_args=(-role-stores)
    callout_dispatch_services=" dispatch-listener/$DISPATCH_MACHINE_ID/*=$callout_dispatch_listener_account role-service/-/*=$callout_role_service_account role-storage/-/*=$callout_role_service_account"
  fi
fi

callout_monitor_url="" callout_wss_url=""
nats_monitor_in() { sed -n 's/.*Starting http monitor on \([^ ]*:[0-9][0-9]*\)$/\1/p' "$1" | head -n1; }
nats_wss_in() { sed -n 's/.*Listening for websocket clients on \(wss:[^ ]*:[0-9][0-9]*\)$/\1/p' "$1" | head -n1; }
callout_after_natsd() {
  [ "$CALLOUT" = true ] || return 0
  await natsd "$NATS_PID" "$NATS_LOG" "$NATS_LOG" 'its monitor address' nats_monitor_in
  # shellcheck disable=SC2154 # await sets awaited
  callout_monitor_url="http://$awaited"
  echo "dev-stack: natsd monitor $callout_monitor_url" >&2
  await natsd "$NATS_PID" "$NATS_LOG" "$NATS_LOG" 'its WebSocket address' nats_wss_in
  callout_wss_url=$awaited
  echo "dev-stack: natsd WebSocket $callout_wss_url" >&2
  callout_broker_env=(
    BROKER_NATS_URLS="$NATS_URL"
    BROKER_NATS_SEED_FILE="$callout_dir/service.seed"
    BROKER_NATS_ISSUER_SEED_FILE="$callout_dir/issuer.seed"
    BROKER_NATS_XKEY_SEED_FILE="$callout_dir/xkey.seed"
    BROKER_NATS_SERVICES="listener/$LISTENER_MACHINE_ID/*=$LISTENER_ACCOUNT dispatch/$DISPATCH_MACHINE_ID/*=$API_ACCOUNT$callout_dispatch_services"
    BROKER_NATS_LEGION_PROJECTS="$EXCHANGE_PROJECT $PRIV_PROJECT"
    BROKER_NATS_LISTENER_MACHINE_IDS="$LISTENER_MACHINE_ID $DISPATCH_MACHINE_ID"
    BROKER_NATS_K8S_AUDIENCE="$callout_audience"
  )
}

callout_endpoints_at() { curl -sf --max-time "$READINESS_REQUEST_SECONDS" "$1" | grep -o '"dispatch_endpoints":true'; }
callout_roles_taken_at() { curl -sf --max-time "$READINESS_REQUEST_SECONDS" "$1" | grep -x 'envoy_listener_role_pass_subscribed 1'; }
callout_role_service_addr_in() { jq -Rnr '[inputs | fromjson? | objects | select(.msg == "role service started") | .listen][0] // empty' "$1"; }
callout_before_dispatch() {
  [ "$CALLOUT" = true ] && [ "$WITH_DISPATCH" = true ] || return 0
  local port_file="$WORK_DIR/dispatch-listener-port" role_service_url setting
  local -a settings=(PATH="$PATH"
    ENVOY_LISTEN_HOST=127.0.0.1
    ENVOY_API_TOKEN="$LISTENER_API_TOKEN"
    ENVOY_MACHINE_ID="$DISPATCH_MACHINE_ID"
    ENVOY_DISPATCH_ENDPOINTS=on
    NATS_SERVICE_TOKEN_FILE="$callout_dispatch_listener_token"
    NATS_URLS="$NATS_URL") passed=()
  for setting in "${settings[@]}"; do passed+=(--pass "${setting%%=*}"); done
  echo "dev-stack: starting the listener beside Dispatch..." >&2
  start_with_only "$DISPATCH_LISTENER_LOG" "${settings[@]}" -- \
    "$PYTHON3_BIN" "$HELD_PORT" exec --port-file "$port_file" --fd-env ENVOY_LISTEN_FD --env 'PORT={port}' \
    "${passed[@]}" -- "$BIN_DIR/listener"
  DISPATCH_LISTENER_PID=$started_pid
  await 'the listener beside Dispatch' "$DISPATCH_LISTENER_PID" "$DISPATCH_LISTENER_LOG" "$DISPATCH_LISTENER_LOG" 'its address' listener_addr_in
  await 'the listener beside Dispatch' "$DISPATCH_LISTENER_PID" "$DISPATCH_LISTENER_LOG" "http://$awaited/healthz" \
    'its endpoints for Dispatch' callout_endpoints_at
  echo "dev-stack: starting the role service..." >&2
  start_with_only "$ROLE_SERVICE_LOG" ENVOY_ROLE_LISTEN_ADDR=127.0.0.1:0 \
    NATS_SERVICE_TOKEN_FILE="$callout_role_service_token" NATS_URLS="$NATS_URL" -- "$BIN_DIR/role-service"
  ROLE_SERVICE_PID=$started_pid
  await 'the role service' "$ROLE_SERVICE_PID" "$ROLE_SERVICE_LOG" "$ROLE_SERVICE_LOG" 'its address' callout_role_service_addr_in
  role_service_url="http://$awaited"
  await 'the role service' "$ROLE_SERVICE_PID" "$ROLE_SERVICE_LOG" "$role_service_url/readyz" 'its /readyz answering 200' answered_at
  await 'the listener' "$LISTENER_PID" "$LISTENER_LOG" "$LISTENER_URL/metrics" "that it takes the role service's messages" callout_roles_taken_at
  echo "dev-stack: role service $role_service_url" >&2
}

callout_answering_in() { grep -q 'the NATS auth service is answering' "$1" && echo answering; }
callout_after_first_broker() {
  [ "$CALLOUT" = true ] || return 0
  local log="$LOG_DIR/broker-2.log"
  echo "dev-stack: starting the second broker..." >&2
  start_broker "$log"
  # shellcheck disable=SC2154 # start_broker sets started_pid
  BROKER2_PID=$started_pid
  await 'the second broker' "$BROKER2_PID" "$log" "$log" 'its bound address' broker_addr_in
  echo "dev-stack: broker-2 http://$awaited" >&2
  await broker "$BROKER_PID" "$BROKER_LOG" "$BROKER_LOG" 'its NATS auth service answering' callout_answering_in
  await 'the second broker' "$BROKER2_PID" "$log" "$log" 'its NATS auth service answering' callout_answering_in
  callout_exports="
  export DEV_STACK_CALLOUT=1
  export NATS_AUTH=broker
  export DEV_STACK_NATS_SERVICE_TOKEN_FILE=$(printf %q "$callout_listener_token")
  export DEV_STACK_EXCHANGE_SESSION=$EXCHANGE_SESSION
  export DEV_STACK_BROKER_PIDS=\"$BROKER_PID $BROKER2_PID\"
  export DEV_STACK_NATS_MONITOR_URL=$callout_monitor_url
  export DEV_STACK_NATS_WSS_URL=$callout_wss_url
  export DEV_STACK_NATS_WSS_CA=$(printf %q "$callout_dir/wss-cert.pem")"
}
