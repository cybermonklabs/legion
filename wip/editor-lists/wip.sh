#!/usr/bin/env bash
# wip.sh: puts the unfinished files and the scripts of editor-lists on its wip branch.
set -euo pipefail
G=/legion/repos/github.com/cybermonklabs/legion B=legion/INFRA-10563.editor-lists-wip S=$TMPDIR/el
parent=$(git -C $G ls-remote origin "refs/heads/$B" | cut -f1)
if [[ -n $parent ]]; then git -C $G fetch -q origin "$B"; else parent=$(git -C $G ls-remote origin refs/heads/legion/INFRA-10563.page-writer | cut -f1); fi
export GIT_INDEX_FILE=$S/index.wip; git -C $G read-tree "$parent"
for f in new/quoted-list-spacing.ts new/written-lists.test.ts new/architecture-lists.txt new/lists-in-quotes-keep-their-spacing-Fixed-20270102-053100.yaml grid11.ts cmp11.py show.py held.ts trees.ts pick.py real.py mutate.py push.sh remote.sh wip.sh; do
  [[ -e $S/$f ]] || continue
  git -C $G update-index --add --cacheinfo "100644,$(git -C $G hash-object -w "$S/$f"),wip/editor-lists/$(basename "$f")"
done
tree=$(git -C $G write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
commit=$(printf 'wip: the join for lists in quotes, its tests and the scripts of editor-lists, not for main (INFRA-10563)\n\nOmp-Session: 01a2d46c-697f-763e-84e6-2c96d709ba2b\nLegion-Role: implementer\n' | git -C $G commit-tree "$tree" -p "$parent")
git -C $G push origin "$commit:refs/heads/$B" 2>&1 | tail -2; echo "$commit"
