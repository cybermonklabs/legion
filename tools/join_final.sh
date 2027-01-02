#!/usr/bin/env bash
# join_final.sh <folder> <repository>: once the group's final commit is there, join the head in turn2.commit with it and push that
set -euo pipefail
d=$1 r=$2 ref=refs/train/check/g0102-5b
cd "$r"
g=
for _ in $(seq 1 60); do
  g=$(git ls-remote origin "$ref" | cut -f1 || true)
  [ -n "$g" ] && break
  sleep 60
done
[ -n "$g" ] || { echo "no $ref after an hour $(date -u +%H:%M:%SZ)"; exit 1; }
echo "group $g $(date -u +%H:%M:%SZ)"
export GIT_CONFIG_COUNT=3 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=pack.windowMemory GIT_CONFIG_VALUE_1=32m GIT_CONFIG_KEY_2=fetch.unpackLimit GIT_CONFIG_VALUE_2=100000
git -c gc.auto=0 fetch -q --no-tags origin "+$ref:refs/scratch/i4-g5b"
g=$(git rev-parse refs/scratch/i4-g5b); echo "$g" > "$d/group.commit"
c=$(cat "$d/turn2.commit")
bash "$d/tools/join_g5b.sh" "$d" "$r" "$c" "$g" > "$d/j5b.out" 2>&1 || { cat "$d/j5b.out"; exit 1; }
j=$(cat "$d/j5b.commit")
echo "join $j of $c and $g"
echo "equal migration numbers:"; git ls-tree --name-only "$j" packages/envoy/internal/dispatch/store/migrations/ | sed 's#.*/##' | grep up.sql | cut -d_ -f1 | sort | uniq -d
echo "release inside: $(git merge-base "$g" origin/main)"
git push -q origin "$j:refs/heads/scratch/INFRA-10507-join-g5b" 2>&1 | tail -2
echo "pushed $(date -u +%H:%M:%SZ)"
