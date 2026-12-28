#!/usr/bin/env bash
# what the last two commits change: vet, the new tests, and three clients that wait too long
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"; E=packages/envoy
step() { local n=$1; shift; echo "=== $n starts"; "$@" 2>&1 | grep -E '^(ok|FAIL|---)|--- FAIL|_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+:|panic' | cut -c1-300 | tail -40; echo "=== $n rc=${PIPESTATUS[0]}"; }
step vet go -C $E vet ./cmd/cipherd ./internal/bus ./internal/cipher/...
step vet-other env GOOS=darwin go -C $E vet ./internal/cipher/logindb
step logindb go -C $E test -count=3 ./internal/cipher/logindb
step race go -C $E test -race -count=1 ./internal/cipher/logindb
step bus go -C $E test -count=5 -run 'TestAConnectionRedialsEachServer|TestAServersRefusalIsNotHidden|TestAConnect|TestADial' ./internal/bus
bun install --frozen-lockfile >/dev/null 2>&1; echo "=== install rc=$?"
grep -c 'tlsRequired || options.tls' node_modules/.bun/nats@2.29.3*/node_modules/nats/lib/src/node_transport.js
step live go -C $E test -count=3 -run 'HeldToItsProjects|CouldNotBeRead|AWordOfItsOwn|BadRow|CountOf' ./cmd/cipherd
O=packages/cipher-client/src/token-client.ts; H='TestATypeScriptHostIsBackOnItsPathByItselfAfterThePathsCouldNotBeRead'; cp $O /tmp/keep.ts
for wrong in 's/token.pathProblem === PATH_TRY_AGAIN ? Math.min(half, landed + PATH_ASK_EVERY_MS) : half/half/' 's/^export const PATH_ASK_EVERY_MS = 30_000;/export const PATH_ASK_EVERY_MS = 90_000;/' 's/^export const PATH_ASK_EVERY_MS = 30_000;/export const PATH_ASK_EVERY_MS = 300_000;/'; do
  sed -i "$wrong" $O; cmp -s $O /tmp/keep.ts && echo "=== WRONG CLIENT NOT PLANTED"; step "wrong client: ${wrong:0:60}" timeout 400 go -C $E test -count=1 -run "$H" ./cmd/cipherd; cp /tmp/keep.ts $O
done
