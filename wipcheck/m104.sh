#!/usr/bin/env bash
# #15027 with #15152 merged in, and the reserve commits: every Go package that either change reaches
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
E=packages/envoy; P=./internal/cipher
step() { local n=$1; shift; echo "=== $n starts"; "$@" 2>&1 | grep -E '^(ok|FAIL|---)|--- FAIL|gave up waiting|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:|panic' | cut -c1-300 | tail -60; echo "=== $n rc=${PIPESTATUS[0]}"; }
step vet go -C $E vet ./cmd/cipherd ./cmd/listener ./cmd/catchup ./cmd/cipher-refgen ./natsurl ./natscred ./natsgrant ./natslayout/... ./listenerwire/... ./presence/... ./internal/bus ./internal/catchup/... ./internal/session ./internal/ciphertoken ./internal/cipherclient $P/... ./infra/core
bun install --frozen-lockfile >/dev/null 2>&1; echo "=== install rc=$?"
step grants go -C $E test -count=1 -timeout 25m ./natsgrant ./natscred ./natsurl ./natsconn ./natslayout ./natslayout/verify ./listenerwire/native ./internal/cipherclient ./internal/ciphertoken $P/natscallout $P/config $P/oauth $P/oauthwire $P/oauthstore $P/sessionpath $P/logindb $P/natshold $P/api ./cmd/cipher-refgen
step catchup go -C $E test -count=1 -timeout 25m ./internal/catchup/... ./cmd/catchup ./presence/... ./internal/session
step rig go -C $E test -count=1 -timeout 25m ./infra/core
R=$(grep '^step live' wipcheck/round10.sh | sed "s/.*-run '\([^']*\)'.*/\1/"); step live go -C $E test -count=1 -timeout 20m -run "$R|Callout|NATSService|Nats" ./cmd/cipherd
step reserve go -C $E test -count=3 -timeout 20m -run 'CouldNotBeRead|TheServerEndsASilent|TheTablesStand|TestAConnectionRedials' ./cmd/cipherd $P/logindb ./internal/bus
(cd packages/envoy-client && bun test --timeout 40000 --preload @legion/test-fixtures/row-deadline src/__tests__/nats-connection-tls.test.ts src/__tests__/nats-redial.test.ts 2>&1 | grep -E '^\(fail|pass$|fail$'); echo "=== ts done"
