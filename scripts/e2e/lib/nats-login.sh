# shellcheck shell=bash disable=SC2154,SC2034 # work, evidence and nats_url are the caller's (lib/rig.sh); the arrays are the caller's to read

nats_login_seed=
nats_login_natsd_args=()
nats_login_listener_env=()
nats_login_dispatch_env=()
nats_login_role_service_env=()
nats_login_calloutd_args=()
nats_login_session_env=()
calloutd_pid=
role_service_pid=
role_service_url=

nats_login_build() {
  local stamp
  mkdir -p "$1"
  stamp=$("$root/packages/envoy/scripts/nats-server-stamp.sh") || fail "nats-server-stamp.sh failed"
  # shellcheck disable=SC2086 # the stamp is the build's flags, one word a line
  go -C "$root/packages/envoy" build $stamp -o "$1/" ./internal/testnats/cmd/natsd \
    ./internal/testnats/cmd/fixturebuckets ./internal/testnats/cmd/calloutd || fail "natsd, fixturebuckets or calloutd did not build"
  go -C "$root/packages/envoy" build -o "$1/envoy-role-service" ./cmd/role-service || fail "./cmd/role-service did not build"
}

_nats_login_account() { printf 'system:serviceaccount:e2e:%s' "$1"; }

nats_login_listener_token() { printf '%s' "$work/nats-login/tokens/$(_nats_login_account "listener-$1")"; }

nats_login_prepare() {
  local machine=$1 dir=$work/nats-login name token listeners=
  (
    umask 077
    mkdir -p "$dir/tokens" "$dir/grants"
    for name in "${@/#/listener-}" dispatch role-service; do
      token=$dir/tokens/$(_nats_login_account "$name")
      [ -s "$token" ] || od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$token"
    done
    jq -n '["notifications.>", "envoy.>", "agentstream.>", "$JS.>", "$KV.>", "_INBOX.>", "_INBOX_envoy.>"]
      | {Publish: ., Subscribe: .}' >"$dir/grants/listener.json"
  ) || { echo "could not make the services' sign-ins under $dir" >&2; return 1; }
  for name in "$@"; do listeners+="listener/$name/*=$(_nats_login_account "listener-$name") "; done
  nats_login_seed=$dir/static.seed
  nats_login_natsd_args=(-callout-keys "$dir/keys" -callout-static-seed "$nats_login_seed")
  nats_login_calloutd_args=(-keys "$dir/keys" -service-tokens "$dir/tokens" -service-grants "$dir/grants"
    -services "${listeners}dispatch/$machine/*=$(_nats_login_account dispatch) role-service/-/*=$(_nats_login_account role-service) role-storage/-/*=$(_nats_login_account role-service)")
  nats_login_listener_env=(NATS_SERVICE_TOKEN_FILE="$(nats_login_listener_token "$machine")"
    ENVOY_MACHINE_ID="$machine" ENVOY_DISPATCH_ENDPOINTS=on)
  nats_login_dispatch_env=(NATS_SERVICE_TOKEN_FILE="$dir/tokens/$(_nats_login_account dispatch)"
    ENVOY_MACHINE_ID="$machine")
  nats_login_role_service_env=(NATS_SERVICE_TOKEN_FILE="$dir/tokens/$(_nats_login_account role-service)")
  nats_login_session_env=(NATS_NKEY_SEED_FILE="$nats_login_seed")
}

nats_login_serve() {
  FIXTUREBUCKETS_NKEY_SEED_FILE=$nats_login_seed \
    provision_fixture_buckets "$1/fixturebuckets" "$nats_url" "$evidence/logs/fixturebuckets.log" \
    -dispatch-endpoints -role-stores "${@:2}"
  start_process calloutd "$1/calloutd" -nats "$nats_url" "${nats_login_calloutd_args[@]}"
  await_start calloutd "$calloutd_pid" 60 "calloutd to answer sign-ins" \
    grep -qF 'calloutd: ready' "$evidence/logs/calloutd.log"
}

_listener_takes_roles() {
  curl -fsS --max-time 5 "$1/metrics" | grep -q '^envoy_listener_role_pass_subscribed 1$'
}

start_role_service() {
  local address=${nats_url#nats://}
  address=${address%:*}:9040
  role_service_url=http://$address
  start_with_settings role_service NATS_URLS="$nats_url" ENVOY_ROLE_LISTEN_ADDR="$address" \
    "${nats_login_role_service_env[@]}" -- "$1/envoy-role-service"
  await_start role_service "$role_service_pid" 60 "the role service to be ready" \
    curl -fsS --max-time 5 "$role_service_url/readyz"
  until_true 60 "the listener to take the role service's messages" _listener_takes_roles "$2"
}
