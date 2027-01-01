#!/usr/bin/env bash
# people-sets-units.sh: vet in both build modes, then the whole packages that change
set -uo pipefail; export GOMAXPROCS=12
V="./cmd/cipherd ./internal/cipher/... ./natsgrant ./natscred ./natslayout/... ./internal/holdrecord/... ./internal/bus/signedrecord"
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" $V 2>&1 | grep -v 'downloading' | cut -c1-300 | head -40; echo "SETS_VET_${tags:-none}_EXIT ${PIPESTATUS[0]}"; done
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m ./natsgrant ./natscred ./natslayout/... ./internal/bus/signedrecord ./internal/holdrecord/... ./internal/cipher/config ./internal/cipher/natscallout ./internal/cipher/natshold ./internal/cipher/logindb ./internal/cipher/ends ./internal/cipher/sessionpath ./internal/cipher/sessionlist ./internal/cipher/api ./cmd/cipher-refgen >/tmp/u.log 2>&1; echo "SETS_UNIT_EXIT $?"; git diff --stat | tail -3
grep -aE '^ *--- FAIL|^(ok|FAIL|panic|#)|\.go:[0-9]+:|Error:|expected|actual|Messages' /tmp/u.log | cut -c1-400 | head -80
