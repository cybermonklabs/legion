/**
 * CI's attempt-orders job runs this file through package.json's test:orders:pi, whose launcher
 * (`./attempt-orders-pi-batches.ts`) runs a shard's orders in batches, each a `bun test` of this
 * file that holds one batch (`orderBatch`); its name keeps it out of normal Bun discovery.
 * Each order of the batch's transition cover and seeded full orders is a test of its own: the
 * extension harness resets the process's state between rows only (`useExtensionHarness`), so one
 * test that ran many orders would hand each order the state the one before it left.
 * Every failure names the model order and the call that rebuilds it.
 */
import { test } from "bun:test";
import { messageFor } from "@legion/envoy-client/errors";
import { runOrder } from "@legion/pi-shared/test/attempt-orders";
import { orderBatch, rowName } from "./attempt-orders-pi-batches";
import { PiOrderDriver } from "./attempt-orders-pi-driver";
import { useExtensionHarness } from "./extension-harness";

useExtensionHarness();
const batch = orderBatch();
console.log(batch.summary);

for (const order of batch.orders) {
  const name = rowName(order);
  test(name, async () => {
    try {
      await runOrder(order.held.order, await PiOrderDriver.start(order.kind));
    } catch (error) {
      throw new Error(`${name}\n${messageFor(error)}`, { cause: error });
    }
  });
}
