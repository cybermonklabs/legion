#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; cd packages/daemon
W=$(mktemp -d); go build -o $W/nats-server github.com/nats-io/nats-server/v2; export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd ../envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
go test -vet=off -c -o $W/d.test ./internal/daemon || exit 2; cd internal/daemon; $W/d.test -test.list '.*' | grep -E '^Test' > $W/all; echo "tests $(wc -l < $W/all)"; split -n r/8 -d $W/all $W/part.
for p in $W/part.0*; do ( R="^($(paste -sd'|' $p))\$"; timeout 3000 $W/d.test -test.v -test.parallel 4 -test.timeout 2900s -test.run "$R" > $p.log 2>&1; echo "part ${p##*.} exit $?" ) & done; wait
cat $W/part.*.log > $W/log; echo "== top-level: pass $(grep -acE '^--- PASS: Test' $W/log) fail $(grep -acE '^--- FAIL: Test' $W/log) skip $(grep -acE '^--- SKIP: Test' $W/log)"; grep -aE '^panic|test timed out' $W/log | head -5; echo "== fails"; grep -aE '^--- FAIL: Test' $W/log | sed -E 's/ \([0-9.]+s\)//' | sort -u; echo "== end"
