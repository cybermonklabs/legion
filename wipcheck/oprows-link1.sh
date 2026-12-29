#!/usr/bin/env bash
# oprows-link1.sh REGEXP: the named live tests of the hub link with their logs
go -C packages/envoy/infra test -tags testhooks -count=1 -v -timeout 15m -run "$1" ./core 2>&1 | grep -E 'DIAG|^(ok|FAIL|---)|_test\.go:|Error|Messages'; exit 0
