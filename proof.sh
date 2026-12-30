#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d); cd packages/envoy; D=cmd/listener
go build -o $W/nats-server github.com/nats-io/nats-server/v2; go build -o $W/natsimage ./internal/testnats/cmd/natsimage; export TESTNATS_SERVER_2_15_4=$W/nats-server LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage PATH=$W:$PATH
T='^(TestALossIsToldOnceWhereTheSessionRegistersWhileARelaysRestartMakesItsConsumer|TestARelaysStartAsksNothingOfTheConsumerBeforeItsFirstMessage)$'
mkdir -p $W/new $W/old; cp $D/expiry_start_test.go $D/expiry_walk_test.go $D/api.go $D/session_relay_test.go $W/new/
B=$(git rev-parse HEAD~2); git show $B:packages/envoy/$D/expiry_start_test.go > $W/old/expiry_start_test.go && git show $B:packages/envoy/$D/expiry_walk_test.go > $W/old/expiry_walk_test.go || echo "NO OLD"
echo "== compile"; go vet -tags testhooks ./$D 2>&1 | grep -vE '^#|downloading' | head; echo "COMPILED ${PIPESTATUS[0]}"
load() { rm -rf $W/r; mkdir -p $W/r; seq $2 | (cd $D && xargs -P $3 -I{} sh -c "timeout 400 $W/$1.test -test.run '$T' -test.count=1 -test.timeout 5m > $W/r/{} 2>&1 || touch $W/r/{}.bad"); echo "$1: $2 runs, $3 at a time, failed $(ls $W/r/*.bad 2>/dev/null | wc -l)"; cat $W/r/* 2>/dev/null | grep -aoE '_test.go:[0-9]+: .{0,120}' | grep -v 'listener log' | sort | uniq -c | sort -rn | head -4; }
go test -race -vet=off -tags testhooks -c -o $W/new.test ./$D || exit 1
echo "== loaded, repaired"; load new 32 32
echo "FIRST32 done"; load new 480 48
cp $W/old/* $D/; go test -race -vet=off -tags testhooks -c -o $W/old.test ./$D; cp $W/new/expiry_*_test.go $D/
echo "== loaded, main as it is"; load old 32 32
echo "== with the two delays"; sed -i 's/^\t\t\tholds := d.known.LeaderHoldsAdmission(/\t\t\ttime.Sleep(60 * time.Millisecond)\n&/' $D/api.go; sed -i 's/^\t\tstandIn.frames <- frame$/\t\ttime.Sleep(300 * time.Millisecond)\n&/' $D/session_relay_test.go; git diff --stat -- $D | tail -3
go test -vet=off -tags testhooks -c -o $W/newd.test ./$D; cp $W/old/* $D/; go test -vet=off -tags testhooks -c -o $W/oldd.test ./$D; cp $W/new/* $D/; load oldd 10 2; load newd 10 2
echo "== end"
