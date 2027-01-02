#!/bin/bash
# usage: try-claude.sh <most> <shard>
cd /legion/scratch/tmp/impl/onequeue/wt/packages/claude-envoy || exit 1
cp ../../../driver/one-queue-orders-claude.test.ts tests/; rm -f ../../../try2.jsonl
ORDERS_MOST=$1 ORDERS_SHARD=$2 ORDERS_OUT=/legion/scratch/tmp/impl/onequeue/try2.jsonl timeout -s KILL 50 bun test tests/one-queue-orders-claude.test.ts > ../../../try2.log 2>&1
rm tests/one-queue-orders-claude.test.ts; tail -5 ../../../try2.log
