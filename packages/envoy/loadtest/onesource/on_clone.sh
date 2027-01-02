#!/usr/bin/env bash
set -euo pipefail
: "${BUILDS:?}" "${SERVERS:?}" "${DATABASE_HOST:?}" "${DATABASE_PASSWORD_FILE:?}" "${NATS:?}" "${FILE_SEARCH:?all or off, as the copy was made}"
PROGRAM=${PROGRAM:-values-kept}; W=${W:-/work}; L=$W/log; B=$W/bin; OUT=$W/out; SILENT=1
umask 077
mkdir -p "$B" "$L" "$OUT"
# shellcheck source=packages/envoy/loadtest/onesource/services.sh
source "$(dirname "$0")/services.sh"

for one in loadgen fixturebuckets dev-oidc-issuer; do ln -sf "$(command -v "$one")" "$B/$one"; done
ln -sf "$SERVERS/envoy-listener" "$B/envoy-listener"
servers=() next=()
for build in $BUILDS; do servers+=(-server "$build=$SERVERS/$build/envoy-dispatch"); done
for build in ${THEN:-}; do next+=(-server "$build=$SERVERS/$build/envoy-dispatch"); done
password=$(jq -Rrs 'rtrimstr("\n") | @uri' "$DATABASE_PASSWORD_FILE")
printf 'postgres://%s:%s@%s:%s/%s?sslmode=%s' "${DATABASE_USER:-dispatch}" "$password" "$DATABASE_HOST" "${DATABASE_PORT:-5432}" "${DATABASE_NAME:-dispatch}" "${DATABASE_SSLMODE:-require}" >"$W/clone"
unset password

step "services"
services
if [ "$PROGRAM" = one-source-lists ]; then
  step "part 3 of $PROGRAM"
  exec "$B/loadgen" one-source-lists -masked -clone-file "$W/clone" -environment-file "$W/environment" -agent-token-file "$W/agent" "${servers[@]}" -dir "$OUT" -record "$OUT/record" "$@"
fi
step "values-kept"
kept=("$B/loadgen" values-kept -masked -database-file "$W/clone" -environment-file "$W/environment" -agent-token-file "$W/agent")
"${kept[@]}" "${servers[@]}" -dir "$OUT" "$@"
if [ -n "${THEN:-}" ]; then
  step "values-kept goes on with $THEN"
  mkdir -p "$OUT/then"
  # shellcheck disable=SC2086
  "${kept[@]}" "${next[@]}" -dir "$OUT/then" -own-short-answers ${THEN_FLAGS:-}
fi
step "done"
