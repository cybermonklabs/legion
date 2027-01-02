# shellcheck shell=bash

APPROVE_HOST="dispatch.approve.test"
APPROVE_PROFILES_FILE="$WORK_DIR/approve-profiles.json"
APPROVE_CA_FILE="$WORK_DIR/approve-ca.crt"
APPROVE_CA_KEY_FILE="$WORK_DIR/approve-ca.key"
APPROVE_ENV=()
APPROVE_PROXY_URL=""
APPROVE_PROXY_PORT=""

approve_allow_list() {
  if [ "$APPROVE_ALLOW_ALL" = true ]; then
    printf '%s' '[{"method": "GET", "pathPrefix": "/api/"}, {"method": "POST", "pathPrefix": "/api/"},
      {"method": "PATCH", "pathPrefix": "/api/"}, {"method": "PUT", "pathPrefix": "/api/"},
      {"method": "DELETE", "pathPrefix": "/api/"}]'
    return
  fi
  printf '%s' '[{"method": "POST", "pathPrefix": "/api/v2/answers"},
    {"method": "POST", "pathPrefix": "/api/v2/artifacts/"},
    {"method": "POST", "pathPrefix": "/api/v1/credential-requests/"},
    {"method": "PUT", "pathPrefix": "/api/v2/credential-requests/"},
    {"method": "POST", "pathPrefix": "/api/v2/machine-login-lookups"},
    {"method": "DELETE", "pathPrefix": "/api/v2/credential-grants/"},
    {"method": "DELETE", "pathPrefix": "/api/v2/machine-logins/"},
    {"method": "DELETE", "pathPrefix": "/api/v2/me/signins/"},
    {"method": "DELETE", "pathPrefix": "/api/v2/tokens/"},
    {"method": "POST", "pathPrefix": "/api/v1/asks/"},
    {"method": "PUT", "pathPrefix": "/api/v2/asks/"}]'
}

# shellcheck disable=SC2034 # both are the caller's: dev-stack.sh starts Dispatch with them
approve_dispatch_setup() {
  DISPATCH_SERVER_URL_SETTING="$DISPATCH_URL"
  DISPATCH_SIGNIN_SETTINGS=(DISPATCH_DEV_SIGNIN=1 DISPATCH_INSECURE_COOKIE=1)
  if [ "$APPROVE" = true ]; then
    DISPATCH_SERVER_URL_SETTING="https://$APPROVE_HOST"
    DISPATCH_SIGNIN_SETTINGS=()
  fi
}

# shellcheck disable=SC2034 # APPROVE_ENV is the caller's: dev-stack.sh starts the broker with it
approve_broker_setup() {
  [ "$APPROVE" = true ] || return 0
  (umask 077 && openssl ecparam -name prime256v1 -genkey -noout -out "$APPROVE_CA_KEY_FILE" 2>/dev/null)
  openssl req -x509 -new -key "$APPROVE_CA_KEY_FILE" -days 2 -subj "/CN=dev-stack approve proxy" \
    -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign" \
    -out "$APPROVE_CA_FILE" 2>/dev/null
  printf '{"profiles": [{"name": "DISPATCH_APPROVE_TOKEN", "proxy": {"hosts": ["%s"], "headers": ["Authorization"], "kind": "dpop",\n  "allow": %s}}]}\n' \
    "$APPROVE_HOST" "$(approve_allow_list)" >"$APPROVE_PROFILES_FILE"
  chmod 600 "$APPROVE_PROFILES_FILE"
  APPROVE_PROXY_PORT="$(python3 -c "
import socket
s = socket.socket()
s.bind(('127.0.0.1', 0))
print(s.getsockname()[1])
s.close()")"
  APPROVE_PROXY_URL="http://127.0.0.1:${APPROVE_PROXY_PORT}"
  APPROVE_ENV=(
    "BROKER_PROFILES_FILE=$APPROVE_PROFILES_FILE"
    "BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:${APPROVE_PROXY_PORT}"
    "BROKER_AIRLOCK_PROXY_URL=$APPROVE_PROXY_URL"
    "BROKER_AIRLOCK_CA_CERT_FILE=$APPROVE_CA_FILE"
    "BROKER_AIRLOCK_CA_KEY_FILE=$APPROVE_CA_KEY_FILE"
    "BROKER_PROXY_PRIVATE_UPSTREAM=$APPROVE_HOST=http://127.0.0.1:${DISPATCH_PORT}"
    "BROKER_AIRLOCK_TEST_DIAL_ALLOW=127.0.0.1:${DISPATCH_PORT}"
  )
}

# shellcheck disable=SC2154 # awaited is set by dev-stack.sh's await
approve_proxy_check() {
  [ "$APPROVE" = true ] || return 0
  await "the broker's proxy" "$BROKER_PID" "$BROKER_LOG" "$BROKER_LOG" 'its proxy address' airlock_addr_in
  if [ "$awaited" != "127.0.0.1:${APPROVE_PROXY_PORT}" ]; then
    echo "dev-stack: the broker's proxy is on $awaited, not the 127.0.0.1:${APPROVE_PROXY_PORT} this run picked: another process took that port first. Start the run again." >&2
    return 1
  fi
  local state
  state="$(jq -Rnr '[inputs | fromjson? | objects | select(.message == "broker: the approve capability") | .state][0] // empty' "$BROKER_LOG")"
  if [ "$state" != on ]; then
    echo "dev-stack: the broker serves no approve capability (state '${state}'); see $BROKER_LOG" >&2
    return 1
  fi
  echo "dev-stack: approve proxy $APPROVE_PROXY_URL, DISPATCH_APPROVE_TOKEN bound to https://$APPROVE_HOST" >&2
}

approve_exports() {
  [ "$APPROVE" = true ] || return 0
  printf '%s\n' \
    "  export DEV_STACK_APPROVE_HOST=$APPROVE_HOST" \
    "  export DEV_STACK_APPROVE_PROXY_URL=$APPROVE_PROXY_URL" \
    "  export DEV_STACK_APPROVE_CA_FILE=$(printf %q "$APPROVE_CA_FILE")" \
    "  export DEV_STACK_DISPATCH_SERVER_URL=$DISPATCH_SERVER_URL_SETTING"
}
