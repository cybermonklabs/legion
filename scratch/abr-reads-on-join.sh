# abr-reads-on-join.sh <join ref> <keep ref> <branch> <vet name>: the small change as one commit on the join, pushed and vetted.
J=${1:?}; K=${2:?}; BR=${3:?}; V=${4:?}
I=/legion/scratch/tmp/impl-9354; N=$I/n15; C=/legion/scratch/tmp/clones/presence-write
P=$(git -C $C rev-parse "$J") || exit 1
mapfile -t files < $N/abr-reads-join.files
bash $N/abr-commit.sh "$P" $N/abr-reads-green.msg "$K" $N/abr-reads-join "${files[@]}" || exit 1
H=$(git -C $C rev-parse "$K"); [ "$(git -C $C rev-parse "$K^")" = "$P" ] || { echo "no new commit"; exit 1; }
git -C $C push origin "$H:refs/heads/$BR"; echo "push $?"
bash $I/w/rvet.sh "$V" "$H" "$P"
echo "small change on the join $H"
