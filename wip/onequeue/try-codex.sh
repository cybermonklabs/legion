#!/bin/bash
cd /legion/scratch/tmp/impl/onequeue/wt/packages/claude-envoy || exit 1
cp ../../../driver/one-queue-orders-codex.test.ts tests/; rm -f ../../../try3.jsonl
sed -i 's/const failure = options.listener?.failure(topics)$/const failure = await options.listener?.failure(topics)/; s/const failure = isLeaving ? undefined : options.listener?.failure()$/const failure = isLeaving ? undefined : await options.listener?.failure()/' tests/codex-record-fixture.ts
ORDERS_MOST=$1 ORDERS_SHARD=$2 ORDERS_OUT=/legion/scratch/tmp/impl/onequeue/try3.jsonl timeout -s KILL 50 bun test tests/one-queue-orders-codex.test.ts > ../../../try3.log 2>&1
rm tests/one-queue-orders-codex.test.ts; git checkout -q tests/codex-record-fixture.ts; tail -12 ../../../try3.log
