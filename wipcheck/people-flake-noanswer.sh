#!/usr/bin/env bash
set -uo pipefail; export GOMAXPROCS=8
go -C packages/envoy vet -tags testhooks ./internal/cipher/oauth; echo "FLAKE_VET_EXIT $?"
go -C packages/envoy test -tags testhooks -count=20 -v -run '^TestNoRefusalForAnUnreadKindLogsThePerson$' ./internal/cipher/oauth >/tmp/f.log 2>&1; rc=$?; echo "passed $(grep -c -- '--- PASS: TestNoRefusalForAnUnreadKindLogsThePerson/persons-pod/no-answer ' /tmp/f.log) of 20"; grep -E '^\s*--- FAIL|_test.go:[0-9]+:|^ok|^FAIL' /tmp/f.log | cut -c1-400 | head -20; echo "FLAKE_TEST_EXIT $rc"; exit $rc
