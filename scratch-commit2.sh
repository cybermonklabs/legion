#!/usr/bin/env bash
# scratch-commit2.sh <parent> <ref> <list of files>: commits those files of W on parent, and pushes to ref.
set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-7364 W=$R.background-callers
parent=$1 ref=$2 list=$3
export GIT_INDEX_FILE=/legion/scratch/tmp/bc/index.$parent
say() { echo "$(date +%T) $*" >&2; }
[[ -s $GIT_INDEX_FILE ]] || { git -C $R read-tree "$parent"; say read-tree; }
mapfile -t files <"$list"
for f in "${files[@]}"; do [[ -f $W/$f ]] || { echo "missing $f" >&2; exit 1; }; done
paste -d' ' <(sed "s|^|$W/|" "$list" | git -C $R hash-object -w --stdin-paths) "$list" |
	while read -r blob f; do printf '100644 %s\t%s\n' "$blob" "$f"; done | git -C $R update-index --index-info
say index
tree=$(git -C $R write-tree)
say tree
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]'
export GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
c=$(git -C $R commit-tree "$tree" -p "$parent" -m "${MESSAGE:-scratch: background steps, to compile and test}")
say commit "$c"
[[ $ref == - ]] || git -C $R push -q origin "+$c:refs/heads/$ref" 2>&1 | grep -v '^remote' >&2 || true
say pushed
echo "$c"
