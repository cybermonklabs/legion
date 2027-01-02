#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd -P)
refuse() { printf 'host-records-relay: %s\n' "$*" >&2; exit 2; }
case ${1:-} in
  --help|-h)
    printf '%s\n' 'usage: host-records-relay.sh [--host pi|claude|codex] --case startup|conformance|handled|repeat|outage|upgrade|lost-record|follows|origin|stop|gap|expiry|receipt-time|event-restore|all [--schedule name] [--base exact-commit] --evidence-dir directory'
    exit 0 ;;
esac
command -v bun >/dev/null 2>&1 || refuse 'required executable bun is not on PATH'
if [ "${HOST_RECORDS_VALIDATE_ONLY:-}" = 1 ]; then
  exec bun "$root/scripts/e2e/host-records-relay.ts" "$@"
fi
HOST_RECORDS_VALIDATE_ONLY=1 bun "$root/scripts/e2e/host-records-relay.ts" "$@" >/dev/null
[ "$(uname -s)" = Linux ] || refuse 'the packed host proof needs native Linux'
for tool in bun go npm psql jq curl python3 setsid sha256sum tar git tmux; do
  command -v "$tool" >/dev/null 2>&1 || refuse "required executable $tool is not on PATH"
done
[ -n "${LEGION_TEST_PG_DSN:-}" ] || refuse 'LEGION_TEST_PG_DSN must name an isolated loopback PostgreSQL with pgvector'
[ -d "$root/node_modules" ] && [ -f "$root/scripts/node_modules/@nats-io/transport-node/package.json" ] || refuse 'install the checked-out frozen Bun workspace before running this driver'
exec bun "$root/scripts/e2e/host-records-relay.ts" "$@"
