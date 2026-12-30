#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; W=$(mktemp -d); cd packages/envoy; D=internal/cipher/natscallout
export BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"
go build -o $W/nats-server github.com/nats-io/nats-server/v2; export TESTNATS_SERVER_2_15_4=$W/nats-server PATH=$W:$PATH
echo "== loaded"; go test -race -vet=off -tags testhooks -c -o $W/t.test ./$D; mkdir -p $W/r; seq 1000 | (cd $D && xargs -P 40 -I{} sh -c "timeout 400 $W/t.test -test.run '^TestLoginLevelLoop' -test.count=1 -test.v -test.timeout 5m > $W/r/{} 2>&1; c=\$?; [ \$c = 0 ] || echo \$c > $W/r/{}.bad"); echo "group ^TestLoginLevelLoop: 1000 runs, 40 at a time, failed $(ls $W/r/*.bad 2>/dev/null | wc -l)"
for b in $(ls $W/r/*.bad 2>/dev/null | head -8); do echo "---- exit $(cat $b), $(wc -l < ${b%.bad}) lines"; grep -naE -- '--- FAIL|^panic|fatal|DATA RACE|_test.go:[0-9]+|Error:|signal|cannot|timed out' ${b%.bad} | head -14 | cut -c1-260; echo ".. tail"; tail -6 ${b%.bad} | cut -c1-240; done; echo "== end"
