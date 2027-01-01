# shellcheck shell=bash
# shellcheck disable=SC2154

step() { echo "STEP $(date -u +%FT%TZ) $*"; }
secret() { od -An -N24 -tx1 /dev/urandom | tr -d ' \n'; }
pids=()
start() {
  local name=$1
  shift
  (
    given=()
    while [[ $1 == *=* ]]; do
      given+=("$1")
      shift
    done
    while read -r one; do unset "$one"; done < <(compgen -e)
    export "${given[@]}"
    exec "$@"
  ) >>"$L/$name.log" 2>&1 </dev/null &
  pids+=($!)
}
ended() {
  local rc=$?
  trap - EXIT
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  [ "$rc" = 0 ] || [ -n "${SILENT:-}" ] || for f in "$L"/*.log; do echo "---- $f"; tail -n 20 "$f" | cut -c1-400; done
  exit "$rc"
}
trap ended EXIT
within() {
  local end=$((SECONDS + $1))
  shift
  until "$@" >/dev/null 2>&1; do
    [ $SECONDS -lt $end ] || { echo "not in time: $*"; return 1; }
    sleep 1
  done
}

services() {
  [[ $NATS != *@* ]] || { echo "NATS holds a login, which the arguments of a program would show"; return 1; }
  mkdir -p "$W/home" "$W/tmp" "$W/web" "$W/certs"
  "$B/fixturebuckets" -url "$NATS"
  token=$(secret) agent=$(secret)
  base=("PATH=$PATH" "HOME=$W/home" "TMPDIR=$W/tmp" "GOMAXPROCS=${GOMAXPROCS:-6}")
  who=system:serviceaccount:loadtest:dispatch aud=envoy-listener-loadtest
  start issuer "${base[@]}" "$B/dev-oidc-issuer" --token "$aud=$who=$W/issuer-token"
  within 30 grep -q 'issuer listening url=' "$L/issuer.log"
  issuer=$(grep -o 'issuer listening url=[^ ]*' "$L/issuer.log" | tail -n1 | cut -d= -f2-)
  start listener "${base[@]}" PORT=17701 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=infra10253 "NATS_URLS=$NATS" "ENVOY_API_TOKEN=$token" \
    "ENVOY_OIDC_ISSUER=$issuer" "ENVOY_OIDC_AUDIENCE=$aud" "ENVOY_DISPATCH_PRINCIPAL=$who" "$B/envoy-listener"
  printf 'Authorization: Bearer %s' "$token" >"$W/listener-header"
  within 60 curl -fsS --max-time 2 -H "@$W/listener-header" http://127.0.0.1:17701/v1/sessions
  secret >"$W/chat-token"
  start chat "${base[@]}" "$B/loadgen" stub-chat -listen 127.0.0.1:17702 -token-file "$W/chat-token" -cert-out "$W/certs/chat.pem" -latency 3s \
    -no-record 'made-up rows' -gateway-latency 1s -gateway-no-record 'made-up rows'
  within 30 test -s "$W/certs/chat.pem"
  printf '%s' "$agent" >"$W/agent"
  printf '%s\n' "${base[@]}" "DISPATCH_AGENT_TOKEN=$agent" DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    "DISPATCH_WEB_DIST=$W/web" "NATS_URLS=$NATS" ENVOY_MACHINE_ID=infra10253 ENVOY_URL=http://127.0.0.1:17701 "ENVOY_TOKEN=$token" \
    "ENVOY_ACCOUNT_TOKEN_FILE=$W/issuer-token" DISPATCH_COMMAND_BAR_MODEL_KIND=anthropic \
    DISPATCH_COMMAND_BAR_MODEL_ENDPOINT=https://127.0.0.1:17702/command-bar DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT=claude-opus-5-5 \
    "DISPATCH_COMMAND_BAR_MODEL_KEY_FILE=$W/chat-token" DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE=200000 "SSL_CERT_DIR=$W/certs" "DISPATCH_FILE_SEARCH=$FILE_SEARCH" >"$W/environment"
}
