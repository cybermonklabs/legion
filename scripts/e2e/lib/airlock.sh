# shellcheck shell=bash disable=SC2154,SC2034 # the caller sets repo, work, airlock_bundle and app_proxy_write_profile; airlock_run is the caller's to read

airlock_ttl() {
  printf '%ss\n' "$((21599 - $(date +%s) / 3600 % 8))"
}

airlock_run=()
airlock_daemon_run() {
  # shellcheck disable=SC2016 # the expansions are the sh's own, inside the proxy run
  airlock_run=(agent-secrets "$app_proxy_write_profile" --target "$repo" --ttl "$(airlock_ttl)" --reason "$1" --
    sh -c '[ -n "${GIT_SSL_CAINFO-}" ] || { echo "the airlock run gave the daemon no GIT_SSL_CAINFO to copy to $1" >&2; exit 1; }
grant=${GIT_SSL_CAINFO%/*} && grant=${grant##*/} && printf "%s\n" "${grant%.*}" >"$2" &&
cp -- "$GIT_SSL_CAINFO" "$1" && shift 2 && exec "$@"' sh "$airlock_bundle" "$work/airlock-grant")
}
