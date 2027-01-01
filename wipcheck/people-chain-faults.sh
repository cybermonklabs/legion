#!/usr/bin/env bash
# people-chain-faults.sh FAULT...: each named planted fault
set -uo pipefail; export GOMAXPROCS=12; bash "$(dirname "$0")/why.sh" "$@" >/tmp/why.log 2>&1; rc=$?; grep -E '^(PASS|FAIL|MISSED|NOT|UNKNOWN)|mutants' /tmp/why.log | cut -c1-200; grep -vE '^(PASS|WHY|DEADLINE|BASELINE)' /tmp/why.log | tail -8 | cut -c1-300; echo "CHAIN_FAULTS $rc of $#"; exit $rc
