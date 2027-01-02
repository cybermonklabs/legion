#!/usr/bin/env bash
# fault4.sh N BASE-N: the planted patches of faults4 on the commit login-log-BASE-N as login-log-N, pushed, and run in full
n=$1 b=$2
cd /legion/scratch/tmp/impl || exit 2
until git -C w-lossj rev-parse -q --verify refs/keep/login-log-$b >/dev/null; do sleep 10; done
p=$(cd login-log/faults4 && find packages -name '*.patch')
{ bash commit1.sh login-log-$n refs/keep/login-log-$b login-log/faults4 $PWD/login-log/msg-wip.txt $p &&
  c=$(git -C w-lossj rev-parse refs/keep/login-log-$n) &&
  git -C w-lossj -c pack.threads=1 push -q origin $c:refs/heads/legion/INFRA-9351.wip-log-$n; } >login-log/scratch-$n.out 2>&1 || { tail -5 login-log/scratch-$n.out; exit 1; }
echo "pushed $n $c"
bash login-log/mutants.sh $n $c $(basename -a -s .patch $p)
