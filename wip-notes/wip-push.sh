set -e
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
c=$(jj log -r @ --no-graph -T commit_id)
export GIT_INDEX_FILE=$TMPDIR/og/wip2.index; rm -f $GIT_INDEX_FILE; git read-tree $c
git rm -q --cached --ignore-unmatch packages/envoy/internal/dispatch/store/zz_measure_test.go
for f in msg.txt join.sh later.md join.txt runs.json lookout.sh slow-final.py trial.sh slow-body.md make-body.py body_proof.md wip-slow.sh body.md body_tail.md floor.py pause-body.md plan23.txt spec.txt zz_measure_test.go.txt wip.sh wip-push.sh; do
  [ -f $TMPDIR/og/$f ] || continue
  b=$(git hash-object -w $TMPDIR/og/$f); git update-index --add --cacheinfo 100644,$b,wip-notes/$f
done
t=$(git write-tree); parents=""; for p in $(git log -1 --format=%P $c); do parents="$parents -p $p"; done
w=$(git commit-tree $t $parents -m "WIP, never merge: the deletion as it stands, with notes (INFRA-10514)")
git push --force origin $w:refs/heads/wip/INFRA-10514-implementer-2 2>&1 | tail -1 >&2
echo $w
