#!/usr/bin/env bash
# wip.sh: puts the scripts of page-writer that the archive on Dispatch does not hold on the wip branch.
set -euo pipefail
G=/legion/repos/github.com/cybermonklabs/legion B=legion/INFRA-10563.page-writer-wip S=$TMPDIR/pw
git -C $G fetch -q origin legion/INFRA-10563.page-writer
parent=$(git -C $G ls-remote origin "refs/heads/$B" | cut -f1); [[ -z $parent ]] || git -C $G fetch -q origin "$B"
parent=${parent:-$(git -C $G ls-remote origin refs/heads/legion/INFRA-10563.page-writer | cut -f1)}
export GIT_INDEX_FILE=$S/index.wip; git -C $G read-tree "$parent"
for f in strict.py bomcmp.py c11.ts body5.md bundle/both.sh bundle/sum.py remote.sh gitpush.sh wip.sh bench.ts respan.ts body2.md; do
  [[ -e $S/$f ]] || continue
  git -C $G update-index --add --cacheinfo "100644,$(git -C $G hash-object -w "$S/$f"),wip/page-writer/$(basename "$f")"
done
tree=$(git -C $G write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
commit=$(printf 'wip: the scripts of page-writer, not for main (INFRA-10563)\n\nOmp-Session: 01a2d46c-697f-763e-84e6-2c96d709ba2b\nLegion-Role: implementer\n' | git -C $G commit-tree "$tree" -p "$parent")
git -C $G push origin "$commit:refs/heads/$B" 2>&1 | tail -2; echo "$commit"
