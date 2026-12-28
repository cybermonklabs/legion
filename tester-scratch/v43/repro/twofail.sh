#!/usr/bin/env bash
# twofail.sh: the two outbox tests that failed in the 6e3a8637 Job, repeated with -race at the clone's head.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); cd $N/clone/packages/envoy; git rev-parse --short=8 HEAD
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
go test -race -count=6 -v -timeout 900s -ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1 -run '^(TestAnEventWhoseSinglePublishWentUnansweredGoesAlone|TestAnOldServerGetsNoFastBatch)$' ./internal/dispatch/outbox/ 2>&1 | grep -E '_test\.go:|^(ok|FAIL|---|panic)|DATA RACE|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-420
