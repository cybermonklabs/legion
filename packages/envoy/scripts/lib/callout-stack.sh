# shellcheck shell=bash disable=SC2034 # dev-stack.sh reads what this file sets
# shellcheck disable=SC2153 # CALLOUT, EDGE, WORK_DIR and the other capitals read here are dev-stack.sh's
# packages/envoy/scripts/lib/callout-stack.sh
#
# The NATS auth service's half of scripts/dev-stack.sh, in one place: the listener's machine id
# and every broker's database URL, which every run uses, and what --callout adds. With the option
# the hub runs behind the NATS auth service (internal/cipher/natscallout), as the deployment's hub
# does once its static users are gone: natsd runs with -callout-keys, so every client but the
# service's own user is sent to the service, and the service runs in two brokers on the one
# database, in one queue group, as two replicas do. The brokers admit a session by its broker
# access token and a proof of its key, and the listener and Dispatch by the platform token the
# issuer writes each of them for the NATS audience (envoy-nats), listed in BROKER_NATS_SERVICES
# under their own machine ids. Neither holds a seed. The banner then also exports
# DEV_STACK_CALLOUT=1, NATS_AUTH=broker, DEV_STACK_NATS_SERVICE_TOKEN_FILE (the listener's NATS
# token), DEV_STACK_EXCHANGE_SESSION (the session this run registered the pod for),
# DEV_STACK_BROKER_PIDS, the two brokers' pids, and DEV_STACK_NATS_MONITOR_URL, natsd's monitor.
# The second broker is the one replica the stack outlives: killing it stops nothing else, which is
# how scripts/callout-check.sh proves a stopped replica delays no connection. Without --callout
# each addition below is empty and each step does nothing, so the run is the stack it always was.
#
# --edge, beside --callout, adds the edge listener an outside person's agent reaches Envoy
# through with a Dispatch agent token (dispatch://INFRA-8301): a second listener, this build's
# own, in edge mode on a port of its own (callout_start_edge), started from the settings an edge
# takes and nothing else: ENVOY_EDGE_UPSTREAM_URL, the listener above, which it forwards each
# session route to; ENVOY_EDGE_UPSTREAM_TOKEN_FILE, the token the issuer writes for the edge's
# account at the hop's audience (envoy-edge-hop), which proves each forward; and
# ENVOY_AGENT_TOKEN_DISPATCH_URL, this run's Dispatch, which it asks about each agent token; and
# NATS_URLS and NATS_SERVICE_TOKEN_FILE, the hub and the token the issuer writes for the edge's
# account at the NATS audience, which each of its session connections presents to the auth
# service. No setting of it names a project. The brokers list the edge as an edge-session entry,
# edge-session/<the edge's machine id>/*=<its account>, and ask this run's Dispatch about each
# agent token an edge connection presents (BROKER_PROJECT_ACCESS_URL, with the token file of the
# broker's own account for Dispatch's audience, which every run's issuer writes), so Dispatch
# admits that account to its access routes (DISPATCH_OIDC_ISSUER, DISPATCH_OIDC_AUDIENCE,
# DISPATCH_ACCESS_ACCOUNTS) as --project-access has it, with no airlock. The listener above admits
# an agent token only on a forward the edge's account proves (ENVOY_EDGE_ACCOUNTS), verified at
# this run's issuer for the hop's audience (ENVOY_EDGE_HOP_OIDC_ISSUER,
# ENVOY_EDGE_HOP_OIDC_AUDIENCE), apart from its own ENVOY_OIDC_* callers, and asks the same Dispatch
# (ENVOY_AGENT_TOKEN_DISPATCH_URL). Dispatch names the person the issuer signs in its
# administrator (DISPATCH_ADMINS), who may make a person a limited member. The banner then also
# exports DEV_STACK_EDGE=1, DEV_STACK_EDGE_URL, DEV_STACK_EDGE_PID, DEV_STACK_EDGE_MACHINE_ID,
# DEV_STACK_LISTENER_MACHINE_ID, DEV_STACK_EXCHANGE_PROJECT (the project the pod's trade names,
# which Dispatch must hold for a broker that asks it) and DEV_STACK_DISPATCH_ADMIN. Without --edge
# none of this is set and nothing more is started.
#
# It is sourced, never run, and dev-stack.sh is its one caller: it sources this file on every run,
# once its work directory, its accounts and its databases' URLs are named, and calls each step
# below at the point of the run the step names. dev-stack.sh keeps the order its processes start
# in and the cleanup that stops them, the second broker and the edge listener among them
# (BROKER2_PID, EDGE_PID). The steps read dev-stack.sh's own names: its processes, await and its
# readers, start_broker and start_with_only.

# The listener's ENVOY_MACHINE_ID, which names its durable and its queue group; with --callout,
# BROKER_NATS_SERVICES lists the listener under it too.
LISTENER_MACHINE_ID="dev-stack-$RUN_SUFFIX"

