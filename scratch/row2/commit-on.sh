#!/usr/bin/env bash
# commit-on.sh REPO BASE-COMMIT BRANCH MESSAGE PATH=FILE...   one commit on BASE with those files, pushed to BRANCH
set -euo pipefail
repo=$1 base=$2 branch=$3 message=$4; shift 4
export GIT_INDEX_FILE; GIT_INDEX_FILE=$(mktemp -u "$TMPDIR/index.XXXXXX")
trap 'rm -f "$GIT_INDEX_FILE"' EXIT
cd "$repo"; git read-tree "$base"
for each in "$@"; do
  path=${each%%=*} file=${each#*=} mode=100644
  [ ! -x "$file" ] || mode=100755
  git update-index --add --cacheinfo "$mode,$(git hash-object -w "$file"),$path"
done
tree=$(git write-tree)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
commit=$(git commit-tree "$tree" -p "$base" -m "$message" -m 'Omp-Session: 01a2c415-4980-78b4-97aa-e056dc0c8ca8
Legion-Role: implementer')
git push origin "$commit:refs/heads/$branch" 2>&1 | tail -1
git diff --stat "$base" "$commit"
echo "COMMIT $commit"
