#!/usr/bin/env bash
# people-s5-socket.sh MAIN: the WebSocket row as it stands, then with its first watch read counted as missed once, then with each one missed
set -uo pipefail; main=$1; T=//packages/envoy/cmd/cipherd:cipherd_websocket_bound_test; F=packages/envoy/cmd/cipherd/carried_websocket_live_test.go
git cat-file -e "$main^{commit}" 2>/dev/null || git fetch -q --no-tags --depth=1 origin "$main"
run() { echo "S5_SOCKET $1"; bash wipcheck/people-losscipher-bazel.sh "$main" --test_arg=-test.v ${2:-} $T >/tmp/socket.log 2>&1; grep -E '^//|^Executed|TEST_EXIT' /tmp/socket.log | cut -c1-200
	grep -hE -- '--- (PASS|FAIL)|the upgrade took|no watch read|_test.go:[0-9]+: (after|the service)' $(find /work/tmp/bazel/*/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/envoy/cmd/cipherd/cipherd_websocket_bound_test* -name test.log) | cut -c1-360; }
old='if carriedFirstRead(t, r, sent, answered) {'; grep -cF "$old" $F
run as-it-stands --runs_per_test=3
cp $F /tmp/row.go; sed -i "s/$old/if carriedFirstRead(t, r, sent, answered) \&\& missedReads == 1 {/" $F; git diff --stat -- $F | tail -1; run missed-once
cp /tmp/row.go $F; sed -i "s/$old/if carriedFirstRead(t, r, sent, answered) \&\& missedReads > 9 {/" $F; run missed-each-time
cp /tmp/row.go $F
