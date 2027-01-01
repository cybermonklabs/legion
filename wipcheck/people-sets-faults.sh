#!/usr/bin/env bash
# people-sets-faults.sh FAULT...: why.sh with the published nats-server as the new set
set -uo pipefail; export GOMAXPROCS=12
mkdir -p /tmp/released; (cd /tmp/released && GOWORK=off GOFLAGS=-mod=mod GOBIN=/tmp/released go install github.com/nats-io/nats-server/v2@v2.15.4) >/tmp/released.log 2>&1; echo "SETS_RELEASED_EXIT $?"
export CIPHERD_RELEASED_NATS_SERVER=/tmp/released/nats-server
bash wipcheck/people-sets-why.sh "$@"; rc=$?; echo "SETS_FAULTS_EXIT $rc"; exit $rc
