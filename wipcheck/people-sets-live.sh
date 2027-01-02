#!/usr/bin/env bash
# people-sets-live.sh PATTERN [PACKAGE]: the named tests, with the published nats-server as the new set
set -uo pipefail; export GOMAXPROCS=12
mkdir -p /tmp/released; (cd /tmp/released && GOWORK=off GOFLAGS=-mod=mod GOBIN=/tmp/released go install github.com/nats-io/nats-server/v2@v2.15.4) >/tmp/released.log 2>&1; echo "SETS_RELEASED_EXIT $?"; tail -2 /tmp/released.log | cut -c1-300
[ -x /tmp/released/nats-server ] && export CIPHERD_RELEASED_NATS_SERVER=/tmp/released/nats-server && /tmp/released/nats-server --version
go -C packages/envoy test -tags testhooks -count=1 -timeout "${SETS_TIMEOUT:-6m}" -v -parallel 8 -run "$1" "${2:-./cmd/cipherd}" >/tmp/o.log 2>&1; rc=$?
grep -aE '^--- |^(ok|FAIL|panic|#)' /tmp/o.log | cut -c1-300; echo SETS_DETAILS
[ $rc = 0 ] || grep -aE '^ *--- (FAIL|SKIP)|^(panic|#)|\.go:[0-9]+:' /tmp/o.log | grep -avE '_test\.go:[0-9]+: (> |--- )' | cut -c1-600 | head -200
[ $rc = 0 ] || grep -aiE '"severity":"(ERROR|FATAL)"|fatal' /tmp/o.log | cut -c1-700 | sort -u | head -30
echo "SETS_LIVE_EXIT $rc"; exit $rc
