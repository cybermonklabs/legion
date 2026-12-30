#!/usr/bin/env bash
# people-revb-faults.sh one|two|names...: the faults in the files that this change touches, in two halves
set -uo pipefail; export GOMAXPROCS=8
files='internal/login/people/(apply|store|access|source|restores)|internal/cipher/(ends/ends|dispatchread/dispatchread)|cmd/cipherd/(main|dispatch_follower|session_paths_boot)'
case $1 in
one|two)
  mapfile -t all < <(find packages/envoy -path '*testdata/mutants/*.patch' | xargs grep -lE "^\+\+\+ b/packages/envoy/($files)\.go" | xargs -n1 basename | sed 's/\.patch$//' | sort)
  if [ "$1" = one ]; then faults=("${all[@]:0:${#all[@]}/2}"); else faults=("${all[@]:${#all[@]}/2}"); fi ;;
*) faults=("$@") ;;
esac
printf 'REVB_FAULTS %s %d: %s\n' "$1" "${#faults[@]}" "${faults[*]}"
bash wipcheck/why.sh "${faults[@]}" 2>&1 | grep -E 'WHY|PASS|FAIL|UNKNOWN|MISSED|caught|error|EXIT' | cut -c1-700
printf 'REVB_FAULTS_EXIT %d\n' "${PIPESTATUS[0]}"
