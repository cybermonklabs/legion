#!/usr/bin/env bash
# Tester's throwaway: stage then run the c-guard control batches at the split commit's scratch ref.
set -u
cd "$(dirname "$0")"
export CTL_HEAD=7913ff239db88dec91e9c763d5f5035b3a16ec71
chain() {
  for spec in "$@"; do
    b=${spec%%:*}; ids=${spec#*:}
    python3 ctl.py stage "$b" ${ids//,/ } >> chains.log 2>&1 || { echo "STAGE FAILED $b" >> chains.log; continue; }
    python3 ctl.py run "$b" >> chains.log 2>&1
    echo "DONE $b $(date -u +%T)" >> chains.log
  done
}
chain g1:k01,k02,k03,k04,k05,k06 g4:k19,k20,k21,k22,k22x &
chain g2:k07,k08,k09,k10,k11,k12 g5:k23a,k23b,k24,k25 &
chain g3:k13,k14,k14b,k15,k16,k17,k18 &
wait
echo ALL_CHAINS_DONE >> chains.log
