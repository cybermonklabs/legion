# The run commit: this tree, and for the two-build tests the fill-out branch as both older builds. A pin must be a commit of
# main, which that branch is not yet, so this commit alone drops that check of release-source.sh.
set -e
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
older=$1
c=$(jj log -r @ --no-graph -T commit_id)
export GIT_INDEX_FILE=$TMPDIR/og/wip.index; rm -f $GIT_INDEX_FILE; git read-tree $c
put() { b=$(git hash-object -w --stdin); git update-index --cacheinfo "$1,$b,$2"; }
git show $c:packages/envoy/scripts/release-source.sh | python3 -I -c '
import sys; s=sys.stdin.read(); i=s.index("\"$git\" -C \"$work/history\" merge-base --is-ancestor \"$commit\""); j=s.index("\"$git\" -C \"$work/repo\" archive", i); sys.stdout.write(s[:i]+s[j:])' | put "$(git ls-tree $c packages/envoy/scripts/release-source.sh | cut -c1-6)" packages/envoy/scripts/release-source.sh
git show $c:packages/envoy/scripts/dispatch-build-pins.txt | sed -E "s/^(PREVIOUS_RELEASE|ROLLBACK_FLOOR)_COMMIT=.*/\1_COMMIT=$older/" | put 100644 packages/envoy/scripts/dispatch-build-pins.txt
git show $c:packages/envoy/cmd/dispatch/twobuild_step_test.go | sed -E "s/^(const rollbackFloorRelease = ).*/\1\"$older\"/" | put 100644 packages/envoy/cmd/dispatch/twobuild_step_test.go
t=$(git write-tree); parents=""; for p in $(git log -1 --format=%P $c); do parents="$parents -p $p"; done
w=$(git commit-tree $t $parents -m "WIP, never merge: a run of the deletion beside $older (INFRA-10514)")
git push --force origin $w:refs/heads/wip/INFRA-10514-implementer-2-run 2>&1 | tail -1 >&2
echo $w > $TMPDIR/og/run.commit; echo $w
