#!/usr/bin/env bash
# people-air-faults.sh own|old [FAULT...]: the planted faults of the open calls, or the faults that were there and patch a file this part changed, each with the assertion that caught it
set -uo pipefail
export GOMAXPROCS=8
kind=$1; shift
M=packages/envoy/internal/cipher/proxy/testdata/mutants
printf 'AIR_FAULTS_HEAD %s %s\n' "$kind" "$(git rev-parse HEAD)"
bash wipcheck/people-air-runner.sh || exit 9
if [ $# = 0 ]; then
  if [ "$kind" = own ]; then mapfile -t names < <(cd "$M" && ls service-end-*.patch)
  else mapfile -t names < <(cd "$M" && grep -lE '^\+\+\+ b/packages/envoy/internal/cipher/proxy/(bound|carried|conn|connect|proxy|value_cache)\.go' proxy-*.patch); fi
  set -- "${names[@]}"
fi
printf 'AIR_FAULTS_COUNT %d\n' "$#"
bash wipcheck/why.sh "$@" >/tmp/air-faults.log 2>&1
rc=$?
grep -E '^(WHY|PASS|FAIL|UNKNOWN|SKIPPED|airlock-mutants)' /tmp/air-faults.log | cut -c1-900
printf 'AIR_FAULTS_EXIT %d\n' "$rc"
exit "$rc"
