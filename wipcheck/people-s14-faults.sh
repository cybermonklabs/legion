#!/usr/bin/env bash
# people-s14-faults.sh NAME...: the named planted faults, with the first failing lines of each named test
set -uo pipefail; export GOMAXPROCS=12; bash "$(dirname "$0")/why.sh" "$@" >/tmp/f.log 2>&1; rc=$?; grep -E '^(WHY|caught|MISSED|UNKNOWN|ok|FAIL|[0-9]+ )|nats-|mutant' /tmp/f.log | cut -c1-420 | tail -110; echo "S14_FAULTS_EXIT $rc"; exit $rc
