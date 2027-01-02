set -e
d=$TMPDIR/test10507-small-rows; cd "$LEGION_WORKSPACE"; b=refs/heads/scratch/INFRA-10507-tester-small-rows
p=$(timeout 60 git ls-remote origin $b | cut -f1); git cat-file -e $p
export GIT_INDEX_FILE=$(mktemp $TMPDIR/dl10507/index.XXXX); rm -f $GIT_INDEX_FILE; git read-tree --empty
ls $d/NOTES.md $d/*.sh $d/zz_*_test.go $d/result/*.3c43 $d/result/*.final > $TMPDIR/dl10507/paths
git hash-object -w --stdin-paths < $TMPDIR/dl10507/paths > $TMPDIR/dl10507/oids
paste -d' ' $TMPDIR/dl10507/oids $TMPDIR/dl10507/paths | while read -r o f; do printf '100644 %s\ttester/%s\n' "$o" "${f#$d/}"; done | git update-index --add --index-info
t=$(git write-tree); c=$(printf '%s\n\nNot for merging.\n\nLegion-Role: tester\n' "$1" | git commit-tree $t -p $p); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
git push origin $c:$b 2>&1 | tail -2
