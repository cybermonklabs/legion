#!/usr/bin/env bash
# people-pathtests-faults.sh: each planted fault whose header names a test of sessionpath
mapfile -t f < <(cd packages/envoy && grep -rlxF '# package: ./internal/cipher/sessionpath/' --include='nats-*.patch' . | xargs -n1 basename | sort -u)
echo "PATHTESTS ${#f[@]} faults name a test of sessionpath"
bash wipcheck/why.sh "${f[@]}"; rc=$?
echo "PATHTESTS_FAULTS_EXIT $rc"; exit $rc
