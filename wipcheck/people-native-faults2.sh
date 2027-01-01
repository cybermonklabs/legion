#!/usr/bin/env bash
# people-native-faults2.sh I N: as people-native-faults.sh, without the one patch of another runner; part I of N of the planted faults that change a file of the native rights, and of those named for them
set -uo pipefail; export GOMAXPROCS=12; b=$(dirname "$0")
mapfile -t A < <({ grep -rlE '^--- a/packages/envoy/(internal/cipher/natscallout/(decide|stored_path|size)\.go|cmd/cipherd/main\.go|internal/cipher/config/config\.go)' packages/envoy --include='*.patch'; find packages/envoy -path '*testdata/mutants/*' \( -name 'nats-native-*.patch' -o -name 'nats-session-path-*.patch' \); } | sed 's|.*/||;s/\.patch$//' | sort -u)
F=(); for i in "${!A[@]}"; do [ $((i % $2)) = "$1" ] && [ "${A[i]}" != lose-judge-client-clock ] && F+=("${A[i]}"); done; echo "NATIVE_FAULTS_FOUND ${#A[@]}, this part ${#F[@]}"
bash "$b/why.sh" "${F[@]}" >/tmp/why.log 2>&1; rc=$?; grep -E '^(PASS|FAIL|MISSED|NOT|UNKNOWN)|mutants' /tmp/why.log | cut -c1-200; grep -vE '^(PASS|WHY|DEADLINE|BASELINE)' /tmp/why.log | tail -8 | cut -c1-300; echo "NATIVE_FAULTS_EXIT $rc"; exit $rc
