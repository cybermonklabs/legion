#!/usr/bin/env bash
# usage: launch20.sh   starts each run only after the Job of the one before it is placed
D=/legion/scratch/tmp/fd-tester7; cd $D; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
p=//packages/envoy/cmd/dispatch:zz_tester_
K=$(cat w/k16) N=$(cat w/k16n) Q=$(cat w/k16q)
for c in "$K" "$N" "$Q"; do [ ${#c} = 40 ] || { echo "a commit is missing"; exit 1; }; done
placed() { local n=$1 pid=$2; while kill -0 $pid 2>/dev/null && ! grep -qa 'placed the Job' $n.out 2>/dev/null; do sleep 5; done
  echo "$(date -u +%H:%M:%SZ) $n $(grep -a 'legion-remote-test: job ' $n.out | tail -1 | cut -c1-200)"; }
late() { [ "$(date -u +%H%M)" -ge 0830 ] && { echo "$1 not started: it is past 08:30Z"; return 0; }; return 1; }
late a20 || { bash t/gated.sh $K a20 legion-envoy-v102.6.0 ${p}{conversation,locks,killed,read_token,fresh,keyfill,runningfill}_test & placed a20 $!; }
late b20 || { bash t/gated.sh $K b20 legion-envoy-v106.0.1 ${p}{conversation,locks,killed,keyfill,runningfill}_test & placed b20 $!; }
late e20 || { (cd /legion/workspaces/cybermonklabs/legion/infra-10507 && unset GIT_DIR GIT_INDEX_FILE && "$LEGION_REMOTE_TEST" --ref $K --out $D/e20.log --sh "$(cat $D/w/window16.sh)" > $D/e20.out 2>&1; echo "e20 exit $?" | tee -a $D/e20.out) & placed e20 $!; }
late l20 || { bash t/gated.sh $K l20 legion-envoy-v102.6.0 ${p}threewaits_test & placed l20 $!; }
late n20 || { bash t/gated.sh $N n20 legion-envoy-v102.6.0 ${p}{locks,killed}_test & placed n20 $!; }
late u20 || { bash t/gated.sh $Q u20 legion-envoy-v102.6.0 ${p}locks_test & placed u20 $!; }
wait
