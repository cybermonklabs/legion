#!/usr/bin/env bash
# usage: launch21.sh   the repeat runs with the repaired tests, each started once the Job of the one before it is placed
D=/legion/scratch/tmp/fd-tester7; cd $D; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
p=//packages/envoy/cmd/dispatch:zz_tester_
K=$(cat w/k17); [ ${#K} = 40 ] || { echo "the plain commit is missing"; exit 1; }
placed() { local n=$1 pid=$2; while kill -0 $pid 2>/dev/null && ! grep -qa 'placed the Job' $n.out 2>/dev/null; do sleep 5; done
  echo "$(date -u +%H:%M:%SZ) $n $(grep -a 'legion-remote-test: job ' $n.out | tail -1 | cut -c21-200)"; }
bash t/gated.sh $K a21 legion-envoy-v102.6.0 ${p}{conversation,locks,killed,fresh,keyfill}_test & placed a21 $!
bash t/gated.sh $K b21 legion-envoy-v106.0.1 ${p}{conversation,locks,killed,keyfill,runningfill}_test & placed b21 $!
bash t/gated.sh $K l21 legion-envoy-v102.6.0 ${p}threewaits_test & placed l21 $!
while [ "$(wc -c < w/k17n)" != 41 ] || pgrep -f t/push.sh >/dev/null; do sleep 3; done; N=$(cat w/k17n)
bash t/gated.sh $N n21 legion-envoy-v102.6.0 ${p}{locks,killed}_test & placed n21 $!
wait
