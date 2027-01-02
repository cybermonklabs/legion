#!/bin/bash
# runs in the pod: plays the orders on both trees and prints the results, packed
H=$(pwd); B=$RT_SECOND_ROOT; O=$(mktemp -d)
for T in $H $B; do (cd $T && /work/bin/rt-npm-cache bun install --frozen-lockfile > $O/install.log 2>&1 || { tail -20 $O/install.log; exit 1; }) || exit 1; done
cp $DRV/one-queue-orders.test.ts $H/packages/pi-envoy/extensions/; cp $DRV/one-queue-orders.test.ts $B/packages/pi-envoy/extensions/
cp $DRV/one-queue-orders-claude.test.ts $H/packages/claude-envoy/tests/; cp $DRV/one-queue-orders-claude.test.ts $B/packages/claude-envoy/tests/
for T in $H $B; do [ -f $DRV/one-queue-orders-codex.test.ts ] && cp $DRV/one-queue-orders-codex.test.ts $T/packages/claude-envoy/tests/; sed -i 's/const failure = options.listener?.failure(topics)$/const failure = await options.listener?.failure(topics)/; s/const failure = isLeaving ? undefined : options.listener?.failure()$/const failure = isLeaving ? undefined : await options.listener?.failure()/' $T/packages/claude-envoy/tests/codex-record-fixture.ts; done
echo "head $(git -C $H rev-parse HEAD) base $(git -C $B rev-parse HEAD)"
N=${SHARDS:-7}
one() { # host length tree name
  local dir file; case $1 in pi) dir=packages/pi-envoy; file=extensions/one-queue-orders.test.ts;; claude) dir=packages/claude-envoy; file=tests/one-queue-orders-claude.test.ts;; codex) dir=packages/claude-envoy; file=tests/one-queue-orders-codex.test.ts;; esac
  for s in $(seq 0 $((N-1))); do
    (cd $3/$dir && ORDERS_LENGTH=$2 ORDERS_SHARD=$s/$N ORDERS_OUT=$O/$1-$2-$4-$s.jsonl bun test --timeout 3500000 $file > $O/$1-$2-$4-$s.log 2>&1; echo "$1 $2 $4 shard $s exit $?" >> $O/exits) &
  done
}
for what in $ORDERS; do
  host=${what%:*}; len=${what#*:}; date -u +%T
  one $host $len $H head; one $host $len $B base; wait
  for t in head base; do cat $O/$host-$len-$t-*.jsonl > $O/$host-$len-$t.all; echo "$host $len $t: $(wc -l < $O/$host-$len-$t.all) plays, $(grep -c '"failed"' $O/$host-$len-$t.all) not played"; done
done
grep -v "exit 0" $O/exits && for f in $O/*.log; do grep -q "(fail)\|error:" $f && { echo "== $f"; tail -15 $f; }; done | head -150
for f in $O/*.all; do echo "RESULTS-BEGIN $(basename $f .all)"; gzip -9 -c $f | base64 -w 4000; echo "RESULTS-END"; done
