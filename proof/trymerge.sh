# trymerge.sh <ours commit file> <new main file> <merge output> <tree file>: merges the newest main on trial and lists the conflicts.
B=/legion/scratch/tmp/bc; cd $LEGION_WORKSPACE
git fetch -q --filter=blob:none origin refs/heads/main:refs/remotes/origin/main; M=$(git rev-parse origin/main); echo $M > $B/$2
git -c merge.renames=false merge-tree --write-tree --name-only $(cat $B/$1) $M > $B/$3; echo "main $M, merge exit $?"; head -1 $B/$3 > $B/$4; sed -n '2,/^$/p' $B/$3; date -u +%T
