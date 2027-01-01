#!/usr/bin/env bash
here=$(cd "$(dirname "$0")" && pwd)
g() { local n=$1; shift; bash "$here/people-gotest.sh" "$@" > /tmp/$n.out 2>&1; local a=$?; echo "${n}_EXIT $a"; grep -hE '^(ok|FAIL|panic|TESTS)|^ *--- FAIL' /tmp/$n.out | cut -c1-240 | head -40; }
(cd packages/envoy && go build ./...); echo "BUILD_EXIT $?"
g TEST -count=1 ./natsgrant/ ./internal/cipher/natscallout/ ./listenerwire/native/ ./internal/cipher/sessionpath/ ./internal/cipher/config/ ./internal/cipher/oauth/
g LIVE -count=1 -run '^(TestAReleaseBuildGivesANamedSessionOnNativeItsRights|TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds)$' ./cmd/cipherd
bash "$here/people-again.sh" nats-session-path-offered-to-an-id-that-native-cannot-name nats-session-path-successor-of-an-id-that-native-cannot-name nats-native-grant-any-verb nats-member-refused-in-a-pass nats-people-role-stores-listener-deletes 2>&1 | grep -E 'mutants|^(PASS|MISSED|UNKNOWN)|_EXIT' | cut -c1-200
