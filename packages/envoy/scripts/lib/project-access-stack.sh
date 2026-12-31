# shellcheck shell=bash
# shellcheck disable=SC2153 # WORK_DIR and the other capitals read here are dev-stack.sh's own

PRIV_PROJECT="PRIV"
PRIV_OWNER="carol@example.com"
PRIV_SERVICE="legion-priv"
PRIV_ACCOUNT="system:serviceaccount:legion-priv:legion-priv-worker"
PRIV_SESSION="legion-priv-worker-session"
PRIV_EXCHANGE_TOKEN_FILE="$WORK_DIR/priv-exchange-token"
PRIV_POD_TOKEN_FILE="$WORK_DIR/priv-pod-token"
DISPATCH_AUDIENCE="dispatch"
BROKER_ACCESS_ACCOUNT="system:serviceaccount:example-ns:example-broker"
BROKER_ACCESS_TOKEN_FILE="$WORK_DIR/broker-access-token"
PRIV_SECRET="PRIV_KEY"
AIRLOCK_KIND="priv"
AIRLOCK_BOUND_HOST="priv.airlock.test"
AIRLOCK_PROFILES_FILE="$WORK_DIR/profiles.json"
AIRLOCK_IMAGE="${DEV_STACK_AIRLOCK_IMAGE:-docker.io/library/python:3.12-slim}"
AIRLOCK_CONTAINER="dev-stack-stands-$(printf '%s' "${WORK_DIR##*.}" | tr '[:upper:]' '[:lower:]')"
AIRLOCK_STANDS_LOG="$LOG_DIR/stands.log"
AIRLOCK_FRONT_JSON="$WORK_DIR/airlock-proxy-front.json"
AIRLOCK_FRONT_LOG="$LOG_DIR/airlock-proxy-front.log"
AIRLOCK_PROXY_BACKENDS="$WORK_DIR/airlock-proxy-backends"
AIRLOCK_FRONT_PID=""

# shellcheck disable=SC2034,SC2154 # PROJECT_ACCESS_ENV and AIRLOCK_ENV are the caller's: dev-stack.sh starts the broker with them; awaited is dev-stack.sh's, set by its await
project_access_broker_setup() {
  PROJECT_ACCESS_ENV=()
  AIRLOCK_ENV=()
  AIRLOCK_PROXY_URL=""
  if [ "$PROJECT_ACCESS" = true ]; then
    PROJECT_ACCESS_ENV=(BROKER_PROJECT_ACCESS_URL="$DISPATCH_URL" BROKER_PROJECT_ACCESS_TOKEN_FILE="$BROKER_ACCESS_TOKEN_FILE")
    # shellcheck source=lib/airlock-stack.sh
    . "$SCRIPT_DIR/lib/airlock-stack.sh"
    airlock_stands_start "$BIN_DIR/dev-airlock-stands" "$WORK_DIR" "$AIRLOCK_BOUND_HOST" "$AIRLOCK_IMAGE" "$AIRLOCK_CONTAINER" \
      "$AIRLOCK_STANDS_LOG"
    airlock_profiles_write "$AIRLOCK_PROFILES_FILE" "$AIRLOCK_KIND" "$AIRLOCK_BOUND_HOST"
    : >"$AIRLOCK_PROXY_BACKENDS"
    "$BIN_DIR/dev-airlock-stands" front --listen 127.0.0.1:0 --backends-file "$AIRLOCK_PROXY_BACKENDS" \
      >"$AIRLOCK_FRONT_JSON" 2>"$AIRLOCK_FRONT_LOG" &
    AIRLOCK_FRONT_PID=$!
    await "the airlock proxy's front" "$AIRLOCK_FRONT_PID" "$AIRLOCK_FRONT_LOG" "$AIRLOCK_FRONT_JSON" 'its URL' front_url_in ||
      exit 1
    AIRLOCK_PROXY_URL="$awaited"
    mapfile -t AIRLOCK_ENV < <(airlock_broker_env "$AIRLOCK_PROFILES_FILE" "$AIRLOCK_PROXY_URL" "127.0.0.1:0")
  fi
}

front_url_in() { jq -r '.url // empty' "$1"; }

airlock_addr_in() { jq -Rnr '[inputs | fromjson? | objects | select(.message == "airlock proxy listening") | .addr][0] // empty' "$1"; }

# shellcheck disable=SC2154 # awaited is dev-stack.sh's, set by its await
project_access_proxy_check() {
  if [ "$PROJECT_ACCESS" = true ]; then
    await "the broker's airlock proxy" "$BROKER_PID" "$BROKER_LOG" "$BROKER_LOG" 'its proxy address' airlock_addr_in ||
      exit 1
    printf '%s\n' "$awaited" >"$AIRLOCK_PROXY_BACKENDS"
    echo "dev-stack: airlock proxy $AIRLOCK_PROXY_URL (a front over the broker's own proxy port $awaited), bound host $AIRLOCK_S_URL" >&2
  fi
}

# shellcheck disable=SC2034 # DISPATCH_ACCESS_ENV is the caller's: dev-stack.sh starts Dispatch with it
project_access_dispatch_env() {
  DISPATCH_ACCESS_ENV=()
  if [ "$PROJECT_ACCESS" = true ]; then
    DISPATCH_ACCESS_ENV=(DISPATCH_OIDC_ISSUER="$ISSUER_URL" DISPATCH_OIDC_AUDIENCE="$DISPATCH_AUDIENCE"
      DISPATCH_OIDC_ACCOUNTS="$BROKER_ACCESS_ACCOUNT" DISPATCH_ACCESS_ACCOUNTS="$BROKER_ACCESS_ACCOUNT")
  fi
}

project_access_exports() {
  local kind=""
  [ "$PROJECT_ACCESS" != true ] || kind="$AIRLOCK_KIND"
  cat <<EOF
  export DEV_STACK_PRIV_PROJECT=$PRIV_PROJECT
  export DEV_STACK_PRIV_OWNER=$PRIV_OWNER
  export DEV_STACK_PRIV_SERVICE=$PRIV_SERVICE
  export DEV_STACK_PRIV_ACCOUNT=$PRIV_ACCOUNT
  export DEV_STACK_PRIV_SESSION=$PRIV_SESSION
  export DEV_STACK_PRIV_EXCHANGE_TOKEN_FILE=$(printf %q "$PRIV_EXCHANGE_TOKEN_FILE")
  export DEV_STACK_PRIV_POD_TOKEN_FILE=$(printf %q "$PRIV_POD_TOKEN_FILE")
  export DEV_STACK_PROJECT_ACCESS=$PROJECT_ACCESS
  export DEV_STACK_PRIV_SECRET=$PRIV_SECRET
  export DEV_STACK_AIRLOCK_KIND=$kind
  export DEV_STACK_AIRLOCK_PROXY_URL=$AIRLOCK_PROXY_URL
  export DEV_STACK_AIRLOCK_BOUND_URL=${AIRLOCK_S_URL:-}
  export DEV_STACK_AIRLOCK_CA_CERT_FILE=$([ -z "${AIRLOCK_CA_CERT_FILE:-}" ] || printf %q "$AIRLOCK_CA_CERT_FILE")
EOF
}
