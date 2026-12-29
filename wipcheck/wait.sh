#!/usr/bin/env bash
# wait.sh: the longest wait of the TypeScript client's retry loop, live and by its tests, and with the old 5 minutes as control
exec 2>&1; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
F=packages/cipher-client/src/token-client.ts; grep -q "RETRY_MAX_WAIT_MS = 60_000;" $F || { echo "NOT THE CHANGE"; exit 1; }; bun install --frozen-lockfile 2>&1 | tail -1
cp wipcheck/wait_probe_live_test.go.txt packages/envoy/cmd/cipherd/wait_probe_live_test.go; K=$(mktemp -d); (cd packages/envoy && go test -c -o $K/p.test ./cmd/cipherd) || exit 1
P() { (cd packages/envoy/cmd/cipherd; $K/p.test -test.v -test.count=1 -test.timeout 20m -test.run TestProbeATypeScriptHost 2>&1 | grep -E 'PROBE|_test\.go:[0-9]+: |^(---|PASS|FAIL|panic)|trading again|no answer|"event"' | cut -c1-330); }
U() { (cd packages/cipher-client; env -u AGENT -u CLAUDECODE bun test --timeout 60000 src/__tests__/retry-loop.test.ts src/__tests__/trade-progress.test.ts 2>&1 | grep -E '^\(fail|^ *[0-9]+ (pass|fail)' | sort -u | cut -c1-260); }
for d in cipher-client envoy-client claude-envoy pi-envoy; do (cd packages/$d; bun run typecheck 2>&1 | grep -E 'error TS' | cut -c1-200; echo "types $d"); done
echo "== as written"; U; P
(cd packages/cipher-client; env -u AGENT -u CLAUDECODE bun run test 2>&1 | grep -E '^\(fail|^ *[0-9]+ (pass|fail)' | sort -u | cut -c1-240)
(cd packages/envoy-client; env -u AGENT -u CLAUDECODE bun test --timeout 60000 --preload @legion/test-fixtures/row-deadline $(ls src/__tests__/nats-*.test.ts src/token-file-credential.test.ts) 2>&1 | grep -E '^\(fail|^ *[0-9]+ (pass|fail)' | sort -u | cut -c1-240)
echo "== control: 5 minutes"; sed -i 's/^export const RETRY_MAX_WAIT_MS = 60_000;/export const RETRY_MAX_WAIT_MS = 5 * 60_000;/' $F; grep -q "RETRY_MAX_WAIT_MS = 5 \* 60_000;" $F || { echo "NO CONTROL"; exit 1; }; U; P; git checkout -q -- $F; echo wait-done
