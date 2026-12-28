#!/usr/bin/env bash
N=$(cat /legion/scratch/tmp/infra9586-tester-current); cd $N/clone2/packages/envoy; git rev-parse --short=8 HEAD; export GOWORK=off GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
for x in head fault; do n=1; [ $x = head ] && n=5; echo "== $x, $n time(s)"
GOFLAGS="-p=2 -overlay=$N/mut-cut2/$x.json" go test -count=$n -v -timeout 240s -run '^TestTesterAGrantWithdrawnMidScanThenAReconnectSendsNothingMore$' ./cmd/dispatch/ 2>&1 | grep -E '_test\.go:[0-9]+: |^(ok|FAIL|---|panic)|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-330; done
git status --short | head -3; echo CUT2 DONE
