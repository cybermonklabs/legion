#!/usr/bin/env bash
set -uo pipefail; export GOMAXPROCS=8; N='^TestWindowRunsOnScopedBrokerReadsWithoutAnAppKey$'
run() { go -C packages/envoy test -tags testhooks -count=4 -v -timeout 20m -run "$N" ./cmd/dispatch >/tmp/w.log 2>&1; echo "WINDOW_$1_EXIT $? passed $(grep -c '^--- PASS' /tmp/w.log) failed $(grep -c '^--- FAIL' /tmp/w.log)"; grep -E '_test.go:[0-9]+:' /tmp/w.log | grep -vE 'storetest|runtime traces' | cut -c1-500 | tail -8; }
run change; git fetch -q origin 1599df512d3f657082dda8caa9614763c2cf1b46 2>/dev/null; git checkout -q 1599df512d3f657082dda8caa9614763c2cf1b46 -- packages/envoy && run main || echo "WINDOW_main not run"
