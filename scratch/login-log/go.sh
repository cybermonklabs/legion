#!/usr/bin/env bash
# go.sh N DIR LABEL...: scratch commit login-log-N from DIR, push it, run the labels on it
n=$1 d=$2; shift 2
cd /legion/scratch/tmp/impl || exit 2
bash login-log/scratch.sh $n $d $PWD/login-log/msg-wip.txt >login-log/scratch-$n.out 2>&1 || { tail -5 login-log/scratch-$n.out; exit 1; }
tail -1 login-log/scratch-$n.out
bash login-log/run.sh $n "$(git -C w-lossj rev-parse refs/keep/login-log-$n)" "$@"
grep -hE "^//.* (PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|^ERROR|\.go:[0-9]+:[0-9]+: |TEST_EXIT=" login-log/run-$n.console | sort -u | head -40
