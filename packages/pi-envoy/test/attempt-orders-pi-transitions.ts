/**
 * CI's attempt-orders job runs this file explicitly; its name keeps it out of normal Bun discovery.
 * Each order of the shard's transition cover and seeded full orders is a test of its own: the
 * extension harness resets the process's state between rows only (`useExtensionHarness`), so one
 * test that ran many orders would hand each order the state the one before it left.
 * Every failure names the model order and the call that rebuilds it.
 */
import { test } from "bun:test";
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
 * Each kind's count of seeded random orders: 8% of its transition cover's orders at the model of
 * b122697d (25 752 and 13 634), rounded down to thousands. A random order is a full one, on
 * average 1.00 and 1.09 times as long as the kind's cover orders there, so the seeded orders add
 * about 7.8% to the cover's steps, under the tenth of its time they may add.
 */
const RANDOM_ORDERS: Readonly<Record<AttemptKind, number>> = { plain: 2000, command: 1000 };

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
  for (const held of plan.orders) {
    const name = formatSelectedOrder(held.selection, held.index);
    test(name, async () => {
      try {
        await runOrder(held.order, await PiOrderDriver.start(kind, directories()));
      } catch (error) {
        throw new Error(`${name}\n${messageFor(error)}`, { cause: error });
      }
    });
  }
}
