#!/usr/bin/env bash
set -uo pipefail
B=11c3cdb4d476a876b9b65644048d9f18ec6b9031
mkdir -p /work/out /work/base
git fetch -q --depth 1 origin $B && git archive $B packages/envoy | tar -x -C /work/base || { echo "BASE_FETCH_FAILED"; exit 4; }
echo "head $(git rev-parse HEAD) base $B"
warm() { (cd "$1/packages/envoy" && GOWORK=off go test -count=1 -run '^$' ./cmd/dispatch-seed) >/work/out/warm-$2.log 2>&1; echo "warm $2 rc=$?"; }
t() { local side=$1 dir=$2 n=$3 s e; s=$(date +%s.%N); (cd "$dir/packages/envoy" && GOWORK=off go test -count=1 -v -timeout 10m -run '^TestSeedAtASmallScale$' ./cmd/dispatch-seed) >/work/out/seed-$side-$n.log 2>&1; rc=$?; e=$(date +%s.%N); echo "RC $side $n=$rc wall=$(echo "$e - $s" | bc)"; grep -E 'seed [0-9] of 2 at scale|--- (PASS|FAIL): TestSeedAtASmallScale(/the_first_decisions[^ ]*)? \(|^ok|^FAIL' /work/out/seed-$side-$n.log | cut -c1-200; }
warm /work/base base; warm . head
for n in 1 2 3; do t base /work/base $n; t head . $n; done
exit 0
