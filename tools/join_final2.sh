#!/usr/bin/env bash
# join_final2.sh <folder> <repository> <head>: join the head with the group's final commit and push it to scratch/INFRA-10507-join-g5b
set -euo pipefail
d=$1 r=$2 c=$3 ref=refs/train/check/g0102-5b
cd "$r"
export GIT_CONFIG_COUNT=3 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=pack.windowMemory GIT_CONFIG_VALUE_1=32m GIT_CONFIG_KEY_2=fetch.unpackLimit GIT_CONFIG_VALUE_2=100000
git -c gc.auto=0 fetch -q --no-tags origin "+$ref:refs/scratch/i4-g5b"
g=$(git rev-parse refs/scratch/i4-g5b); echo "$g" > "$d/group.commit"
rm -f "$d/j5b.commit"
bash "$d/tools/join_g5b.sh" "$d" "$r" "$c" "$g" > "$d/j5b.out" 2>&1 || { cat "$d/j5b.out"; exit 1; }
j=$(cat "$d/j5b.commit")
git push -q origin "$j:refs/heads/scratch/INFRA-10507-join-g5b" 2>&1 | tail -2
echo "join $j of $c and $g pushed $(date -u +%H:%M:%SZ)"
echo "equal migration numbers:"; git ls-tree --name-only "$j" packages/envoy/internal/dispatch/store/migrations/ | sed 's#.*/##' | grep up.sql | cut -d_ -f1 | sort | uniq -d
echo "newest of main inside:"; git log -1 --format='%H %cI' "$(git merge-base "$g" origin/main)"
