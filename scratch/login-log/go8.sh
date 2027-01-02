#!/usr/bin/env bash
# go8.sh N BASE TREE MSG FILELIST LABEL...: the files of FILELIST in login-log/TREE on BASE as login-log-N, pushed, and the labels on it
n=$1 b=$2 d=$3 m=$4 f=$5; shift 5
cd /legion/scratch/tmp/impl || exit 2
{ bash commit1.sh login-log-$n $b login-log/$d $PWD/login-log/$m $(cat login-log/$f) &&
  c=$(git -C w-lossj rev-parse refs/keep/login-log-$n) &&
  git -C w-lossj -c pack.threads=1 push -q origin $c:refs/heads/legion/INFRA-9351.wip-log-$n; } >login-log/scratch-$n.out 2>&1 || { tail -5 login-log/scratch-$n.out; exit 1; }
echo "pushed $n $c"
[ $# -eq 0 ] && exit
bash login-log/run.sh $n $c "$@"
grep -hE "^//.* (PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|^ERROR|\.go:[0-9]+:[0-9]+: |TEST_EXIT=" login-log/run-$n.console | sort -u | cut -c1-220 | head -60
