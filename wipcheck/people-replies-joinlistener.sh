#!/usr/bin/env bash
# people-replies-joinlistener.sh BASE: the address and takeover tests first, then the whole listener package with each bare rig named, then the failures that need another program by name on BASE and the tree, in one start
b=$1
bash wipcheck/people-gotest.sh -count=1 -timeout 280s -run '^(TestEveryDeliveryAddressOfAListenerNamesTheAccountOfItsStore|TestADurableAtAnAddress.*|TestAListenerWithoutTheRight.*|TestTheRaiseOperation.*|TestASessionOnItsOwnGrant.*|TestTwoReleasesOfOneLeaseAtOnceWriteOneRelease)$' ./cmd/listener
bash wipcheck/people-replies-takeover.sh "$b" 1 TestTheGapFilesNameEveryNumberTheFullQueueDropped TestTheListenerWritesOneLineForEachEvent TestEveryCensusRecordIsWrittenOnceWithItsSequenceAndLifetime TestOneRecordThroughTheListenerPart1
bash wipcheck/people-replies-nil.sh tree "$b" cmd/listener 16 7
echo JOINLISTENER-DONE
