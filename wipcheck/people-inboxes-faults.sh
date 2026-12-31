#!/usr/bin/env bash
# people-inboxes-faults.sh FAULT...: the named faults, each with the assertion that caught it and, where a start was refused or a program said why it ended, that line
set -uo pipefail
export GOMAXPROCS=8
printf 'INBOXES_HEAD %s\n' "$(git rev-parse HEAD)"
sed 's/_test\\\\.go:\[0-9\]+: |^panic|testwait|timed out/_test\\\\.go:[0-9]+: |broker: fatal|unexpected error|^\\\\s+(a BROKER|BROKER)|^panic|testwait|timed out/; s/head -n 3/head -n 4/; s/cut -c1-520/cut -c1-1200/' wipcheck/why.sh > /tmp/inboxes-why.sh
grep -c 'broker: fatal' /tmp/inboxes-why.sh
bash /tmp/inboxes-why.sh "$@" 2>&1 | grep --line-buffered -E '^(WHY|PASS|FAIL|UNKNOWN|SKIPPED|BASELINE|airlock-mutants)' | cut -c1-1500
rc=${PIPESTATUS[0]}
printf 'INBOXES_FAULTS_EXIT %d\n' "$rc"; exit "$rc"
