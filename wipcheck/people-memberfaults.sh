#!/usr/bin/env bash
# people-memberfaults.sh: the planted faults of the word member and of the reads of a person's kind (#18448 and before), against the joined code
set -uo pipefail; export GOMAXPROCS=12; b=$(dirname "$0")
mapfile -t F < <(find packages/envoy -path '*testdata/mutants/*' \( -name 'nats-member-*.patch' -o -name 'nats-session-path-member-*.patch' -o -name 'nats-session-path-hold-*.patch' -o -name 'nats-people-*.patch' -o -name 'nats-session-path-client-member-*.patch' \) -printf '%f\n' | sed 's/\.patch$//' | sort -u); echo "MEMBER_FAULTS_FOUND ${#F[@]}"
bash "$b/why.sh" "${F[@]}" >/tmp/why.log 2>&1; rc=$?; grep -E '^(PASS|FAIL|MISSED|NOT|UNKNOWN)|mutants' /tmp/why.log | cut -c1-200; grep -vE '^(PASS|WHY|DEADLINE|BASELINE)' /tmp/why.log | tail -8 | cut -c1-300; echo "MEMBER_FAULTS_EXIT $rc"; exit $rc
