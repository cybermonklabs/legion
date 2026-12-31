#!/usr/bin/env bash
# people-replies-rest.sh COMMIT: the faults of /healthz's second read, the failures that stay by name on COMMIT and the tree, and the two releases beside each other, in one start
b=$1
bash wipcheck/people-replies-healthz.sh
bash wipcheck/people-replies-takeover.sh "$b" 1 TestTheGapFilesNameEveryNumberTheFullQueueDropped TestTheListenerWritesOneLineForEachEvent TestEveryCensusRecordIsWrittenOnceWithItsSequenceAndLifetime TestOneRecordThroughTheListenerPart1
PKG=cmd/dispatch bash wipcheck/people-replies-takeover.sh "$b" 1 TestGitHubCountsServerCountsResultsAndProxyCallsApart TestServedAddressesLive TestLegionReaderReadsNoGitHubOrCIRowOfAPrivateProjectsRepository TestLegionReaderReadsNoRowOfARepositoryAPrivateProjectNamesAfterBoot TestDispatchAppliesTheEventStoreAtBoot TestDispatchSendsTheEventStoreLateCIAndEachEventOnce
bash wipcheck/people-replies-older.sh "$b"
echo REST-DONE
