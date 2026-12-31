#!/usr/bin/env bash
# people-rejoin-faults.sh FAULT...: the named planted faults, with the failed line of each named test and the words below it
set -uo pipefail; export GOMAXPROCS=8
echo "REJOIN_FAULTS_HEAD $(git rev-parse HEAD) $#"
sed "s/grep -E '_test\\\\\\\\.go:/grep -A3 -E '_test\\\\\\\\.go:/; s/head -n 3/head -n 8/" wipcheck/why.sh > wipcheck/why-words.sh; grep -c 'grep -A3' wipcheck/why-words.sh
bash wipcheck/why-words.sh "$@" 2>&1 | grep -E '^(BASELINE|WHY|PASS|FAIL|UNKNOWN|SKIPPED|MISSED|airlock-mutants)|mutants' | cut -c1-800; printf 'REJOIN_FAULTS_EXIT %d\n' "${PIPESTATUS[0]}"
