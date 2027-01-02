#!/usr/bin/env bash
# final.sh N LABEL...: the part's one commit on the base as login-log-N, pushed, and the labels on it
n=$1; shift
cd /legion/scratch/tmp/impl || exit 2
bash login-log/scratch.sh $n w-log $PWD/login-log/msg.txt >login-log/scratch-$n.out 2>&1 || { tail -5 login-log/scratch-$n.out; exit 1; }
tail -1 login-log/scratch-$n.out
bash login-log/run.sh $n "$(git -C w-lossj rev-parse refs/keep/login-log-$n)" "$@"
grep -hE "^//.* (FAILED|TIMEOUT|NO STATUS|FLAKY)|^ERROR|\.go:[0-9]+:[0-9]+: |TEST_EXIT=|Executed" login-log/run-$n.console | sort -u | head -40
grep -hE "^//.* PASSED" login-log/run-$n.console | sort -u | wc -l
