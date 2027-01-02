#!/bin/bash
# helper.sh <worktree>: the helper plant, as it is and with its repair taken out
cd $TMPDIR/t2; W=$1; unset -f go; export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
F=$W/packages/envoy/internal/dispatch/store/row_security_helpers_test.go
run(){ (cd $W/packages/envoy && go test -count=1 -v -tags=testhooks -run '^(TestARowForReadersOfEveryProjectIsReadByThem|TestAReadLoginGetsNothingFromTheMark|TestARepeatedClaimIsRefusedAfterAMigrationEndedTheSecondDrop|TestTheOlderRepeatKeysStandUntilTheOwedOneIsBuilt)$' ./internal/dispatch/store/ 2>&1 | grep -aE "has no line|^(--- |ok|FAIL|PASS)" | sed 's/^\x16//' | cut -c1-260); }
echo "## head $(git -C $W rev-parse HEAD)"; echo "## as it is (wanted: 4 pass)"; run
python3 -I - $F <<'P'
import sys
t=open(sys.argv[1]).read(); a="'(_nodes|_tuples|refs)$'"; assert t.count(a)==1; open(sys.argv[1],'w').write(t.replace(a,"'_(nodes|tuples)$'"))
P
echo "## the repair taken out (wanted: refused, node/x or link/x has no line)"; run
git -C $W checkout -q -- $F
D=$W/packages/envoy/internal/dispatch/store; sed -i "s/'invented_state'/'state'/" $D/other_tasks_give_way_test.go $D/retired_indexes_hooks_test.go; git -C $W diff --stat | tail -1
echo "## the two rows with state again (wanted: refused, link/state has no line)"; run
git -C $W checkout -q -- $D; git -C $W status --short | grep -v node_modules
