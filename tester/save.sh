set -e
d=$TMPDIR/test10507-small-rows; cd "$LEGION_WORKSPACE"; b=refs/heads/scratch/INFRA-10507-tester-small-rows
p=$(git ls-remote origin $b | cut -f1); git cat-file -e $p
export GIT_INDEX_FILE=$TMPDIR/dl10507/scratch.index; rm -f $GIT_INDEX_FILE; git read-tree --empty
for f in $d/NOTES.md $d/*.sh $d/zz_*_test.go $d/result/*.3c43 $d/result/*.final; do [ -e "$f" ] || continue; o=$(git hash-object -w "$f"); git update-index --add --cacheinfo 100644,$o,tester/${f#$d/}; done
t=$(git write-tree); c=$(printf '%s\n\nNot for merging.\n\nLegion-Role: tester\n' "$1" | git commit-tree $t -p $p); unset GIT_INDEX_FILE
git push origin $c:$b 2>&1 | tail -2; git ls-remote origin $b
