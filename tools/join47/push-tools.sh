#!/usr/bin/env bash
# push-tools.sh: the files of join47/tools-list.txt as one commit without a parent on scratch/INFRA-7364.tools, or as a child of its head.
set -euo pipefail
cd /legion/scratch/tmp/edit-size.EMSQLO; unset GIT_INDEX_FILE; G="git -C push-clone.git"; b=refs/heads/scratch/INFRA-7364.tools
old=$($G ls-remote origin $b | cut -f1)
export GIT_INDEX_FILE=$(mktemp -u "$PWD/tools-index.XXXX")
while read -r f; do $G update-index --add --cacheinfo "100644,$($G hash-object -w "$PWD/$f"),tools/$f"; done < join47/tools-list.txt
tree=$($G write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
c=$(printf 'scratch: scripts of a test run (INFRA-7364)\n\nOmp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626\nLegion-Role: implementer\n' | $G commit-tree "$tree" ${old:+-p "$old"})
$G -c pack.threads=1 -c pack.window=0 push origin "$c:$b" 2>&1 | tail -1
echo "$c"; $G ls-remote origin $b
