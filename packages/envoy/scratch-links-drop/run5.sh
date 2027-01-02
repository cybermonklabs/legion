cd /legion/scratch/tmp/links-drop/work/packages/envoy
export GOWORK=off GOFLAGS="-p=2 -buildvcs=false" GOCACHE=/legion/scratch/tmp/gocache GOTMPDIR=/legion/scratch/tmp DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
D=/legion/scratch/tmp/links-drop
go vet -tags testhooks ./internal/dispatch/docs/ > $D/vet-docs.log 2>&1; echo "vet docs $?"; head -5 $D/vet-docs.log | cut -c1-200
go test -vet=off -tags testhooks -count=1 -run '^(TestGraphTiesLosesEveryArmOverAMovedKind|TestASettlementThatOpensAnAskAndWritesAVersionStatesItsShapedTie|TestEverySettlementWriterTakesTheStoreLockOrder)$' ./internal/dispatch/docs/ > $D/docs-five.log 2>&1; echo "docs five $?"
grep -E "^ *--- |^ok|^FAIL|_test.go:[0-9]+: .*(want|no row|holds no)" $D/docs-five.log | cut -c1-300 | head -12
