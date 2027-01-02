set -e
G=/legion/repos/github.com/cybermonklabs/legion; W=/legion/scratch/tmp/w2
P=$(cat $W/merged); F=packages/envoy/internal/dispatch/docs/refs_forms_drain_test.go
git -C $G grep -n -A12 'func blockIndexService(' $P -- packages/envoy/internal/dispatch/docs | cut -d: -f3- | cut -c1-150
git -C $G grep -n 'formsDutyIdle' $P -- packages/envoy/internal/dispatch | cut -d: -f2- | cut -c1-170
export GIT_INDEX_FILE=$W/c1.index; rm -f $GIT_INDEX_FILE
git -C $G read-tree $P
B=$(git -C $G hash-object -w $W/stuck_test.go)
git -C $G update-index --cacheinfo 100644,$B,$F
T=$(git -C $G write-tree); rm -f $GIT_INDEX_FILE
N='legion-implementer[bot]'; M='343353655+legion-implementer[bot]@users.noreply.github.com'
C=$(GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$M GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$M git -C $G commit-tree $T -p $P -F $W/c1.msg)
git -C $G diff --stat $P $C | cat
echo $C > $W/merged; echo "commit $C"
