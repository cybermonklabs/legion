#!/usr/bin/env bash
# l7.sh new|old: L7's row "a few real TypeScript clients have had no login service for 15 minutes": with the change, or with the old longest wait of 5 minutes
exec 2>&1; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"; F=packages/cipher-client/src/token-client.ts
grep -q "RETRY_MAX_WAIT_MS = 60_000;" $F || { echo "NOT THE CHANGE"; exit 1; }
if [ "$1" = old ]; then sed -i 's/^export const RETRY_MAX_WAIT_MS = 60_000;/export const RETRY_MAX_WAIT_MS = 5 * 60_000;/' $F; grep -q "RETRY_MAX_WAIT_MS = 5 \* 60_000;" $F || { echo "NO CONTROL"; exit 1; }; fi
echo "commit $(git rev-parse HEAD), parents $(git log -1 --format=%P)"; echo "changed for this run:"; git diff --stat -- packages scripts | cat; git diff -- $F | grep '^[-+]'; bun install --frozen-lockfile 2>&1 | tail -1
cp wipcheck/l7_probe_live_test.go.txt packages/envoy/cmd/cipherd/l7_probe_live_test.go; cd packages/envoy && go test -count=1 -v -timeout 45m -run '^TestProbeL7' ./cmd/cipherd | grep -E 'L7 |^(---|PASS|FAIL|ok|panic)|l7_probe|trading again|"event"' | cut -c1-330; echo "test rc ${PIPESTATUS[0]}"
