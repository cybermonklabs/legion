#!/usr/bin/env bash
# people-l5-units.sh: on native-layout-5: vet in both build modes, then the whole packages that the parts touch
set -uo pipefail; export GOMAXPROCS=12; F=0
V="./cmd/cipherd ./cmd/cipher-refgen ./internal/cipher/... ./natsgrant ./natscred ./natslayout/... ./internal/holdrecord/... ./internal/bus/signedrecord"
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" $V 2>&1 | grep -v 'downloading' | cut -c1-300 | head -40; rc=${PIPESTATUS[0]}; echo "L5_VET_${tags:-none}_EXIT $rc"; [ $rc = 0 ] || F=1; done
run(){ local n=$1; shift; go -C packages/envoy test -tags testhooks -count=1 "$@" >/tmp/$n.log 2>&1; local rc=$?; echo "L5_${n}_EXIT $rc"; [ $rc = 0 ] || F=1
 grep -aE '^ *--- FAIL|^(ok|FAIL|panic|#)' /tmp/$n.log | cut -c1-200 | head -60
 [ $rc = 0 ] || grep -aE '_test\.go:[0-9]+: |Error:|expected|actual|Messages|^panic' /tmp/$n.log | grep -avE ': > (CONNECT|PUT|POST|GET)|: < ' | cut -c1-600 | head -80; }
run units -timeout 20m ./internal/cipher/natscallout ./internal/cipher/natshold ./internal/holdrecord/... ./internal/bus/signedrecord ./natsgrant ./natscred ./natslayout/... ./internal/cipher/config ./internal/cipher/logindb ./internal/cipher/ends ./cmd/cipher-refgen
mkdir -p /tmp/released; (cd /tmp/released && GOWORK=off GOFLAGS=-mod=mod GOBIN=/tmp/released go install github.com/nats-io/nats-server/v2@v2.15.4) >/tmp/released.log 2>&1; echo "L5_RELEASED_EXIT $?"; export CIPHERD_RELEASED_NATS_SERVER=/tmp/released/nats-server
run cipherd -timeout 40m ./cmd/cipherd
echo "L5_EXIT $F"; exit $F
