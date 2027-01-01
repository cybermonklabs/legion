#!/usr/bin/env bash
# people-cut2-units.sh: vet of the whole module in both build modes, then the changed packages and those beside them, whole, with the published nats-server
set -uo pipefail; export GOMAXPROCS=12
mkdir -p /tmp/released; (cd /tmp/released && GOWORK=off GOFLAGS=-mod=mod GOBIN=/tmp/released go install github.com/nats-io/nats-server/v2@v2.15.4) >/tmp/released.log 2>&1; echo "CUT2_RELEASED_EXIT $?"; export CIPHERD_RELEASED_NATS_SERVER=/tmp/released/nats-server
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" ./... 2>&1 | grep -v 'downloading' | cut -c1-300 | head -40; echo "CUT2_VET_${tags:-none}_EXIT ${PIPESTATUS[0]}"; done
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m ./internal/cipher/config ./internal/cipher/closer ./internal/cipher/ends ./internal/cipher/sessionlist ./internal/cipher/sessionpath ./internal/cipher/natscallout ./cmd/cipher-refgen >/tmp/u.log 2>&1; echo "CUT2_UNIT_EXIT $?"
go -C packages/envoy test -tags testhooks -count=1 -timeout 45m ./cmd/cipherd >/tmp/c.log 2>&1; echo "CUT2_CIPHERD_EXIT $?"
grep -ahE '^ *--- FAIL|^(ok|FAIL|panic|#)|_test\.go:[0-9]+:' /tmp/u.log /tmp/c.log | cut -c1-400 | head -80; git diff --stat | tail -3
