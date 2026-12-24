#!/usr/bin/env bash
# Tester's throwaway: stage then run control batches, one chain per argument group.
set -u
cd "$(dirname "$0")"
export CTL_HEAD=57e7ed017a0dfa120d32ee8966097bf7b9694489
chain() {
  for spec in "$@"; do
    b=${spec%%:*}; ids=${spec#*:}
    python3 ctl.py stage "$b" ${ids//,/ } >> chains.log 2>&1 || { echo "STAGE FAILED $b" >> chains.log; continue; }
    python3 ctl.py run "$b" >> chains.log 2>&1
    echo "DONE $b $(date -u +%T)" >> chains.log
  done
}
chain g1:k01,k02,k03,k04,k05,k06 g2:k07,k08,k09,k10,k11,k12 g3:k13,k14,k15,k16,k17,k18 g4:k19,k20,k21,k22,k22x g5:k23a,k23b,k24,k25 &
chain s1:t01,t01x,t02,t03,t04,t05 s2:t06,t07,t08a,t08b,t09,t10 s3:t11,t12,t13,t14,t15,t16 &
chain m1:q01,q02,q03,n01,n02,n02a,n02b m2:f01,f02,f03,f04,f05,f06,f07,f08,f09a,f09b,f10a,f10b,f10c,f10d,f10e,f11 s4:t17,t18,t19,t20,t21,t22 s5:t23,t24,t25,t26,t27,t28 s6:t29,t30,t31,t32 &
wait
echo ALL_CHAINS_DONE >> chains.log
