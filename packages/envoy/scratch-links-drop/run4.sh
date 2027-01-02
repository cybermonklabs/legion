cd /legion/scratch/tmp/links-drop/work/packages/envoy
export GOWORK=off GOFLAGS="-p=2 -buildvcs=false" GOCACHE=/legion/scratch/tmp/gocache GOTMPDIR=/legion/scratch/tmp DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
D=/legion/scratch/tmp/links-drop
go test -c -vet=off -tags testhooks -o $D/docs.test ./internal/dispatch/docs/ > $D/docs-build.log 2>&1; echo "docs build $?"; head -20 $D/docs-build.log | cut -c1-200
(cd internal/dispatch/docs && $D/docs.test -test.count=1 -test.timeout 20m -test.run '^(TestGraphTiesLosesEveryArmOverAMovedKind|TestTheAsksArmsAnswerEachRowOnce|TestASettlementThatOpensAnAskAndWritesAVersionStatesItsShapedTie|TestEverySettlementWriterTakesTheStoreLockOrder)$' > $D/docs-four.log 2>&1; echo "docs four $?")
grep -aE "^\s*(--- FAIL|ok|FAIL|PASS|panic)|_test.go:[0-9]+: " $D/docs-four.log | grep -v "storetest:" | cut -c1-260 | head -30
for p in refs graphstore asks architecture; do go vet -tags testhooks ./internal/dispatch/$p/ > $D/vet-$p.log 2>&1; echo "vet $p $?"; head -12 $D/vet-$p.log | cut -c1-200; done
