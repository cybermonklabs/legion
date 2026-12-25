#!/usr/bin/env bash
# Tester's throwaway: stage then run the c-senders-skip control batches at the head's scratch ref.
set -u
cd "$(dirname "$0")"
export CTL_HEAD=60fe69f988878274204e3d84843b26e43d4f707f
chain() {
  for spec in "$@"; do
    b=${spec%%:*}; ids=${spec#*:}
    python3 ctl.py stage "$b" ${ids//,/ } >> chains.log 2>&1 || { echo "STAGE FAILED $b" >> chains.log; continue; }
    python3 ctl.py run "$b" >> chains.log 2>&1
    echo "DONE $b $(date -u +%T)" >> chains.log
  done
}
chain s1:t01,t01x,t02,t03,t04,t05 s4:t17,t18,t19,t20,t21,t22 &
chain s2:t06,t07,t08a,t08b,t09,t10 s5:t23,t24,t25,t26,t26b,t27,t28 &
chain s3:t11,t12,t13,t14,t15,t16 s6:t29,t30,t31,t32,tkeyx &
wait
echo ALL_CHAINS_DONE >> chains.log
