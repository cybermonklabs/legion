#!/usr/bin/env bash
# c11.sh: control 11 at the pushed head, with the case reading /healthz after /readyz has failed.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); cd $N/clone2/packages/envoy; git rev-parse --short=8 HEAD; export GOWORK=off GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOFLAGS="-p=2 -overlay=$N/mut-c11/o.json"
go test -count=1 -v -timeout 200s -run '^(TestTheOutboxSendsNothingWhileItsInboxIsRefused|TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady)$' ./cmd/dispatch/ 2>&1 | grep -E '_test\.go:[0-9]+: |^(ok|FAIL|---|panic)|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-260; echo C11 DONE
