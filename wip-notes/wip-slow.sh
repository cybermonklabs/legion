set -e
cd /legion/scratch/tmp/slow/legion
real=$(git rev-parse --absolute-git-dir)/index
cp "$real" $TMPDIR/og/wip3.index
export GIT_INDEX_FILE=$TMPDIR/og/wip3.index
git add -A -- packages/daemon/internal/daemon packages/daemon/internal/dispatch packages/daemon/.changes/unreleased
for f in $TMPDIR/slow/tools/*; do b=$(git hash-object -w "$f"); git update-index --add --cacheinfo 100644,$b,wip-notes/slow/$(basename "$f"); done
w=$(git commit-tree $(git write-tree) -p HEAD -m "WIP, never merge: the two slow daemon tests as they stand (INFRA-10514)")
git push --force origin $w:refs/heads/wip/INFRA-10514-slow-daemon-tests 2>&1 | tail -1
echo "pushed $w"; git show --stat --format=%h $w | cat
