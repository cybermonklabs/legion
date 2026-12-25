#!/usr/bin/env bash
# Tester's throwaway: stage then run control batches, one chain per argument group.
set -u
cd "$(dirname "$0")"
export CTL_HEAD=e3eb4b68cdbf7d379704a3732158682a3d653a37
chain() {
  for spec in "$@"; do
    b=${spec%%:*}; ids=${spec#*:}
    python3 ctl.py stage "$b" ${ids//,/ } >> chains.log 2>&1 || { echo "STAGE FAILED $b" >> chains.log; continue; }
    python3 ctl.py run "$b" >> chains.log 2>&1
    echo "DONE $b $(date -u +%T)" >> chains.log
  done
}
chain g1:k01,k02,k03,k04,k05,k06,k07 g4:k22,k22x,k23a,k23b &
chain g2:k08,k09,k10,k11,k12,k13,k14 &
chain g3:k15,k16,k17,k18,k19,k20,k21 g5:k24,k25 &
wait
echo ALL_CHAINS_DONE >> chains.log
