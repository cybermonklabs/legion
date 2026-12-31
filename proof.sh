#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
cd packages/daemon; go test -vet=off -count=5 -timeout 600s ./internal/daemon -run '^TestAClaimWorkingAnEarlierEntryIsSentItsRowsEntryOnceThatTaskIsRetired$' -v 2>&1 | tr -d '\026' | grep -aE '^--- |hook|_test\.go:[0-9]+: ' | grep -v healthz | cut -c1-260 | sort | uniq -c | head -8; echo '== end'
