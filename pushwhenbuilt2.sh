# pushwhenbuilt2.sh <sha> <log> <word>...: push once the log holds "<word> exit 0" for each word and main has no conflict
set -u
S=$1; L=$2; shift 2; B=legion/INFRA-10519.record-code; R=$TMPDIR/rec
G=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir)
for w in "$@"; do
  until grep -q "^$w exit" $L 2>/dev/null; do sleep 2; done; grep "^$w exit" $L
  grep -q "^$w exit 0" $L || { echo "NOT PUSHED: $w failed"; exit 3; }
done
grep -q "^tree $S" $L || { echo "NOT PUSHED: the log is of another tree"; exit 4; }
timeout 100 git --git-dir=$G fetch -q --no-tags origin main:refs/remotes/origin/main; M=$(git --git-dir=$G rev-parse refs/remotes/origin/main)
git --git-dir=$G merge-tree --write-tree --name-only $S $M > $R/lastmt.txt || { echo "NOT PUSHED: conflict with $M"; sed -n '2,/^$/p' $R/lastmt.txt; exit 7; }
echo "clean against $M $(date -u +%T)"
old=$(git --git-dir=$G ls-remote origin refs/heads/$B | cut -f1)
git --git-dir=$G merge-base --is-ancestor $old $S || { echo "NOT PUSHED: $old is no ancestor"; exit 5; }
git --git-dir=$G push origin $S:refs/heads/$B 2>&1 | tail -3
new=$(git --git-dir=$G ls-remote origin refs/heads/$B | cut -f1); echo "origin $new $(date -u +%T)"; [ "$new" = "$S" ] || exit 6
cd $R; python3 -I after_push.py $S $(git --git-dir=$G rev-parse $S^2) && gh pr edit 21562 --repo cybermonklabs/legion --body-file body-now.md
gh pr view 21562 --repo cybermonklabs/legion --json headRefOid,isDraft,mergeable -q '[.headRefOid,.isDraft,.mergeable]|@tsv'; date -u +%T
