#!/usr/bin/env bash
# l7.sh new|old: L7's row "a few real TypeScript clients have had no login service for 15 minutes": with the change, or with the old longest wait of 5 minutes
exec 2>&1; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"; F=packages/cipher-client/src/token-client.ts
grep -q "RETRY_MAX_WAIT_MS = 60_000;" $F || { echo "NOT THE CHANGE"; exit 1; }
if [ "$1" = old ]; then sed -i 's/^export const RETRY_MAX_WAIT_MS = 60_000;/export const RETRY_MAX_WAIT_MS = 5 * 60_000;/' $F; grep -q "RETRY_MAX_WAIT_MS = 5 \* 60_000;" $F || { echo "NO CONTROL"; exit 1; }; fi
echo "commit $(git rev-parse HEAD), parents $(git log -1 --format=%P)"; echo "changed for this run:"; git diff --stat -- packages scripts | cat; git diff -- packages scripts; bun install --frozen-lockfile 2>&1 | tail -1
git diff --name-only | grep -v '^packages/cipher-client/src/token-client.ts$' && { echo "ANOTHER FILE DIFFERS"; exit 1; }
cp wipcheck/l7_probe_live_test.go.txt packages/envoy/cmd/cipherd/l7_probe_live_test.go; O=$(mktemp); (cd packages/envoy && go test -count=1 -v -timeout 45m -run '^TestProbeL7' ./cmd/cipherd) > $O 2>&1; rc=$?; cat $O; echo "=== go test rc $rc"
T=TestProbeL7EachClientIsInAgainTwoMinutesAfterFifteenWithoutALoginService; bad=0
grep -qE '^panic|test timed out|\[build failed\]|gave up waiting' $O && { echo "=== broken run"; bad=1; }
for c in 0 1 2; do
  grep -qE "L7 client $c was in again" $O || { echo "=== client $c was never seen in again"; bad=1; }
  if [ "$1" = old ]; then grep -qE "^ *--- FAIL: $T/client-$c " $O && grep -qE "L7 client $c needed .* want 2 minutes at most" $O || { echo "=== client $c did not miss the 2 minutes"; bad=1; }
  else grep -qE "^ *--- PASS: $T/client-$c " $O || { echo "=== client $c did not pass"; bad=1; }; fi
done
if [ "$1" = old ]; then [ $rc = 1 ] || bad=1; else [ $rc = 0 ] || bad=1; fi
echo "=== VERDICT $1: $([ $bad = 0 ] && echo as expected || echo NOT as expected)"; exit $bad
