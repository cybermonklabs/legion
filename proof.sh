#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
(cd packages/envoy && go build -o "$TMPDIR/natsimage" ./internal/testnats/cmd/natsimage) || exit 2; export LEGION_TEST_NATS_IMAGE_HELPER="$TMPDIR/natsimage"
echo "== the tests with a server from the image"
(cd packages/daemon && go test -vet=off -count=1 -timeout 900s ./internal/daemon -run '^(TestDaemonPermissionsOnRealServers|TestEveryConnectionOfAFreshDaemonDialsAsItsOwn|TestEachFreshGenerationsConnectionIsWatchedForItsReconnect)$' -v 2>&1) > $TMPDIR/o.txt; grep -aE '^\s*--- |^(ok|FAIL|panic)|_test\.go:[0-9]+: ' $TMPDIR/o.txt | cut -c1-400 | head -60
echo "== end"
