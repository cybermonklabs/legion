import { afterAll, beforeAll, test } from "bun:test";
import { messageFor } from "@legion/envoy-client/errors";
import {
  formatShardOrder,
  orderDraw,
  orderSeed,
  orderShard,
  shardPlan,
  shardVariants,
} from "@legion/pi-shared/test/attempt-order-shards";
import { type AttemptKind, ordersFor, runOrder } from "@legion/pi-shared/test/attempt-orders";
import { ATTEMPT_KINDS } from "@legion/pi-shared/test/attempt-table";
import { captureEnvironment, type EnvironmentRestore } from "@legion/test-fixtures/environment";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  orderPhases,
  orderTime,
  PiOrderDriver,
  recordOrderPhase,
} from "./attempt-orders-pi-driver";
import { useExtensionHarness } from "./extension-harness";

const RANDOM_ORDERS: Readonly<Record<AttemptKind, number>> = { plain: 900, command: 500 };

let restoreTmpdir: EnvironmentRestore | undefined;
afterAll(() => {
  restoreTmpdir?.();
  restoreTmpdir = undefined;
  console.log(`pi phases ${orderPhases()}`);
});
const memoryTmpdir = temporaryDirectory("pi-attempt-orders-", {
  root: process.env.PROBE_PI_TMP_ROOT ?? memoryRoot(),
  real: true,
});
beforeAll(() => {
  restoreTmpdir ??= captureEnvironment(["TMPDIR"]);
  process.env.TMPDIR = memoryTmpdir;
  console.log(`pi fixture TMPDIR=${memoryTmpdir}`);
});
useExtensionHarness();
const shard = orderShard();
const draw = orderDraw();
const seed = orderSeed();
const variants = shardVariants(
  ATTEMPT_KINDS.map((kind) => ({ kind, mode: "not-applicable" as const })),
  shard
);
const plans = variants.map(({ kind, mode }) => ({
  kind,
  plan: shardPlan(ordersFor("pi", kind, mode), shard, draw, {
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
      const start = orderTime();
      try {
        const driver = await PiOrderDriver.start(kind);
        const run = orderTime();
        await runOrder(held.order, driver);
        recordOrderPhase("run-order", run);
      } catch (error) {
        throw new Error(`${name}\n${messageFor(error)}`, { cause: error });
      } finally {
        recordOrderPhase("order", start);
        if (orderTime() - start > 500)
          console.log(`pi slow case ${orderTime() - start} ms: ${name}`);
      }
    });
  }
}
