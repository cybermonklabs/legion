# realhead.sh <main that holds the group> : the next head of #21562, as a merge of main into the approved head.
# Its tree is main's tree with the trial's own change (group tip -> join) applied. Pushes nothing.
set -eu
M=$1; J=${JOIN:-$(cat $TMPDIR/rec/g5/join.txt)}; T=${TIP:-fd4236351981e694da252e1e976a4db68b198e3f}; H=${HEAD_NOW:-b2a5913347715e1fce725ddb796599071dbe7d4c}
P1=cfb3864fb407c83e656c4b1114c75f7260416987; P2=6f0ee1291d7dcefccb9b8863591615ad31003e06
cd $TMPDIR/join/legion
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
tr=$'\n\nOmp-Session: 01a2cfc4-bd68-7cf8-9a3a-c2d063a5049b\nLegion-Role: implementer'
if ! out=$(git merge-tree --write-tree --name-only --merge-base=$T $J $M); then echo "CONFLICT over the trial:"; echo "$out"; exit 1; fi
tree=$(echo "$out" | head -1)
m=$(git commit-tree $tree -p $H -p $M -m "merge main into the release without the delivery record (INFRA-10519)$tr")
n=$(git commit-tree $tree -p $m -p $P1 -p $P2 -m "merge the two earlier tasks' branches, which main holds squashed (INFRA-10519)$tr")
echo "merge $m"; echo "head $n"
echo "own change on main: $(git diff $M $n | git patch-id --stable | cut -d' ' -f1)"
echo "own change of trial: $(git diff $T $J | git patch-id --stable | cut -d' ' -f1)"
git diff --shortstat $M $n; git diff --shortstat $T $J
diff <(git diff --name-only $M $n) <(git diff --name-only $T $J) && echo "the same files"
git merge-base --is-ancestor $P1 $n && git merge-base --is-ancestor $P2 $n && echo "both parents are in"
