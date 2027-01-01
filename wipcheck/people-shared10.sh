#!/usr/bin/env bash
# people-shared10.sh: the packages of the shared commits after the join with #21023, and the live tests of both on the real broker
set -uo pipefail; export GOMAXPROCS=12; cd packages/envoy; ALL=0
run() { n=$1; shift; go test -tags testhooks -count=1 "$@" >/tmp/$n.log 2>&1; r=$?; echo "SHARED10_${n}_EXIT $r"; grep -aE '^(ok|FAIL|panic)|^ *--- FAIL' /tmp/$n.log | cut -c1-200; [ $r = 0 ] || { ALL=1; grep -aE '_test\.go:[0-9]+:' /tmp/$n.log | cut -c1-260 | head -12; }; }
run units ./internal/cipher/logindb ./internal/cipher/natscallout ./internal/cipher/sessionpath ./internal/cipher/sessionlist ./internal/cipher/natshold ./internal/cipher/ends ./internal/cipher/oauthstore ./internal/cipher/oauth ./internal/cipher/config
run live -v -run '^(TestSessionsThatSignInWhileTheCommitsStandStillAreAllLetIn|TestALegacyMoveCutsTheLegacyAccountsConnectionsUnderTheMovedName|TestACopyOpensThePoolsOfASignInWholeOnlyForAHub|TestARevokedRightIsCutWithinTenSeconds|TestServicesThatSignInAtTheSameMomentAreAllLetIn|TestAReadThatHangsHoldsUpNoOtherService)$' ./cmd/cipherd
grep -aE '^--- (PASS|FAIL|SKIP)' /tmp/live.log; echo "SHARED10_EXIT $ALL"; exit $ALL
