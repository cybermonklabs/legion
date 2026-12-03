# shellcheck shell=bash disable=SC2154,SC2034 # the stage wrapper uses root, work and evidence from lib/rig.sh; the env arrays are for callers
# Dispatch's own identity at the Envoy listener, for a proof that runs both, as a deployment
# gives Dispatch one: a send for a `role:` route carries its role mark, which the listener takes from
# Dispatch's verified identity alone, and a Dispatch with no identity refuses every such send. It runs
# packages/envoy/cmd/dev-oidc-issuer, the local stand-in for a cluster's ServiceAccount token issuer,
# which writes Dispatch's token into a file and rewrites it before it lapses, as a kubelet rewrites
# a projected token.
#
# Sourced, never run. Stage proofs call dispatch_identity_start with lib/rig.sh's process helpers.
# Other proofs call dispatch_identity_prepare, start dispatch_identity_issuer_cmd with their own
# process helper, wait for dispatch_identity_ready LOG, then call dispatch_identity_configure LOG.
# Both paths set two arrays for the callers' isolated environments:
#   dispatch_identity_listener_env  ENVOY_OIDC_ISSUER, ENVOY_OIDC_AUDIENCE and ENVOY_DISPATCH_PRINCIPAL,
#                                   for each listener Dispatch calls
#   dispatch_identity_dispatch_env  ENVOY_ACCOUNT_TOKEN_FILE, for Dispatch
# Stage listeners also take their existing shared token (ENVOY_API_TOKEN) for sessions. The
# issuer's key lives in its memory alone, so each proof keeps it up until teardown.

dispatch_identity_audience=envoy-listener-e2e
dispatch_identity_principal=system:serviceaccount:e2e:dispatch
# Empty until dispatch_identity_configure fills them.
dispatch_identity_listener_env=()
dispatch_identity_dispatch_env=()
# The issuer's pid once started; each proof's cleanup stops it beside its listener (stop_pid).
dispatch_identity_issuer_pid=
dispatch_identity_issuer_cmd=()
dispatch_identity_token_file=

dispatch_identity_prepare() {
  local issuer="$2/bin/dev-oidc-issuer"
  mkdir -p "$2/bin"
  go -C "$1/packages/envoy" build -o "$issuer" ./cmd/dev-oidc-issuer ||
    fail "./cmd/dev-oidc-issuer did not build"
  dispatch_identity_token_file="$2/dispatch-listener-token"
  dispatch_identity_issuer_cmd=(
    "$issuer" --token "$dispatch_identity_audience=$dispatch_identity_principal=$dispatch_identity_token_file"
  )
}

dispatch_identity_ready() { grep -q 'issuer listening url=' "$1"; }

dispatch_identity_configure() {
  local log=$1 url
  url=$(sed -n 's/.*issuer listening url=\([^ ]*\).*/\1/p' "$log" | head -n1)
  [ -n "$url" ] || fail "dev-oidc-issuer reported no URL in $log"
  [ -s "$dispatch_identity_token_file" ] || fail "dev-oidc-issuer wrote no token into $dispatch_identity_token_file"
  dispatch_identity_listener_env=(
    ENVOY_OIDC_ISSUER="$url"
    ENVOY_OIDC_AUDIENCE="$dispatch_identity_audience"
    ENVOY_DISPATCH_PRINCIPAL="$dispatch_identity_principal"
  )
  dispatch_identity_dispatch_env=(ENVOY_ACCOUNT_TOKEN_FILE="$dispatch_identity_token_file")
  note "Dispatch's identity at the listener: $dispatch_identity_principal, minted by dev-oidc-issuer at $url"
}

dispatch_identity_start() {
  local log="$evidence/logs/dispatch_identity_issuer.log"
  dispatch_identity_prepare "$root" "$work"
  start_process dispatch_identity_issuer "${dispatch_identity_issuer_cmd[@]}"
  await_start dispatch_identity_issuer "$dispatch_identity_issuer_pid" 60 "dev-oidc-issuer to report its URL" \
    dispatch_identity_ready "$log"
  dispatch_identity_configure "$log"
}
