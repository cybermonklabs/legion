# c2.sh <path in the repository> <local file> <message file>: one commit of one file on the pushed second-wave head, then push
set -e
G=/legion/repos/github.com/cybermonklabs/legion; W=/legion/scratch/tmp/w2; P=$(cat $W/merged)
export GIT_INDEX_FILE=$W/c2.index; rm -f $GIT_INDEX_FILE; git -C $G read-tree $P
git -C $G update-index --cacheinfo 100644,$(git -C $G hash-object -w $2),$1
T=$(git -C $G write-tree); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
N='legion-implementer[bot]'; M='343353655+legion-implementer[bot]@users.noreply.github.com'
C=$(GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$M GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$M git -C $G commit-tree $T -p $P -F $3)
git -C $G diff $P $C | cat
echo $C > $W/merged; git -C $G push -q origin $C:refs/heads/scratch/INFRA-10507-w2-refs 2>&1 | grep -v '^remote' | tail -2 || true
[ "$(git -C $G ls-remote origin refs/heads/scratch/INFRA-10507-w2-refs | cut -f1)" = "$C" ] && { echo $C > $W/head; echo "pushed $C"; }