# Every broker's own URL caps its pool as production caps it: example-org/deployment's
# broker/main.go sets brokerPoolMaxConns = 10, which broker/deployment.go puts on the deployment's
# BROKER_DATABASE_URL as pool_max_conns, a parameter the broker's pgxpool.ParseConfig honours.
# Without it pgx sizes each pool by the machine's CPUs, and on a box with many of them a flood of
# connections through the auth service opens more Postgres connections than a dev server allows.
# psql and Dispatch both refuse the parameter, so the brokers alone are given this URL.
broker_pool_separator="?"
[ -z "$POSTGRES_QUERY" ] || broker_pool_separator="&"
BROKER_POOL_DATABASE_URL="${BROKER_DATABASE_URL}${broker_pool_separator}pool_max_conns=10"

# What --callout adds to the issuer, natsd, every broker, the listener and Dispatch, and the
# banner's lines; each is empty without the option.
callout_issuer_args=() callout_natsd_args=() callout_broker_env=() callout_listener_env=() callout_dispatch_env=()
callout_exports=""

# The audience a service's NATS token carries, the tokens the issuer writes for the listener and
# for Dispatch at it, and the directory natsd keeps the auth callout's three seeds in, which the
# brokers read.
callout_audience="envoy-nats"
callout_listener_token="$WORK_DIR/listener-nats-token"
callout_dispatch_token="$WORK_DIR/dispatch-nats-token"
callout_dir="$WORK_DIR/nats-callout"

# The edge listener of --edge: its machine id, which its edge-session entry and every user the
# auth service names its connections by carry, its platform account, the audience of the token it
# proves each forward with, its two token files, its log, and, once it serves, its pid and URL.
EDGE_MACHINE_ID="dev-stack-edge-$RUN_SUFFIX"
EDGE_ACCOUNT="system:serviceaccount:example-ns:example-edge"
callout_edge_hop_audience="envoy-edge-hop"
callout_edge_nats_token="$WORK_DIR/edge-nats-token"
callout_edge_hop_token="$WORK_DIR/edge-hop-token"
EDGE_LOG="$LOG_DIR/edge.log"
EDGE_PID=""
EDGE_URL=""

if [ "$CALLOUT" = true ]; then
  # The issuer also writes the listener's and Dispatch's tokens for the NATS audience, and each
  # presents its own to the hub as a service (NATS_SERVICE_TOKEN_FILE).
  callout_issuer_args=(--token "$callout_audience=$LISTENER_ACCOUNT=$callout_listener_token"
    --token "$callout_audience=$API_ACCOUNT=$callout_dispatch_token")
  callout_listener_env=(NATS_SERVICE_TOKEN_FILE="$callout_listener_token")
  callout_dispatch_env=(NATS_SERVICE_TOKEN_FILE="$callout_dispatch_token")
  # natsd runs behind the auth callout, making its seeds in callout_dir, and serves its monitor
  # port too, the kernel's choice, whose connection list (/connz?auth=true) names the user the
  # auth service admitted each connection as.
  callout_natsd_args=(-callout-keys "$callout_dir" -m -1)
  # With --edge the issuer also writes the edge's two tokens: one for the NATS audience, which its
  # session connections present to the auth service, and one for the hop's audience, which proves
  # each request it forwards to the listener.
  if [ "$EDGE" = true ]; then
    callout_issuer_args+=(--token "$callout_audience=$EDGE_ACCOUNT=$callout_edge_nats_token"
      --token "$callout_edge_hop_audience=$EDGE_ACCOUNT=$callout_edge_hop_token")
  fi
fi

