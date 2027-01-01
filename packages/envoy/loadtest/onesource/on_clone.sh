#!/usr/bin/env bash
set -euo pipefail
: "${BUILDS:?}" "${SERVERS:?}" "${DATABASE_HOST:?}" "${DATABASE_PASSWORD_FILE:?}" "${NATS:?}" "${FILE_SEARCH:?all or off, as the copy was made}"
W=${W:-/work}; L=$W/log; B=$W/bin; OUT=$W/out; SILENT=1
umask 077
mkdir -p "$B" "$L" "$OUT"
# shellcheck source=packages/envoy/loadtest/onesource/services.sh
source "$(dirname "$0")/services.sh"

for one in loadgen fixturebuckets dev-oidc-issuer; do ln -sf "$(command -v "$one")" "$B/$one"; done
ln -sf "$SERVERS/envoy-listener" "$B/envoy-listener"
servers=()
for build in $BUILDS; do servers+=(-server "$build=$SERVERS/$build/envoy-dispatch"); done
password=$(jq -Rrs 'rtrimstr("\n") | @uri' "$DATABASE_PASSWORD_FILE")
printf 'postgres://%s:%s@%s:%s/%s?sslmode=%s' "${DATABASE_USER:-dispatch}" "$password" "$DATABASE_HOST" "${DATABASE_PORT:-5432}" "${DATABASE_NAME:-dispatch}" "${DATABASE_SSLMODE:-require}" >"$W/clone"
unset password

step "services"
services
step "values-kept"
"$B/loadgen" values-kept -masked -database-file "$W/clone" "${servers[@]}" -environment-file "$W/environment" -agent-token-file "$W/agent" -dir "$OUT" "$@"
step "done"
