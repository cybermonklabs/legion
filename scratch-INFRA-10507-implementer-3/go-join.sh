#!/usr/bin/env bash
set -u
D=$TMPDIR/ds; M=/legion/scratch/cache/legion-remote-test/legion.git
bash "$D/rejoin.sh" "${1:-refs/train/check/g0102-5b}" || exit $?
C=$(cat "$D/rejoin.commit"); B=$(cat "$D/rejoin.base"); G=$(cat "$D/rejoin.group")
n=${GIT_CONFIG_COUNT:-0}; export GIT_CONFIG_COUNT=$((n+1)) GIT_CONFIG_KEY_$n=pack.threads GIT_CONFIG_VALUE_$n=1
git -C "$LEGION_WORKSPACE" push -q --force origin "$C:refs/heads/scratch/INFRA-10507-daemon-step-train" 2>&1 | grep -v '^remote' | tail -3; echo "push exit ${PIPESTATUS[0]} $(date -u +%T)"
git -C "$M" fetch -q --no-write-fetch-head --no-auto-maintenance --no-tags --refmap= --filter=blob:none --negotiation-tip=533b30f7c2857c6641534b86de144caf303a226f origin "$C" 2>&1 | grep -v '^remote' | tail -3; echo "mirror fetch exit ${PIPESTATUS[0]} $(date -u +%T)"
echo "$C" > "$D/join.commit"; echo "$C" > "$D/merge.commit"
sed "s/@BASE@/$B/g" "$D/cluster-check.tmpl" > "$D/cluster-check.sh"; echo "check base named $(grep -c "$B" "$D/cluster-check.sh") lines"
bash "$D/${2:-launch-join.sh}"
