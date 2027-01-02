# join-after.sh <pull request> <its newest head that my branch holds> <my tip>: joins main into my tip once that pull request stands on main as one commit.
# General form (dispatch://INFRA-10505/comment/e6e9f219-4a99-4177-8e3e-55b65c8165e4): the merge base is "main as my tip holds it, with the pull request on it".
# TRIAL_MAIN=<commit> tries it against that commit, and makes the join without a ref. Writes og/joined.commit.
set -eu
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
L=$(git rev-parse --verify "$2^{commit}"); H=$(git rev-parse --verify "$3^{commit}")
if [ -z "${TRIAL_MAIN:-}" ]; then
  P=$(git ls-remote origin refs/heads/legion/INFRA-10514.old-gone | cut -f1); M=$(git ls-remote origin refs/heads/main | cut -f1); git fetch -q --no-tags origin $M --negotiation-tip=origin/main --negotiation-tip=$H
  git merge-base --is-ancestor $P $H || { echo "$3 does not hold the pushed head $P"; exit 1; }
  SQ=$(gh pr view $1 --repo cybermonklabs/legion --json state,mergeCommit --jq 'select(.state=="MERGED")|.mergeCommit.oid'); [ -n "$SQ" ] && git merge-base --is-ancestor $SQ $M || { echo "#$1 is not on main"; exit 1; }
else M=$(git rev-parse --verify "$TRIAL_MAIN^{commit}"); fi
git merge-base --is-ancestor $L $H || { echo "my tip does not hold $2: give the newest head of #$1 that it holds"; exit 1; }
X=$(git merge-base $M $H)
T=$(git merge-tree --write-tree $X $L) || { echo "the base itself conflicts"; echo "$T" | grep CONFLICT; exit 1; }
B=$(git commit-tree "$T" -p $X -p $L -m base)
T=$(git merge-tree --write-tree --merge-base=$B $M $H) || { echo "main and my tip conflict"; echo "$T" | grep CONFLICT; exit 1; }
before=$(git diff --shortstat $B $H); after=$(git diff --shortstat $M $T)
echo "main ${M:0:12}, mine ${H:0:12}"; echo "before the join:$before"; echo "after the join: $after"
[ "$before" = "$after" ] || { echo "my change is not the same after the join: no commit made"; exit 1; }
J=$(git commit-tree "$T" -p $H -p $M -F - <<MSG
merge main with #$1 into the deletion of the old places (INFRA-10514)

#$1 is on main as one commit, and this branch holds its commits. So the merge base is main as this branch holds it, with the
newest head of #$1 that the branch holds.

Omp-Session: 01a2d44d-2b4f-79fd-bb12-dc47f620970b
Legion-Role: implementer
MSG
)
echo "$J" | tee $TMPDIR/og/joined${TRIAL_MAIN:+.trial}.commit
