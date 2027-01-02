rm -f zz-loop.sh; cd packages/envoy
echo "== generate"; (cd internal/dispatch/store && go generate . 2>&1 | grep -v "^go: down" | cut -c1-300 | tail -8); git status --short -- . | head -5
run() { n=$1; shift; echo "== $n"; go test -count=1 -tags testhooks -timeout 40m -parallel 5 "$@" > /tmp/o.log 2>&1; echo "exit $?"; grep -E "^ *--- FAIL|^(ok|FAIL|panic)" /tmp/o.log | sort -u | head -60; grep -E "[a-z_]+_test.go:[0-9]+:" /tmp/o.log | grep -vE "storetest: |level=(INFO|WARN|DEBUG)|PROBE|stored texts|control:" | cut -c1-520 | sort -u | head -40; }
run previews ./internal/dispatch/store -run 'TheEventOfAReply|TheEventOfAnOlderReply|ReplyPreview|MaterializedRowSecurity|WrittenOnce|LockForm|TestContentRowSecurityMigrationMatchesRegistry|TimedByOneRoot|AWalkOfTheMessages'
run search ./internal/dispatch/store -run 'KeywordList|MeaningOf|SearchText'
run graph ./internal/dispatch/api/tests/graph -run 'TestEachV2LensRouteAnswersAsItsV1RouteForEveryAdmittedKind'
run issues ./internal/dispatch/api/tests/issues -run 'TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader|ProjectionSQL'
run documents ./internal/dispatch/api/tests/documents -run 'TestTheBacklogLaneNeitherWaitsNorPausesAfterABinaryFile'
run seed ./cmd/dispatch-seed -run TestSeedAtASmallScale
run scene ./internal/dispatch/api/tests/conversations -run 'TestACopyForASessionNamesTheHiddenProjectsOfItsItem'
run openapi ./internal/dispatch/api/tests/routes -run 'OpenAPI|InvocationRefusalSchemas'
