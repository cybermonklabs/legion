#!/usr/bin/env bash
# go4.sh N DIR MSG LABEL...: part 4's files of DIR on part 3's commit as login-log-N, pushed, and the labels on it
n=$1 d=$2 m=$3; shift 3
cd /legion/scratch/tmp/impl || exit 2
P=${P:-947a145f0ec0c952914a6ad3e9ddba7a252198c4}
{ bash commit1.sh login-log-$n $P $d $PWD/login-log/$m $(cat login-log/files4.txt) &&
  c=$(git -C w-lossj rev-parse refs/keep/login-log-$n) &&
  git -C w-lossj -c pack.threads=1 push -q origin $c:refs/heads/legion/INFRA-9351.wip-log-$n; } >login-log/scratch-$n.out 2>&1 || { tail -5 login-log/scratch-$n.out; exit 1; }
echo "pushed $n $c"
[ $# -eq 0 ] && exit
bash login-log/run.sh $n $c "$@"
grep -hE "^//.* (PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|^ERROR|\.go:[0-9]+:[0-9]+: |TEST_EXIT=" login-log/run-$n.console | sort -u | head -40
