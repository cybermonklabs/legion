# Selects the open heads that change a file the hand edit at HEAD modifies or deletes, then replays
# each across the edit as replay-hand.sh does. Input: /tmp/in/open-prs.txt ("<number> <head> <branch> <base>").
set -uo pipefail
git config user.name legion-hubs >/dev/null; git config user.email legion-hubs@users.noreply.github.com
git fetch -q --filter=blob:none --unshallow origin '+refs/heads/main:refs/remotes/origin/main' 2>/dev/null ||
  git fetch -q --filter=blob:none origin '+refs/heads/main:refs/remotes/origin/main'
H=$(git rev-parse HEAD)
git diff --name-only --diff-filter=MD "$(git merge-base origin/main "$H")" "$H" | sort > /tmp/edited.txt
echo "edited files: $(wc -l < /tmp/edited.txt)"
awk '{print "+refs/pull/" $1 "/head:refs/pr/" $1}' /tmp/in/open-prs.txt | xargs -n 200 git fetch -q --filter=blob:none origin || echo "some fetches failed"
: > /tmp/hits.txt
while read -r n sha ref base; do
  git rev-parse -q --verify "refs/pr/$n" >/dev/null || { echo "PR $n NOT-FETCHED"; continue; }
  mb=$(git merge-base origin/main "refs/pr/$n") || continue
  if git diff --name-only "$mb" "refs/pr/$n" | sort | comm -12 - /tmp/edited.txt | grep -q .; then echo "$n $sha $ref $base" >> /tmp/hits.txt; fi
done < /tmp/in/open-prs.txt
echo "open heads that change an edited file: $(wc -l < /tmp/hits.txt)"
REPLAY_LIST=/tmp/hits.txt bash /tmp/replay-hand.sh
