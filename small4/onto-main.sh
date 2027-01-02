# onto-main.sh: the four commits of small-repairs-4 on main, once #23032, #23205 and #23319 are there
set -euo pipefail; cd /legion/scratch/tmp/impl; K=refs/keep/alone2
git -C w-lossj fetch -q --no-tags origin +main:$K-main
p=$K-main
for c in A B C E; do bash alone/s4/pick.sh alone2-s4${c}7 $K-s4${c}6 $p; git -C w-lossj rev-parse -q --verify $K-s4${c}7 >/dev/null; p=$K-s4${c}7; done
git -C w-lossj -c pack.threads=1 push -q origin +$(git -C w-lossj rev-parse $K-s4E7):refs/heads/legion/INFRA-9351.wip-small4-1
git -C w-lossj rev-parse $K-s4E7 $K-main
