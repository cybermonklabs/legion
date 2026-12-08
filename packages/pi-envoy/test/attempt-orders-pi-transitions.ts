/**
 * CI's attempt-orders job runs this file explicitly; its name keeps it out of normal Bun discovery.
 * Each order of the shard's transition cover and seeded full orders is a test of its own: the
 * extension harness resets the process's state between rows only (`useExtensionHarness`), so one
 * test that ran many orders would hand each order the state the one before it left.
 * Every failure names the model order and the call that rebuilds it.
 */
import { afterAll, test } from "bun:test";
import { messageFor } from "@legion/envoy-client/errors";
import {
  orderCover,
  orderSeed,
  orderShard,
  shardPlan,
} from "@legion/pi-shared/test/attempt-order-shards";
import {
  type AttemptKind,
  formatSelectedOrder,
  ordersFor,
  runOrder,
} from "@legion/pi-shared/test/attempt-orders";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { PI_ORDER_KINDS, PiOrderDriver } from "./attempt-orders-pi-driver";
import { useExtensionHarness } from "./extension-harness";

/**
 * Each kind's count of seeded random orders: 8% of its transition cover's orders at cb323824
 * (11 965 and 6 253), rounded down to hundreds. A random order is a full one, on average 1.01 and
 * 1.08 times as long as the kind's cover orders there, so the seeded orders add 7.6% and 8.6% to
 * the cover's steps. Steps are not time: after its rows each kind prints the milliseconds its
 * passed cover orders and seeded orders took, which CI's first run reads against the tenth of the
 * cover's time the seeded orders may add.
 */
const RANDOM_ORDERS: Readonly<Record<AttemptKind, number>> = { plain: 900, command: 500 };

useExtensionHarness();
const shard = orderShard();
const seed = orderSeed();
const cover = orderCover();
const directories = temporaryDirectories("pi-attempt-transitions-");

for (const kind of PI_ORDER_KINDS) {
  const plan = shardPlan(
    ordersFor("pi", kind, "not-applicable"),
    shard,
    { seed, count: RANDOM_ORDERS[kind] },
    cover
  );
  console.log(plan.summary);
  const spent = { cover: { orders: 0, ms: 0 }, seeded: { orders: 0, ms: 0 } };
  for (const held of plan.orders) {
    const name = formatSelectedOrder(held.selection, held.index);
    const tally = held.selection.selection === "random" ? spent.seeded : spent.cover;
    test(name, async () => {
      const started = performance.now();
      try {
        await runOrder(held.order, await PiOrderDriver.start(kind, directories()));
      } catch (error) {
        throw new Error(`${name}\n${messageFor(error)}`, { cause: error });
      }
      tally.orders++;
      tally.ms += performance.now() - started;
    });
  }
  afterAll(() =>
    console.log(
      `Completed ${spent.cover.orders + spent.seeded.orders} of ${plan.orders.length} orders for pi/${kind}/not-applicable: ${spent.cover.orders} transition-cover orders in ${Math.round(spent.cover.ms)} ms, ${spent.seeded.orders} seeded orders in ${Math.round(spent.seeded.ms)} ms`
    )
  );
}
