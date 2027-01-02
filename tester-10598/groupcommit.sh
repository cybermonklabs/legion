# groupcommit.sh <commit: head + baseline> <group commit> <main> : the group's own files of migrations/ laid over that commit; prints the new commit
set -euo pipefail; export GIT_AUTHOR_NAME=trial GIT_AUTHOR_EMAIL=trial@example.com GIT_COMMITTER_NAME=trial GIT_COMMITTER_EMAIL=trial@example.com
R=$TMPDIR/tester10598/head; U=https://github.com/cybermonklabs/legion; C=$1; G=$2; N=$3; M=packages/envoy/internal/dispatch/store/migrations
for c in $C $G $N; do git -C $R cat-file -e $c 2>/dev/null || git -C $R fetch -q $U $c; done; base=$(git -C $R merge-base $N $G)
export GIT_INDEX_FILE=$(mktemp -u); git -C $R read-tree $C; n=0
while read -r a f; do [ $a = A ] || { echo "the group does $a to $f" >&2; continue; }
  here=$(git -C $R rev-parse -q --verify $C:$f || true); its=$(git -C $R rev-parse $G:$f)
  if [ -n "$here" ]; then [ $here = $its ] || { echo "ANOTHER TEXT: $f" >&2; exit 1; }; continue; fi
  git -C $R update-index --add --cacheinfo 100644,$its,$f; n=$((n+1)); done < <(git -C $R diff --no-renames --name-status $base $G -- $M)
t=$(git -C $R write-tree); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
c=$(git -C $R commit-tree $t -p $C -m "trial: the files of group ${G:0:12} over ${C:0:12}"); git -C $R push -q -f $U $c:refs/heads/scratch-infra-10598-tester-group 2>&1 | grep -v '^remote' || true
echo "laid $n files over" >&2; echo $c
