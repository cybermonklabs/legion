set -eu
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
BASE=$1
P=$(git ls-remote origin refs/heads/legion/INFRA-10514.old-gone | cut -f1); H=$(git rev-parse --verify "$2^{commit}"); M=${TRIAL_MAIN:-$(git ls-remote origin refs/heads/main | cut -f1)}; [ -n "${TRIAL_MAIN:-}" ] || git fetch -q origin $M; git fetch -q origin $P $BASE
git merge-base --is-ancestor $P $H || { echo "$2 does not hold the pushed head $P"; exit 1; }
git merge-base --is-ancestor $BASE $H || { echo "my branch does not hold $BASE: give the newest head of #22250 that it holds"; exit 1; }
if [ -z "${TRIAL_MAIN:-}" ]; then
SQ=$(gh pr view 22250 --repo cybermonklabs/legion --json state,mergeCommit --jq 'select(.state=="MERGED")|.mergeCommit.oid'); [ -n "$SQ" ] && git merge-base --is-ancestor $SQ $M || { echo "#22250 is not on main"; exit 1; }
else SQ=$TRIAL_MAIN; fi
echo "main ${M:0:12}, #22250 landed as ${SQ:0:12}, mine ${H:0:12}"
T=$(git merge-tree --write-tree --merge-base=$BASE $M $H) || { echo "$T" | grep CONFLICT; exit 1; }
[ "$(git merge-base $H $M)" = "$(git merge-base $BASE $M)" ] || { echo "my branch holds a newer main than $BASE: use the general form, dispatch://INFRA-10505/comment/e6e9f219-4a99-4177-8e3e-55b65c8165e4"; exit 1; }
before=$(git diff --shortstat $BASE $H); after=$(git diff --shortstat $M $T)
echo "before the join:$before"; echo "after the join: $after"
[ "$before" = "$after" ] || { echo "the deletion is not the same after the join: no commit made"; exit 1; }
[ -z "${TRIAL_MAIN:-}" ] || { echo "trial: no commit made"; exit 0; }
J=$(git commit-tree "$T" -p $H -p $M -F - <<MSG
merge main with #22250 into the deletion of the old places (INFRA-10514)

#22250 is on main as one commit, and this branch holds its commits. So the merge base is the newest head of #22250 that this
branch holds.

Omp-Session: 01a2d44d-2b4f-79fd-bb12-dc47f620970b
Legion-Role: implementer
MSG
)
echo "$J" | tee $TMPDIR/og/joined.commit
