#!/bin/bash
# usage: checks.sh <pushed commit> <tag>: the tests that c-fixed and c-same name, selected by name
cd "$(dirname "$0")"; C=$1 tag=$2; E=//packages/envoy/internal/dispatch
./rt.sh $C rt-$tag-closes.log '^(TestAClosesStatementsDoNotGrowWithTheIssuesDocuments|TestACloseLeavesNoDocumentWithWorkOwed|TestTheEventsOfADocumentUploadedDuringAClose|TestAReopenMovesTheApprovalsOfItsDocuments|TestRepairMovesARequestThatStayedOpenToTheVersionOfItsClosedIssue|TestAReopenReadsOnlyTheVersionsThatItNeeds|TestACloseShowsHowTheQuestionsOfARebuiltDocumentEnded)' $E/api/tests/closes:closes_test_shard_1 > rt-$tag-closes.sum 2>&1 &
sleep 20
./rt.sh $C rt-$tag-docs.log '^(TestTheSourceOfACopyIsReadWithoutTheOtherDocumentsOfItsIssue|TestTheSourcesOfACopyAreTheQuestionsOfItsIssuesOtherDocuments)$' $E/docs:docs_test_shard_7 > rt-$tag-docs.sum 2>&1 &
wait
for k in closes docs; do echo "== $k $(head -1 rt-$tag-$k.sum)"; tr -d '\026' < rt-$tag-$k.log | grep -aoE '20270[0-9]+T[0-9]+Z-[0-9a-f]{12}-[0-9a-f]{4}' | head -1; tr -d '\026' < rt-$tag-$k.log | grep -aE '^--- (PASS|FAIL|SKIP)|PASSED in|FAILED in|statements' | grep -v storetest | cut -c1-260 | sort -u | head -60; done
