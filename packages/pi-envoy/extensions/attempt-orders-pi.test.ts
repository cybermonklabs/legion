/** Every selected order drives the real extension and stores; the shared table is the oracle. */
import { describe, test } from "bun:test";
import { messageFor } from "@legion/envoy-client/errors";
import {
  cellCover,
  formatSelectedOrder,
  ordersFor,
  runOrder,
  selectionSummary,
} from "@legion/pi-shared/test/attempt-orders";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { PI_ORDER_KINDS, PiOrderDriver } from "../test/attempt-orders-pi-driver";
import { useExtensionHarness } from "../test/extension-harness";

useExtensionHarness();
const directories = temporaryDirectories("pi-attempt-orders-");

describe("Oh My Pi attempt-order cell cover", () => {
  for (const kind of PI_ORDER_KINDS) {
    const generated = ordersFor("pi", kind, "not-applicable");
    const selection = cellCover(generated);
    for (const [index, order] of selection.orders.entries()) {
      test(`pi/${kind}/not-applicable order ${index} of ${selection.orders.length}`, async () => {
        if (index === 0) console.log(selectionSummary(generated, selection));
        try {
          await runOrder(order, await PiOrderDriver.start(kind, directories()));
        } catch (error) {
          throw new Error(`${formatSelectedOrder(selection, index)}\n${messageFor(error)}`, {
            cause: error,
          });
        }
      });
    }
  }
});
