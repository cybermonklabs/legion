#!/usr/bin/env bash
# people-again.sh NAME...: the named planted faults, each result whole
set -uo pipefail; export GOMAXPROCS=12; bash "$(dirname "$0")/why.sh" "$@" >/tmp/again.log 2>&1; rc=$?; grep -E '^(PASS|FAIL|MISSED|NOT|UNKNOWN)|mutants' /tmp/again.log | cut -c1-220; echo "AGAIN_EXIT $rc"; exit $rc
