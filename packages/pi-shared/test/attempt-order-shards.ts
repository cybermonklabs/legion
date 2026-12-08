/**
 * One shard of a variant's transition cover and of its seeded random orders, for each host's
 * transition-cover test, which CI's attempt-orders job runs one shard to a leg. The partition is
 * fixed and part of the test: shard `index` of `count` holds each selected order whose index in
 * its selection leaves `index` when divided by `count`. So a shard always holds the same cover
 * orders, and the same orders of one seed, and the `count` shards together hold every order of
 * both selections exactly once.
 */
import { randomInt } from "node:crypto";
import {
  type AttemptOrder,
  type GeneratedOrders,
  type OrderSelection,
  type RandomOrderOptions,
  randomOrders,
  selectionSummary,
  transitionCover,
} from "./attempt-orders";

/** `<index>/<count>`: the shard of the orders a run holds. */
export const SHARD_VARIABLE = "ATTEMPT_ORDERS_SHARD";
/** The unsigned 32-bit seed of the random orders; a run without one draws one and prints it. */
export const SEED_VARIABLE = "ATTEMPT_ORDERS_SEED";
/** `random` runs the seeded orders alone, as the daily run does under a new seed; unset runs both. */
export const SELECTION_VARIABLE = "ATTEMPT_ORDERS_SELECTION";
const USAGE = `${SHARD_VARIABLE}=<index>/<count>, with 0 <= index < count, names the shard of the transition cover and of the seeded orders a run holds, and ${SEED_VARIABLE}=<seed> runs the orders of a seed a run printed again`;

export interface OrderShard {
  readonly index: number;
  readonly count: number;
}
type Environment = Readonly<Record<string, string | undefined>>;

/** The shard `ATTEMPT_ORDERS_SHARD` names. A run without one is refused: it is never run whole
 *  or skipped, since it could not say which orders it held. */
export function orderShard(environment: Environment = process.env): OrderShard {
  const value = environment[SHARD_VARIABLE];
  const match = /^(0|[1-9][0-9]*)\/([1-9][0-9]*)$/.exec(value ?? "");
  const index = Number(match?.[1]);
  const count = Number(match?.[2]);
  if (
    match === null ||
    !Number.isSafeInteger(index) ||
    !Number.isSafeInteger(count) ||
    index >= count
  )
    throw new Error(
      `${SHARD_VARIABLE} is ${value === undefined ? "unset" : JSON.stringify(value)}, so this run holds no shard of the attempt orders: ${USAGE}`
    );
  return { index, count };
}

/** The seed `ATTEMPT_ORDERS_SEED` names, or a fresh one when it is unset. */
export function orderSeed(environment: Environment = process.env): number {
  const value = environment[SEED_VARIABLE];
  if (value === undefined) return randomInt(2 ** 32);
  const seed = /^(0|[1-9][0-9]*)$/.test(value) ? Number(value) : Number.NaN;
  if (!(seed < 2 ** 32))
    throw new Error(
      `${SEED_VARIABLE} is ${JSON.stringify(value)}, not an unsigned 32-bit integer: ${USAGE}`
    );
  return seed;
}

/** Whether a run holds the transition cover: every run but one `ATTEMPT_ORDERS_SELECTION=random` names. */
export function orderCover(environment: Environment = process.env): boolean {
  const value = environment[SELECTION_VARIABLE];
  if (value === undefined) return true;
  if (value === "random") return false;
  throw new Error(
    `${SELECTION_VARIABLE} is ${JSON.stringify(value)}: unset runs the cover and the seeded orders, random the seeded orders alone`
  );
}

/** One order a shard holds, with its selection and its index there, which a failure names. */
export interface ShardOrder {
  readonly selection: OrderSelection;
  readonly index: number;
  readonly order: AttemptOrder;
}
export interface ShardPlan {
  /** The shard's orders of the variant's transition cover, then of its random orders. */
  readonly orders: readonly ShardOrder[];
  /** Each whole selection's summary, then what the shard holds of each and how to run it again. */
  readonly summary: string;
}

/** The orders `shard` holds of the variant's transition cover, unless `cover` is false, and of
 *  `random`'s seeded orders. */
export function shardPlan(
  generated: GeneratedOrders,
  shard: OrderShard,
  random: RandomOrderOptions,
  cover = true
): ShardPlan {
  const seeded = randomOrders(generated, random);
  const selections: OrderSelection[] = cover ? [transitionCover(generated), seeded] : [seeded];
  const orders: ShardOrder[] = [];
  const held = selections.map((selection) => {
    const before = orders.length;
    for (const [index, order] of selection.orders.entries())
      if (index % shard.count === shard.index) orders.push({ selection, index, order });
    const name =
      selection.selection === "random" ? `random seed ${selection.seed}` : selection.selection;
    return `${orders.length - before} of ${selection.orders.length} ${name} orders`;
  });
  const { host, kind, mode } = generated;
  const again = `${SHARD_VARIABLE}=${shard.index}/${shard.count} ${SEED_VARIABLE}=${random.seed}`;
  return {
    orders,
    summary: [
      ...selections.map((selection) => selectionSummary(generated, selection)),
      `${host}/${kind}/${mode} shard ${shard.index}/${shard.count} holds ${held.join(" and ")}; ${again} runs them again`,
    ].join("\n"),
  };
}
