#!/usr/bin/env bash
# withdrawn.sh: the whole-Dispatch case of a withdrawn row, at the clone's head.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); F=$N/clone/packages/envoy; cd $F; git rev-parse --short=8 HEAD
export GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
printf '{"Replace":{"%s":"%s"}}' $F/cmd/dispatch/zz_tester_withdrawn_test.go $N/repro/zz_tester_withdrawn_test.go > $N/repro/withdrawn.json
go test -count=${COUNT:-1} -v -timeout 400s -overlay=$N/repro/withdrawn.json -run '^(TestAWholeDispatchKeepsServingWhenItsConfirmedRowIsWithdrawn|TestAWholeDispatchRefusedAtItsStartStaysNotReadyWithoutItsConnection)$' ./cmd/dispatch/ 2>&1 | grep -E 'zz_tester|^(ok|FAIL|---|panic)|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-420
