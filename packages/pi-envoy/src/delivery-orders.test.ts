import { expect, test } from "bun:test";
import { faultsOf, orderPlan, walkOrders } from "@legion/pi-shared/test/delivery-orders";
import { onFakeTimers, rowLogSink, useExtensionHarness } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { piHost, piHostWithFiles } from "../test/order-host";

useExtensionHarness();

const HOSTS = [
  ["with a database", piHost],
  ["with files", piHostWithFiles],
] as const;
const { HOST_ORDER_DOOR: door, HOST_ORDER: single, HOST_ORDER_WIDTH: width } = process.env;
const isWhole = single === undefined && width === undefined;
const walked = HOSTS.filter(([name], at) => (door ? name === door : isWhole || at === 0));

test.each(walked)(
  "no order of events loses, repeats, overtakes, denies or holds up a message on an Oh My Pi %s",
  (_, host) =>
    inRow(async () => {
      const { one, isWide, orders } = orderPlan(host, process.env);
      if (one !== undefined) {
        rowLogSink(({ level, message, context }) => {
          if (level !== "debug") console.log(`  ${level} ${message} ${JSON.stringify(context)}`);
        });
        expect(await onFakeTimers(() => faultsOf(host, one, console.log))).toEqual([]);
        return;
      }
      const walk = await onFakeTimers(() => walkOrders(host, orders));
      if (isWide) console.log(`WALK ${JSON.stringify({ ...walk, faults: walk.faults.entries() })}`);
      expect(walk.unstable).toEqual([]);
      expect(walk.faults.lines()).toEqual([]);
    })()
);
