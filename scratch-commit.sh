#!/usr/bin/env bash
# scratch-commit.sh <parent> <ref> <file relative to the root>...: commits those files of W on parent, and pushes to ref.
set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-7364 W=$R.background-callers
parent=$1 ref=$2; shift 2
export GIT_INDEX_FILE=$(mktemp -u /legion/scratch/tmp/bc/index.XXXXXX)
trap 'rm -f -- "$GIT_INDEX_FILE"' EXIT
git -C $R read-tree "$parent"
for f in "$@"; do
	if [[ -e $W/$f ]]; then
		mode=100644; [[ -x $W/$f ]] && mode=100755
		git -C $R update-index --add --cacheinfo "$mode,$(git -C $R hash-object -w -- "$W/$f"),$f"
	else
		git -C $R update-index --force-remove "$f"
	fi
done
tree=$(git -C $R write-tree)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]'
export GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
c=$(git -C $R commit-tree "$tree" -p "$parent" -m "${MESSAGE:-scratch: background steps, to compile and test}")
[[ $ref == - ]] || git -C $R push -q origin "+$c:refs/heads/$ref" 2>&1 | grep -v '^remote' >&2 || true
echo "$c"
