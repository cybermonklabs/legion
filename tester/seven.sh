#!/bin/bash
# seven.sh <worktree>: the seven lines without their part "kind", in the pod: which names does the test of the schema give?
cd $TMPDIR/t2; W=$1; unset -f go; export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"; echo "## head $(git -C $W rev-parse HEAD)"
git -C $W apply $PWD/work/p24/seven_no_kind.patch
(cd $W/packages/envoy && go test -count=1 -v -tags=testhooks -run '^TestEveryNodeTypeSaysWhatItIs$' ./internal/dispatch/store/ 2>&1 | sed 's/^\x16//' | grep -aoE "node/[a-z_]+ is only a kind|^(--- |ok|FAIL).*" | sort | uniq -c)
git -C $W checkout -q -- packages/envoy/internal/dispatch/statements/kinds.txt
(cd $W/packages/envoy && go test -count=1 -v -tags=testhooks -run '^TestEveryNodeTypeSaysWhatItIs$' ./internal/dispatch/store/ 2>&1 | sed 's/^\x16//' | grep -aE "^(--- |ok|FAIL)")
