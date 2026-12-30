#!/usr/bin/env bash
# people-join-faults.sh PART OF: every nats-people fault and each fault that the follower's branch changed, one part of them
set -uo pipefail
mapfile -t F < <({ git ls-files '*/testdata/mutants/nats-people*.patch'; cat wipcheck/join-changed-faults.txt; } | xargs -n1 basename -s .patch | sort -u | awk -v p="$1" -v o="$2" 'NR%o==p')
echo "JOIN_FAULTS ${#F[@]} in part $1 of $2"; bash wipcheck/why.sh "${F[@]}"; rc=$?; echo "JOIN_FAULTS_EXIT $rc"; exit $rc
