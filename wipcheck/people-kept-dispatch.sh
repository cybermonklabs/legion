#!/usr/bin/env bash
set -uo pipefail; export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 30m -run 'MergeBot|Broker|Cipher|ServedFence|SIGTERMWithBlocked|ASignalledStop|AStopAServeFailure|FirstLeasedIssueAskRepair|HNSWFreeze|FirstFreezePass' ./cmd/dispatch >/tmp/kd.log 2>&1; rc=$?
echo "passed $(grep -cE '^--- PASS' /tmp/kd.log), failed $(grep -cE '^--- FAIL' /tmp/kd.log), skipped $(grep -cE '^--- SKIP' /tmp/kd.log)"; grep -E '^\s*--- FAIL|^ok|^FAIL|^panic' /tmp/kd.log | cut -c1-250; grep -A6 -E '^\s*--- FAIL' /tmp/kd.log | grep -vE 'level=|storetest' | cut -c1-500 | head -30; grep -E '^--- PASS.*(MergeBot|Broker)' /tmp/kd.log | cut -c1-120; echo "KD_EXIT $rc"; exit $rc
