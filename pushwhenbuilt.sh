# pushwhenbuilt.sh <sha> <build log> <main joined>: push the commit as soon as the log says that it builds
set -u
S=$1; L=$2; M=$3; B=legion/INFRA-10519.record-code
G=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir)
until grep -q "^build exit" $L; do sleep 2; done
grep "^build exit" $L
grep -q "^build exit 0" $L || { echo "NOT PUSHED: the build failed"; exit 3; }
grep -q "^tree $S" $L || { echo "NOT PUSHED: the log is of another tree"; exit 4; }
old=$(git --git-dir=$G ls-remote origin refs/heads/$B | cut -f1)
git --git-dir=$G merge-base --is-ancestor $old $S || { echo "NOT PUSHED: $old is no ancestor"; exit 5; }
git --git-dir=$G push origin $S:refs/heads/$B 2>&1 | tail -3
new=$(git --git-dir=$G ls-remote origin refs/heads/$B | cut -f1); echo "origin $new $(date -u +%T)"
[ "$new" = "$S" ] || exit 6
cd $TMPDIR/rec; python3 -I after_push.py $S $M && gh pr edit 21562 --repo cybermonklabs/legion --body-file body-now.md
gh pr view 21562 --repo cybermonklabs/legion --json headRefOid,isDraft,mergeable -q '[.headRefOid,.isDraft,.mergeable]|@tsv'; date -u +%T
