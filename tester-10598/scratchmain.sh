# scratchmain.sh <head> <head of the base branch> : merges both onto GitHub's main, pushes that as one commit, and prints it
set -e; R=$TMPDIR/tester10598/head; U=https://github.com/cybermonklabs/legion; C=$1; B=$2
export GIT_AUTHOR_NAME=trial GIT_AUTHOR_EMAIL=trial@example.com GIT_COMMITTER_NAME=trial GIT_COMMITTER_EMAIL=trial@example.com
M=$(git -C $R ls-remote $U refs/heads/main | cut -f1); git -C $R fetch -q $U $M; git -C $R fetch -q $U $B; git -C $R fetch -q $U $C
t1=$(git -C $R merge-tree --write-tree $B $C); X=$(git -C $R commit-tree $t1 -p $B -p $C -m "the base branch with the head")
t2=$(git -C $R merge-tree --write-tree $M $X); T=$(git -C $R commit-tree $t2 -p $M -m "the head, as a squash merge onto main makes it")
git -C $R push -q $U $T:refs/heads/scratch-infra-10598-tester-main2 2>&1 | grep -v ^remote || true
[ "$(git -C $R ls-remote $U refs/heads/scratch-infra-10598-tester-main2 | cut -f1)" = $T ] && echo $T > $TMPDIR/tester10598/scratchmain2.commit && echo "main $M scratch $T"
