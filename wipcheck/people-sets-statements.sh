#!/usr/bin/env bash
# people-sets-statements.sh: writes the golden of today's stop statements and prints it
set -uo pipefail; export GOMAXPROCS=12
mkdir -p packages/envoy/internal/cipher/natshold/testdata
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -run '^TestTodaysRecordStaysAsItIs$' ./internal/cipher/natshold -args -update-todays-statements >/tmp/s.log 2>&1; rc=$?; grep -aE '^(---|ok|FAIL|panic|#)|\.go:[0-9]+' /tmp/s.log | cut -c1-400 | head -40
echo SETS_STATEMENTS_BEGIN; base64 -w 300 packages/envoy/internal/cipher/natshold/testdata/todays-statements.txt; echo SETS_STATEMENTS_END; echo "SETS_STATEMENTS_EXIT $rc"; exit $rc
