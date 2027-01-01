#!/usr/bin/env bash
# people-carried.sh: the WebSocket test of a revoked grant, 6 times alone, then 4 times beside a load on every processor
set -uo pipefail; cd packages/envoy; go vet -tags testhooks ./cmd/cipherd || { echo "CARRIED: does not compile"; exit 1; }
T='^TestTheBinaryEndsARevokedGrantsWebSocketWithinTenSeconds$'
go test -tags testhooks -count=6 -v -run "$T" ./cmd/cipherd >/tmp/c1.log 2>&1; echo "CARRIED_ALONE_EXIT $?"; grep -aE '^--- |first watch read was seen|_test\.go:[0-9]+: (the rev|after|no)' /tmp/c1.log | cut -c1-330
n=$(nproc); for i in $(seq $((n*3))); do (while :; do :; done) & done; L=$(jobs -p)
go test -tags testhooks -count=8 -v -run "$T" ./cmd/cipherd >/tmp/c2.log 2>&1; echo "CARRIED_LOADED_EXIT $?"; kill $L; grep -aE '^--- |first watch read was seen|_test\.go:[0-9]+: (the rev|after|no)' /tmp/c2.log | cut -c1-330
