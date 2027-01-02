set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; git rev-parse HEAD
cd packages/envoy && go test -json -count=1 -tags testhooks -timeout 30m -run '^(TestTheDecisionsStepsWritersTakeTheStoreLockOrder|TestEverySettlementWriterTakesTheStoreLockOrder|TestAPersonsRemovalOfAnAnsweredAskTakesTheStoreLockOrder|TestEveryDocsStoreWriterTakesTheStoreLockOrder)$' ./internal/dispatch/docs > /tmp/lock.json 2>&1
code=$?; echo "exit $code"; python3 /tmp/filter.py /tmp/lock.json; exit $code
