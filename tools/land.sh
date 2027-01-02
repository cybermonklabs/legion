#!/usr/bin/env bash
# land.sh <folder> <repository>: main merged into the head of #20257, once #22330 and #22941 are on main. Pushes nothing.
set -euo pipefail
d=$1 r=$2 w=packages/envoy/internal/dispatch/mergewindow
cd "$r"
export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=fetch.unpackLimit GIT_CONFIG_VALUE_1=100000
git -c gc.auto=0 fetch -q --no-tags origin +refs/heads/main:refs/scratch/i4-main
m=$(git rev-parse refs/scratch/i4-main); echo "main $m $(git log -1 --format=%cI $m)"
git cat-file -e "$m:$w/running_holder.go" 2>/dev/null && { echo "#22330 is not on main"; exit 1; }
git show "$m:$w/post_plan.go" | grep 'firstRun()' > /dev/null || { echo "#22941 is not on main"; exit 1; }
mkdir -p "$d/land"; ln -sfn "$d/tools" "$d/land/tools"
printf '%s\n' "Merge main: the merge window's attempts in turn beside the group g0102-5b (INFRA-10507)" '' \
  "Three files needed a solution by hand. post_plan.go keeps main's groups and first runs with this change's" \
  "name for the half of the budget. check_writes_test.go reads check_run_verdicts. running_holder_test.go goes," \
  "as main removed the limit that it tested." '' 'Omp-Session: 01a2cf79-b492-77da-a492-6697e57b59c7' 'Legion-Role: implementer' > "$d/land/j5b.message"
bash "$d/tools/join_g5b.sh" "$d/land" "$r" "$(cat "$d/turn4.commit")" "$m" | tail -3
l=$(cat "$d/land/j5b.commit"); echo "merged $l parents $(git log -1 --format=%P $l)"
echo "== my files that differ from the tested join"
git diff --stat "$(cat "$d/j8/j5b.commit")" "$l" -- $(cat "$d/mine.files") | cut -c1-150
echo "== equal migration numbers"; git ls-tree --name-only "$l" packages/envoy/internal/dispatch/store/migrations/ | sed 's#.*/##' | grep 'up.sql$' | cut -d_ -f1 | sort | uniq -d; echo "(end)"
