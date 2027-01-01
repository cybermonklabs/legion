set -u
cd packages/envoy
echo "== vet"; go vet -tags testhooks ./internal/dispatch/refs/... ./internal/dispatch/docs ./cmd/dispatch-seed ./internal/dispatch/api/tests/issuelists 2>&1 | grep -vE '^#' | cut -c1-240 | head
t() { o=/tmp/o-$1.txt; shift; go test -tags testhooks -count 1 -timeout 40m "$@" > $o 2>&1; echo "exit $?"; grep -E '^ *(ok|FAIL|--- FAIL|panic)' $o | cut -c1-230; echo DETAIL; awk '/^=== (RUN|CONT|NAME|PAUSE)/{next} /^ *--- FAIL/{f=14} f>0{print; f--}' $o | cut -c1-520 | head -120; }
echo "######## docs"; t adocs ./internal/dispatch/docs -run '^(TestGraphEdgesLosesEveryArmOverAMovedKind|TestTheAsksArmsAnswerEachRowOnce)$'
echo "######## seed"; t aseed ./cmd/dispatch-seed -run '^(TestSeedAtASmallScale|TestTheSeedLeavesEveryItemsEmbeddingState)$'
echo "######## refs"; t arefs ./internal/dispatch/refs -run '^(TestBacklinkCountStatementReadsEveryArmThroughAnIndex|TestIssueBacklinkCountReadsInProportionToItsSources)$'
echo "######## issuelists"; t ail ./internal/dispatch/api/tests/issuelists -run '^(TestIssueReadAnswerUnchangedInEveryForm|TestIssueReadMatchesPreChangeCountForSeveralIssuesAndViewers|TestIssueReadCountKeepsItsCustomPlan)$'
