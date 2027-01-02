# beside.sh <artifacts dir of the real run> : makes and pushes the commit with the new baseline, and the two controls
set -euo pipefail
H=$TMPDIR/tester10598; R=$H/head; A=$1; HEAD=7b9197f781719db06f6e66b681cab0bff1f91c5f; URL=https://github.com/cybermonklabs/legion
MAIN=$(cat $A/github-main); M=packages/envoy/internal/dispatch/store/migrations; T=packages/envoy/internal/dispatch/api/tests/issues
git -C $R fetch -q $URL $MAIN
tree=$(git -C $R merge-tree --write-tree $MAIN $HEAD)
commit() { # parent tree message -> commit
  git -C $R commit-tree $2 -p $1 ${3:+-p $3} -m "$4"; }
X=$H/made; rm -rf $X; mkdir $X; tar -xf $A/made.tar -C $X
with() { # base tree, list of "path file" on stdin -> tree
  export GIT_INDEX_FILE=$(mktemp -u); git -C $R read-tree $1
  while read -r path file; do git -C $R update-index --add --cacheinfo 100644,$(git -C $R hash-object -w $file),$path; done
  git -C $R write-tree; rm $GIT_INDEX_FILE; unset GIT_INDEX_FILE; }
t1=$( (cd $X; find . -type f | sed 's#^\./##') | while read -r p; do echo "$p $X/$p"; done | with $tree)
C=$(git -C $R commit-tree $t1 -p $MAIN -p $HEAD -m "trial: the new baseline beside the head merged with main")
name=$(cd $X; find . -name '*_baseline.up.sql' | sed 's#^\./##')
{ cat $X/$name; echo 'delete from public.comments;'; } > $H/made-delete.sql
D=$(git -C $R commit-tree $(echo "$name $H/made-delete.sql" | with $t1) -p $C -m "control: the new baseline deletes the comments")
for f in projection_sql_guard_test.go projection_migrations_guard_test.go; do git -C $R show 77da914969b86e07455346ef46d4f9982261bbdb:$T/$f > $H/old-$f; done
O=$(git -C $R commit-tree $(printf "$T/projection_sql_guard_test.go $H/old-projection_sql_guard_test.go\n$T/projection_migrations_guard_test.go $H/old-projection_migrations_guard_test.go\n" | with $t1) -p $C -m "control: the guard of 21983 beside the new baseline")
git -C $R diff --stat $tree $t1 | cat; git -C $R diff --stat $C $D | cat; git -C $R diff --stat $C $O | cat
git -C $R push -q -f $URL $C:refs/heads/scratch-infra-10598-tester-beside $D:refs/heads/scratch-infra-10598-tester-delete $O:refs/heads/scratch-infra-10598-tester-oldguard 2>&1 | grep -v '^remote' || true
echo "$C" > $H/beside.commit; echo "$D" > $H/delete.commit; echo "$O" > $H/oldguard.commit; echo "beside $C delete $D oldguard $O"
