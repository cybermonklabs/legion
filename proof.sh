#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"
W=$(mktemp -d); (cd packages/envoy && go build -o $W/nats-server github.com/nats-io/nats-server/v2) ; export PATH=$W:$PATH
cd packages/daemon; go test -vet=off -c -o $W/m.test ./internal/intake || { echo "== build failed"; exit 1; }
cd internal/intake
m() { echo "== form ${1:-now}, rtt $2 us, applied $3, unknown $4"; MEASURE_FORM=$1 MEASURE_RTT_US=$2 MEASURE_APPLIED=$3 MEASURE_UNKNOWN=$4 MEASURE_GIVE_UPS=${5:-0} timeout 900 $W/m.test -test.v -test.timeout 14m -test.run '^TestMeasureANewWakeBehindOldOnes$' > $W/out 2>&1; grep -a '^MEASURED' $W/out || tail -25 $W/out | cut -c1-300; }
m one 1000 2000 2000
m "" 1000 20000 0
m ro 1000 20000 0
m one 1000 20000 0
m "" 1000 0 20000
m ro 1000 0 20000
m one 1000 0 20000
echo "== end"
