set -e
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
c=$(jj log -r @ --no-graph -T commit_id)
export GIT_INDEX_FILE=$TMPDIR/og/wip2.index; rm -f $GIT_INDEX_FILE; git read-tree $c
git rm -q --cached --ignore-unmatch packages/envoy/internal/dispatch/store/zz_measure_test.go
for f in msg.txt join.sh later.md join.txt runs.json lookout.sh slow-final.py trial.sh slow-body.md make-body.py body_proof.md wip-slow.sh body.md body_tail.md floor.py pause-body.md plan23.txt spec.txt zz_measure_test.go.txt wip.sh wip-push.sh heal.sh r10.sh cases.py next.commit pins.py words.py tag-of.sh revert.sh revert-msg.txt rehearse-landing.sh rv-check.sh renumber.py schema-same.sh rn.sh rv-db2.sh rv-serve.sh zz_revert_test.go.txt r11.sh rehearsal.md rv-mixed.sh resolve.py jc-new.sh join-after.sh fragment.py; do
  [ -f $TMPDIR/og/$f ] || continue
  b=$(git hash-object -w $TMPDIR/og/$f); git update-index --add --cacheinfo 100644,$b,wip-notes/$f
done
t=$(git write-tree); parents=""; for p in $(git log -1 --format=%P $c); do parents="$parents -p $p"; done
old=$(git ls-remote origin refs/heads/wip/INFRA-10514-implementer-2 | cut -f1); [ -n "$old" ] && { git fetch -q origin $old; parents="$parents -p $old"; }
w=$(git commit-tree $t $parents -m "WIP, never merge: the deletion as it stands, with notes (INFRA-10514)")
git push origin $w:refs/heads/wip/INFRA-10514-implementer-2 2>&1 | tail -1 >&2
echo $w
