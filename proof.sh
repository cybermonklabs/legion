#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d); cd packages/envoy; D=cmd/listener
go build -o $W/nats-server github.com/nats-io/nats-server/v2; go build -o $W/natsimage ./internal/testnats/cmd/natsimage; export TESTNATS_SERVER_2_15_4=$W/nats-server LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage PATH=$W:$PATH
echo "== compile"; go test -c -tags testhooks -o $W/l.test ./$D || exit 1; echo "built $(date -u +%T)"
recipe() { rm -rf $W/r; mkdir -p $W/r; for i in $(seq 24); do (cd $D && $W/l.test -test.v -test.count=40 -test.timeout 20m -test.run "^$1\$" > $W/r/$i 2>&1) & done; wait; echo "$1, 24 processes of 40: pass $(cat $W/r/* | grep -c '^--- PASS') fail $(cat $W/r/* | grep -c '^--- FAIL')"; cat $W/r/* | grep -aoE '_test.go:[0-9]+: .{0,140}' | grep -v 'listener log' | sort | uniq -c | sort -rn | head -5; }
echo "== recipe"; recipe TestALossIsToldOnceWhereTheSessionRegistersWhileARelaysRestartMakesItsConsumer; echo "RECIPE done $(date -u +%T)"
recipe TestARelaysStartAsksNothingOfTheConsumerBeforeItsFirstMessage
echo "== end"
