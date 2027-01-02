#!/usr/bin/env bash
# usage: carry.sh <move commit> <out dir> <pr>...
set -uo pipefail
C=/legion/repos/github.com/cybermonklabs/legion; m=$1; o=$2; shift 2; mkdir -p $o
g() { git -C $C -c merge.renameLimit=2000 -c pack.threads=1 -c pack.windowMemory=100m "$@"; }
main=$(g ls-remote origin refs/heads/main | cut -f1); g cat-file -e $main 2>/dev/null || g fetch -q --no-tags origin $main
echo "main $main"
if [ ! -s $o/landed ]; then
  tree=$(g merge-tree --write-tree $main $m > $o/landed.out 2>&1; echo $? > $o/landed.code; head -1 $o/landed.out)
  echo "the move on main: exit $(cat $o/landed.code) $tree"; g commit-tree "$tree" -p $main -m landed > $o/landed
fi
landed=$(cat $o/landed); main=$(g rev-parse $landed^)
for n in "$@"; do
  h=$(g ls-remote origin refs/pull/$n/head | cut -f1); g cat-file -e $h 2>/dev/null || g fetch -q --no-tags origin $h || { echo "$n: no fetch"; continue; }
  g merge-tree --write-tree --name-only --no-messages $main $h > $o/$n.main 2>&1; a=$?
  g merge-tree --write-tree --name-only --no-messages $landed $h > $o/$n.move 2>&1; b=$?
  echo "$n $h main=$a move=$b new: $(comm -13 <(tail -n +2 $o/$n.main | sort -u) <(tail -n +2 $o/$n.move | sort -u) | tr '\n' ' ')"
done
