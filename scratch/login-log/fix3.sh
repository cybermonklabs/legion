#!/usr/bin/env bash
# fix3.sh N red|full LABEL...: the repairs of part 3 on 947a145f as login-log-N, pushed, and the labels on it
n=$1 k=$2; shift 2
cd /legion/scratch/tmp/impl || exit 2
P=947a145f0ec0c952914a6ad3e9ddba7a252198c4 T=packages/envoy/internal/cipher/natscallout/decision_log_test.go
if [ $k = red ]; then f=$T m=msg-wip.txt; else f=$(cat login-log/files-fix3.txt) m=msg-fix3.txt; fi
{ bash commit1.sh login-log-$n $P login-log/fix3tree $PWD/login-log/$m $f &&
  c=$(git -C w-lossj rev-parse refs/keep/login-log-$n) &&
  git -C w-lossj -c pack.threads=1 push -q origin $c:refs/heads/legion/INFRA-9351.wip-log-$n; } >login-log/scratch-$n.out 2>&1 || { tail -5 login-log/scratch-$n.out; exit 1; }
echo "pushed $n $c"
bash login-log/run.sh $n $c "$@"
grep -hE "^//.* (PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|^ERROR|\.go:[0-9]+:[0-9]+: |TEST_EXIT=" login-log/run-$n.console | sort -u | cut -c1-200 | head -60
