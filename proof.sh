#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d); cd packages/envoy
go build -o $W/nats-server github.com/nats-io/nats-server/v2; go build -o $W/natsimage ./internal/testnats/cmd/natsimage; export TESTNATS_SERVER_2_15_4=$W/nats-server LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage PATH=$W:$PATH
echo "== vet"; go vet -tags testhooks ./cmd/listener ./internal/cipher/natscallout 2>&1 | grep -vE '^#|downloading' | head; echo "exit ${PIPESTATUS[0]}"
load() { local dir=$1 re=$2 n=$3 p=$4; go test -race -vet=off -tags testhooks -c -o $W/t.test ./$dir || return; mkdir -p $W/r; rm -f $W/r/*; seq $n | (cd $dir && xargs -P $p -I{} sh -c "timeout 600 $W/t.test -test.run '$re' -test.count=1 -test.timeout 9m > $W/r/{} 2>&1 || touch $W/r/{}.bad"); echo "$dir $re: $n runs, $p at a time, failed $(ls $W/r/*.bad 2>/dev/null | wc -l)"; for b in $(ls $W/r/*.bad 2>/dev/null | head -3); do grep -aE -- '--- FAIL|_test.go:[0-9]+: ' ${b%.bad} | head -6 | cut -c1-260; done; }
echo "== loaded"; load cmd/listener '^(TestALossIsToldOnceWhereTheSessionRegistersWhileARelaysRestartMakesItsConsumer|TestARelaysStartAsksNothingOfTheConsumerBeforeItsFirstMessage)$' 480 48
load internal/cipher/natscallout '^TestLoginLevelLoop' 480 40
echo "== whole rows of the file"; go test -race -vet=off -tags testhooks -count=1 -timeout 1200s ./cmd/listener -run 'Expir|Loss|Start|Gap' 2>&1 | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | head -20 | cut -c1-240; echo "== end"
