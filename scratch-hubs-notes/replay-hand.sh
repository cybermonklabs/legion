# Replays open heads across the hand edit at HEAD: for each listed pull request, the merge of its
# head with main, and with main plus HEAD as the queue would land it. A head the edit breaks merges
# cleanly with main and conflicts with the landed edit, or conflicts on more paths.
set -uo pipefail
git config user.name legion-hubs >/dev/null; git config user.email legion-hubs@users.noreply.github.com
git fetch -q --filter=blob:none --unshallow origin '+refs/heads/main:refs/remotes/origin/main' 2>/dev/null ||
  git fetch -q --filter=blob:none origin '+refs/heads/main:refs/remotes/origin/main'
H=$(git rev-parse HEAD)
landed=$(git commit-tree "$(git merge-tree --write-tree origin/main "$H")" -p origin/main -m landed) || { echo "LANDING FAILED"; exit 1; }
echo "head $H main $(git rev-parse origin/main) landed $landed"
broken=0; total=0
while read -r n sha ref base; do
  [ -n "$n" ] || continue
  total=$((total+1))
  if ! git fetch -q --filter=blob:none origin "+refs/pull/$n/head:refs/pr/$n"; then echo "PR $n $ref FETCH-FAILED"; continue; fi
  got=$(git rev-parse "refs/pr/$n")
  b=$(git merge-tree --write-tree --name-only origin/main "refs/pr/$n" 2>&1); bx=$?
  a=$(git merge-tree --write-tree --name-only "$landed" "refs/pr/$n" 2>&1); ax=$?
  bc=$(printf '%s\n' "$b" | sed -n '2,$p' | sed '/^$/,$d' | sort); ac=$(printf '%s\n' "$a" | sed -n '2,$p' | sed '/^$/,$d' | sort)
  new=$(comm -13 <(printf '%s\n' "$bc") <(printf '%s\n' "$ac") | tr '\n' ' ')
  if [ "$ax" -ne 0 ] && [ -n "${new// /}" ]; then status=BROKEN; broken=$((broken+1)); elif [ "$ax" -ne 0 ]; then status=CONFLICTS-ALREADY; else status=CLEAN; fi
  echo "PR $n $ref head=$got listed=$sha base=$base before_exit=$bx after_exit=$ax status=$status new_conflicts=[$new]"
done < "${REPLAY_LIST:?}"
echo "replayed $total broken $broken"
