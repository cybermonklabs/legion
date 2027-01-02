# onto.sh: the whole of small-repairs-4 on the newest heads of what it waits for
set -euo pipefail; cd /legion/scratch/tmp/impl; K=refs/keep/alone2
bash alone/s4/join.sh alone2-s4t1 $K-main $K-sr3 "chore: scratch join"
bash alone/s4/join.sh alone2-s4t2 $K-s4t1 $K-eh "chore: scratch join"
bash alone/s4/join.sh alone2-s4t3 $K-s4t2 $K-dl "chore: scratch join"
bash alone/s4/join.sh alone2-s4t4 $K-s4t3 $K-cut "chore: scratch join"
p=$K-s4t4
for c in A B C E D; do bash alone/s4/pick.sh alone2-s4${c}6 $K-s4${c}5 $p | sed -n 1,20p; git -C w-lossj rev-parse -q --verify $K-s4${c}6 >/dev/null; p=$K-s4${c}6; done