# callout_after_natsd, with --callout, waits for natsd to report that monitor port, and sets
# callout_broker_env, which has every broker also run the NATS auth service on that natsd: the
# seeds natsd made, the listener and Dispatch listed by account under their machine ids, and the
# NATS audience their tokens carry. With --edge it also lists the edge's edge-session entry, which
# names no project, and names this run's Dispatch as the one the brokers ask about each agent token
# (BROKER_PROJECT_ACCESS_URL); and it sets the listener's and Dispatch's edge settings, which name
# the issuer, up by now. Each is set whole, never added to, so the call a restart of natsd makes
# (restart_natsd) leaves them as the first one did.
callout_monitor_url=""
nats_monitor_in() { sed -n 's/.*Starting http monitor on 127\.0\.0\.1:\([0-9][0-9]*\)$/\1/p' "$1" | head -n1; }
callout_after_natsd() {
  [ "$CALLOUT" = true ] || return 0
  await natsd "$NATS_PID" "$NATS_LOG" "$NATS_LOG" 'its monitor port' nats_monitor_in
  # shellcheck disable=SC2154 # await sets awaited
  callout_monitor_url="http://127.0.0.1:$awaited"
  echo "dev-stack: natsd monitor $callout_monitor_url" >&2
  local services="listener/$LISTENER_MACHINE_ID/*=$LISTENER_ACCOUNT dispatch/dev-stack-dispatch/*=$API_ACCOUNT"
  local -a project_access=()
  if [ "$EDGE" = true ]; then
    services+=" edge-session/$EDGE_MACHINE_ID/*=$EDGE_ACCOUNT"
    project_access=(BROKER_PROJECT_ACCESS_URL="$DISPATCH_URL" BROKER_PROJECT_ACCESS_TOKEN_FILE="$BROKER_ACCESS_TOKEN_FILE")
    callout_listener_env=(NATS_SERVICE_TOKEN_FILE="$callout_listener_token"
      ENVOY_EDGE_ACCOUNTS="$EDGE_ACCOUNT"
      ENVOY_AGENT_TOKEN_DISPATCH_URL="$DISPATCH_URL"
      ENVOY_EDGE_HOP_OIDC_ISSUER="$ISSUER_URL"
      ENVOY_EDGE_HOP_OIDC_AUDIENCE="$callout_edge_hop_audience")
    callout_dispatch_env=(NATS_SERVICE_TOKEN_FILE="$callout_dispatch_token"
      DISPATCH_OIDC_ISSUER="$ISSUER_URL"
      DISPATCH_OIDC_AUDIENCE="$DISPATCH_AUDIENCE"
      DISPATCH_ACCESS_ACCOUNTS="$BROKER_ACCESS_ACCOUNT"
      DISPATCH_ADMINS="$APPROVER_LOGIN")
  fi
  callout_broker_env=(
    BROKER_NATS_URLS="$NATS_URL"
    BROKER_NATS_SEED_FILE="$callout_dir/service.seed"
    BROKER_NATS_ISSUER_SEED_FILE="$callout_dir/issuer.seed"
    BROKER_NATS_XKEY_SEED_FILE="$callout_dir/xkey.seed"
    BROKER_NATS_SERVICES="$services"
    BROKER_NATS_K8S_AUDIENCE="$callout_audience"
    "${project_access[@]}"
  )
}

# callout_after_first_broker, with --callout, starts the second replica once the first has
# migrated the database they share, and sets BROKER2_PID; it returns once both answer the hub, so
# the listener and Dispatch, which start next, never wait out an authorization timeout. It then
# sets callout_exports, the lines the banner prints after its first block of exports: what a
# second shell needs to drive the hub behind the auth service, as this file's header lists them.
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
  export DEV_STACK_NATS_SERVICE_TOKEN_FILE=$callout_listener_token
  export DEV_STACK_EXCHANGE_SESSION=$EXCHANGE_SESSION
  export DEV_STACK_BROKER_PIDS=\"$BROKER_PID $BROKER2_PID\"
  export DEV_STACK_NATS_MONITOR_URL=$callout_monitor_url"
}

# callout_start_edge, with --edge, starts the edge listener once the listener it forwards to and
# Dispatch serve, and sets EDGE_PID and EDGE_URL. It binds a port the kernel chooses (PORT=0) and
# reports it in its listening line, which is read as every process's is; nothing restarts it, so
# it needs no keeper. It is ready once its /readyz answers 200. Its settings reach it through its
# environment alone (start_with_only), as the listener's do. It then adds the edge's lines to
# callout_exports.
callout_start_edge() {
  [ "$EDGE" = true ] || return 0
  echo "dev-stack: starting the edge listener..." >&2
  : >"$EDGE_LOG"
  start_with_only "$EDGE_LOG" PATH="$PATH" \
    PORT=0 \
    ENVOY_LISTEN_HOST=127.0.0.1 \
    ENVOY_MACHINE_ID="$EDGE_MACHINE_ID" \
    ENVOY_EDGE_UPSTREAM_URL="$LISTENER_URL" \
    ENVOY_EDGE_UPSTREAM_TOKEN_FILE="$callout_edge_hop_token" \
    ENVOY_AGENT_TOKEN_DISPATCH_URL="$DISPATCH_URL" \
    NATS_URLS="$NATS_URL" \
    NATS_SERVICE_TOKEN_FILE="$callout_edge_nats_token" \
    -- "$BIN_DIR/listener"
  # shellcheck disable=SC2154 # start_with_only sets started_pid
  EDGE_PID=$started_pid
  await 'the edge listener' "$EDGE_PID" "$EDGE_LOG" "$EDGE_LOG" 'its address' listener_addr_in
  EDGE_URL="http://$awaited"
  await 'the edge listener' "$EDGE_PID" "$EDGE_LOG" "$EDGE_URL/readyz" 'its /readyz answering 200' answered_at
  echo "dev-stack: edge listener $EDGE_URL (forwarding to $LISTENER_URL)" >&2
  callout_exports+="
  export DEV_STACK_EDGE=1
  export DEV_STACK_EDGE_URL=$EDGE_URL
  export DEV_STACK_EDGE_PID=$EDGE_PID
  export DEV_STACK_EDGE_MACHINE_ID=$EDGE_MACHINE_ID
  export DEV_STACK_LISTENER_MACHINE_ID=$LISTENER_MACHINE_ID
  export DEV_STACK_EXCHANGE_PROJECT=$EXCHANGE_PROJECT
  export DEV_STACK_DISPATCH_ADMIN=$APPROVER_LOGIN"
}
