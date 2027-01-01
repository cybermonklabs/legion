#!/usr/bin/env bash
# people-replies-joindispatch.sh BASE: Dispatch's address tests, its failures that need another program by name on BASE and the tree, the two releases beside each other, then the whole Dispatch package without the test that hangs, in one start
b=$1
bash wipcheck/people-gotest.sh -count=1 -timeout 280s -run '^(TestEveryDeliveryAddressOfADispatchProcessNamesTheAccountOfItsStore|TestOnlyTheOutboxsConnectionTakesDispatchsInbox|TestRedeliver.*)$' ./cmd/dispatch
PKG=cmd/dispatch bash wipcheck/people-replies-takeover.sh "$b" 1 TestGitHubCountsServerCountsResultsAndProxyCallsApart TestServedAddressesLive TestLegionReaderReadsNoGitHubOrCIRowOfAPrivateProjectsRepository TestLegionReaderReadsNoRowOfARepositoryAPrivateProjectNamesAfterBoot TestDispatchAppliesTheEventStoreAtBoot TestDispatchSendsTheEventStoreLateCIAndEachEventOnce
SKIP_TESTS=TestGitHubCountsServerRefusesTheCoveredRepositoriesToAPerson bash wipcheck/people-replies-shards.sh tree "$b" cmd/dispatch 8 6
bash wipcheck/people-replies-older.sh "$b"
echo JOINDISPATCH-DONE
