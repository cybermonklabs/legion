#!/usr/bin/env bash
# #15027's head merged with main: vet, and the Go packages where both sides changed something
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
E=packages/envoy; P=./internal/cipher
step() { local n=$1; shift; echo "=== $n starts"; "$@" 2>&1 | grep -E '^(ok|FAIL|---)|--- FAIL|gave up waiting|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:|panic' | cut -c1-300 | tail -60; echo "=== $n rc=${PIPESTATUS[0]}"; }
step vet go -C $E vet ./cmd/cipherd ./cmd/listener ./cmd/cipher-refgen ./natsurl ./natscred ./natsgrant ./natslayout/... ./listenerwire/... ./internal/bus ./internal/ciphertoken ./internal/cipherclient $P/... ./infra/core
bun install --frozen-lockfile >/dev/null 2>&1; echo "=== install rc=$?"
step grants go -C $E test -count=1 -timeout 25m ./natsgrant ./natscred ./natsurl ./natsconn ./natslayout ./internal/bus ./internal/cipherclient $P/natscallout $P/config $P/oauth $P/sessionpath $P/logindb $P/natshold $P/api ./infra/core
R=$(grep '^step live' wipcheck/round10.sh | sed "s/.*-run '\([^']*\)'.*/\1/"); step live go -C $E test -count=1 -timeout 20m -run "$R" ./cmd/cipherd
