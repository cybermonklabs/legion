import { test } from "bun:test";
import { messageFor } from "@legion/envoy-client/errors";
import {
  formatShardOrder,
  orderDraw,
  orderSeed,
  orderShard,
  shardPlan,
} from "@legion/pi-shared/test/attempt-order-shards";
import { type AttemptKind, ordersFor, runOrder } from "@legion/pi-shared/test/attempt-orders";
import { ATTEMPT_KINDS } from "@legion/pi-shared/test/attempt-table";
import { PiOrderDriver } from "./attempt-orders-pi-driver";
import { useExtensionHarness } from "./extension-harness";

const RANDOM_ORDERS: Readonly<Record<AttemptKind, number>> = { plain: 900, command: 500 };

useExtensionHarness();
const shard = orderShard();
const draw = orderDraw();
const seed = orderSeed();
const plans = ATTEMPT_KINDS.map((kind) => ({
  kind,
  plan: shardPlan(ordersFor("pi", kind, "not-applicable"), shard, draw, {
    seed,
    count: RANDOM_ORDERS[kind],
  }),
}));
if (plans.every(({ plan }) => plan.orders.length === 0)) {
  throw new Error(`pi shard ${shard.index}/${shard.count} holds no orders`);
}

for (const { kind, plan } of plans) {
  console.log(plan.summary);
  for (const held of plan.orders) {
    const name = formatShardOrder(held);
    test(name, async () => {
      try {
        await runOrder(held.order, await PiOrderDriver.start(kind));
      } catch (error) {
        throw new Error(`${name}\n${messageFor(error)}`, { cause: error });
      }
    });
  }
}
