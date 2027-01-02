# usage: rec-carry.sh <tested head> <newest head>: reason.txt; only if #19752 stands at the newest head
set -u; H=$1; N=$2; WHY=$(cat reason.txt); [ ${#WHY} -le 300 ] || { echo "the reason has ${#WHY} characters"; exit 2; }
P=$(legion gh pr view 19752 -R cybermonklabs/legion --json headRefOid,state -q '[.headRefOid,.state]|@tsv'); echo "head $P"; case "$P" in $N*OPEN) ;; *) echo "the pull request does not stand at $N"; exit 1;; esac
for c in lc-v-running lc-v-faults lc-v-mail-order lc-v-private lc-v-loss lc-v-model; do dispatch result --issue INFRA-8535 --check $c --commit $N --carried-from $H --reason "$WHY" > out.carry.$c 2>&1; x=$?; echo "== $c carried to ${N:0:12} exit $x"; [ $x = 0 ] || tail -5 out.carry.$c | cut -c1-500; done
