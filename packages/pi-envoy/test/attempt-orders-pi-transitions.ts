/**
 * Bazel's Oh My Pi order targets (BUILD.bazel's bun_test_orders_pi_<i>) run this file through
 * package.json's test:orders:pi, whose launcher (`./attempt-orders-pi-batches.ts`) runs a shard's
 * orders in batches, each a `bun test` of this file that holds one batch: the orders the launcher
 * wrote to the batch's file (`orderBatch`), so this process builds no graph, cover or plan. Its
 * name keeps it out of normal Bun discovery.
 * Each order of the batch's transition-cover eighth and seeded full orders is a test of its own:
 * the extension harness resets the process's state between rows only (`useExtensionHarness`), so
 * one test that ran many orders would hand each order the state the one before it left.
 * Every failure names the model order and the call that rebuilds it.
 */
import { test } from "bun:test";
import { messageFor } from "@legion/envoy-client/errors";
import { runOrder } from "@legion/pi-shared/test/attempt-orders";
import { orderBatch } from "./attempt-orders-pi-batches";
import { PiOrderDriver } from "./attempt-orders-pi-driver";
import { useExtensionHarness } from "./extension-harness";

useExtensionHarness();
const batch = orderBatch();
console.log(batch.summary);

for (const { kind, name, order } of batch.orders) {
  test(name, async () => {
    try {
      await runOrder(order, await PiOrderDriver.start(kind));
    } catch (error) {
      throw new Error(`${name}\n${messageFor(error)}`, { cause: error });
    }
  });
}
