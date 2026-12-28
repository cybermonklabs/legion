# shellcheck shell=bash disable=SC2154,SC2034 # root, work and evidence are the caller's (lib/rig.sh); the arrays are the caller's to read

dispatch_identity_audience=envoy-listener-e2e
dispatch_identity_principal=system:serviceaccount:e2e:dispatch
dispatch_identity_listener_env=()
dispatch_identity_dispatch_env=()
dispatch_identity_issuer_pid=
dispatch_identity_issuer_bin=
dispatch_identity_issuer_url=

# Each argument goes to dev-oidc-issuer beside Dispatch's own token.
dispatch_identity_start() {
  local token_file="$work/dispatch-listener-token" log="$evidence/logs/dispatch_identity_issuer.log" url
  local issuer=$dispatch_identity_issuer_bin
  if [ -z "$issuer" ]; then
    mkdir -p "$work/bin"
    issuer=$work/bin/dev-oidc-issuer
    go -C "$root/packages/envoy" build -o "$issuer" ./cmd/dev-oidc-issuer ||
      fail "./cmd/dev-oidc-issuer did not build"
  fi
  start_process dispatch_identity_issuer "$issuer" \
    --token "$dispatch_identity_audience=$dispatch_identity_principal=$token_file" "$@"
  await_start dispatch_identity_issuer "$dispatch_identity_issuer_pid" 60 "dev-oidc-issuer to report its URL" \
    grep -q 'issuer listening url=' "$log"
  url=$(sed -n 's/.*issuer listening url=\([^ ]*\).*/\1/p' "$log" | head -n1)
  [ -n "$url" ] || fail "dev-oidc-issuer reported no URL in $log"
  [ -s "$token_file" ] || fail "dev-oidc-issuer wrote no token into $token_file"
  dispatch_identity_issuer_url=$url
  dispatch_identity_listener_env=(
    ENVOY_OIDC_ISSUER="$url"
    ENVOY_OIDC_AUDIENCE="$dispatch_identity_audience"
    ENVOY_DISPATCH_PRINCIPAL="$dispatch_identity_principal"
  )
  dispatch_identity_dispatch_env=(ENVOY_ACCOUNT_TOKEN_FILE="$token_file")
  note "Dispatch's identity at the listener: $dispatch_identity_principal, minted by dev-oidc-issuer at $url"
}
