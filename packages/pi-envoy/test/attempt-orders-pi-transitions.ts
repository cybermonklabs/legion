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
