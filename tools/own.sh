#!/bin/bash
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOCACHE=$TMPDIR/i9024/gocache GOWORK=off GOMAXPROCS=3 GOMEMLIMIT=2500MiB
cd "$1/packages/envoy" || exit 1
t() { go test -tags natslive -count=1 "$@"; }
t -timeout 6m ./natslayout/...
cd infra
t -timeout 1m -run '^TestTheNativeLayoutRendersItsGolden$' ./core -update-step-goldens
t -timeout 5m -v -run '^(TestTheNativeLayoutRendersItsGolden|TestASessionStoresItsOwnMessagesAtNative|TestWhatTheProgramsStillSendLandsInItsStoreAtNative|TestTheListenerBesideDispatchAnswersItAtNative)$' ./core
