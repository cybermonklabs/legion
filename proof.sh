#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"
W=$(mktemp -d); (cd packages/envoy && go build -o $W/nats-server github.com/nats-io/nats-server/v2); export PATH="$W:$PATH" TESTNATS_SERVER_2_15_4=$W/nats-server; cd packages/envoy; D=internal/cipher/natscallout
go test -race -vet=off -tags testhooks -c -o /tmp/lvl.test ./$D && echo "built with race"; cd $D
echo "== TestLoginLevelLoopReadsTheHubsRefusals, 64 at a time"; for i in $(seq 64); do ( for n in $(seq 6); do /tmp/lvl.test -test.run '^TestLoginLevelLoopReadsTheHubsRefusals$' -test.count=30 > /tmp/r.$i.$n 2>&1; done ) & done; wait
echo "fails $(cat /tmp/r.* | grep -c -- '--- FAIL') of $((64*6*30))"; cat /tmp/r.* | grep -aE 'level_hub_test.go:[0-9]+|Error:|expected|actual|gave up|panic|Messages' | sed -E 's/^\s+//; s/[0-9]{4,}/N/g' | sort | uniq -c | sort -rn | head -20; F=$(grep -lE -- '--- FAIL' /tmp/r.* | head -1); [ -n "$F" ] && grep -vE '^\s*$' $F | cut -c1-300 | head -70; echo "== end"
