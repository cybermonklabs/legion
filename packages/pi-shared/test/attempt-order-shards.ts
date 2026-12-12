/**
 * One shard of a variant's attempt orders, for each host's transition-cover test: one eighth of
 * the variant's transition cover and the seeded random orders of two seeds, the fixed seed and a
 * second one. Each Bazel order target of a host runs one shard. The eighth and the second seed
 * come from the SHA-256 digest of the host's order targets' own Bazel inputs, which a file beside
 * the test holds (ATTEMPT_ORDERS_DIGEST_FILE): a change to any input the digest holds (the
 * targets' srcs and data and the Bun macro's pins, install inputs and runner) gives another digest,
 * and so most likely another eighth and another second seed, while a test result stays a pure
 * function of its inputs, so Bazel's cache holds.
 *
 * The partition is fixed and part of the test. Eighth `e` holds each cover order whose index in
 * the cover leaves `e` when divided by 8 (`all` holds the whole cover), and shard `index` of
 * `count` holds each order of that eighth whose position in the eighth leaves `index` when
 * divided by `count`, and each seeded order whose index in its seed's orders leaves `index`. So
 * the `count` shards of one eighth hold each order of the eighth and of both seeds exactly once,
 * and the eight eighths together hold the whole cover.
 */
import { randomInt } from "node:crypto";
import { readFileSync } from "node:fs";
import {
  type AttemptHost,
  type AttemptOrder,
  formatSelectedOrder,
  type GeneratedOrders,
  type OrderSelection,
  type RandomOrderOptions,
  randomOrders,
  selectionSummary,
  transitionCover,
} from "./attempt-orders";

/** `<index>/<count>`: the shard of the orders a run holds. */
export const SHARD_VARIABLE = "ATTEMPT_ORDERS_SHARD";
/** The fixed seed, the unsigned 32-bit seed of the first seeded orders; a run without one draws
 *  one and prints it. */
export const SEED_VARIABLE = "ATTEMPT_ORDERS_SEED";
/** The file that holds the 64-hex SHA-256 digest of the host's order targets' Bazel inputs, which
 *  gives the eighth and the second seed: a path relative to the package directory the test runs
 *  in. */
export const DIGEST_FILE_VARIABLE = "ATTEMPT_ORDERS_DIGEST_FILE";
/** `0` to `7`, the eighth of the transition cover a run holds, or `all`, the whole cover: it
 *  overrides the digest's eighth. */
export const EIGHTH_VARIABLE = "ATTEMPT_ORDERS_EIGHTH";
/** The unsigned 32-bit second seed of the seeded orders: it overrides the digest's. */
export const SECOND_SEED_VARIABLE = "ATTEMPT_ORDERS_SECOND_SEED";
const USAGE = `${SHARD_VARIABLE}=<index>/<count>, with 0 <= index < count, names the shard a run holds and ${SEED_VARIABLE}=<seed> the fixed seed; ${EIGHTH_VARIABLE}=<0 to 7, or all> and ${SECOND_SEED_VARIABLE}=<seed> name the eighth of the transition cover and the second seed, each of which otherwise comes from the digest in the file ${DIGEST_FILE_VARIABLE} names (Bazel's order targets set it); a run prints the line that runs its orders again`;

/** The package directory each host's `test:orders:<host>` script runs in. */
const HOST_PACKAGE: Readonly<Record<AttemptHost, string>> = {
  claude: "packages/claude-envoy",
  codex: "packages/claude-envoy",
  pi: "packages/pi-envoy",
};

export interface OrderShard {
  readonly index: number;
  readonly count: number;
}
type Environment = Readonly<Record<string, string | undefined>>;

/** `0` to `7`, one eighth of the transition cover, or `all`, the whole cover. */
export type OrderEighth = number | "all";

/** The eighth of the transition cover a run holds and its second seed, and where each came from. */
export interface OrderDraw {
  readonly eighth: OrderEighth;
  readonly secondSeed: number;
  /** `digest <its first 12 hex digits>`, or the variable that overrode the digest's eighth. */
  readonly eighthFrom: string;
  /** `digest <its first 12 hex digits>`, or the variable that overrode the digest's second seed. */
  readonly secondSeedFrom: string;
}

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

/** `variable`'s `value` as an unsigned 32-bit integer, or a refusal naming it. */
function unsigned32(variable: string, value: string): number {
  const number = /^(0|[1-9][0-9]*)$/.test(value) ? Number(value) : Number.NaN;
  if (!(number < 2 ** 32))
    throw new Error(
      `${variable} is ${JSON.stringify(value)}, not an unsigned 32-bit integer: ${USAGE}`
    );
  return number;
}

/** The fixed seed `ATTEMPT_ORDERS_SEED` names, or a fresh one when it is unset. */
export function orderSeed(environment: Environment = process.env): number {
  const value = environment[SEED_VARIABLE];
  return value === undefined ? randomInt(2 ** 32) : unsigned32(SEED_VARIABLE, value);
}

/** The eighth `ATTEMPT_ORDERS_EIGHTH`'s `value` names, or a refusal. */
function eighthOf(value: string): OrderEighth {
  if (value === "all") return "all";
  if (/^[0-7]$/.test(value)) return Number(value);
  throw new Error(
    `${EIGHTH_VARIABLE} is ${JSON.stringify(value)}, neither 0 to 7 nor all: ${USAGE}`
  );
}

/** A digest file's text: the 64 lower-case hex digits of a SHA-256 digest, then at most a line
 *  break, as `sha256sum | cut` writes them. */
const DIGEST = /^([0-9a-f]{64})\n?$/;

/** The digest the file at `path` holds, or a refusal that says the run needs it for `what`
 *  because `unset` is so. */
function readDigest(path: string | undefined, unset: string, what: string): string {
  const needs = `${unset}, so this run takes ${what} from the digest of its Bazel inputs`;
  if (path === undefined)
    throw new Error(`${needs}, and ${DIGEST_FILE_VARIABLE} is unset: ${USAGE}`);
  let text: string;
  try {
    text = readFileSync(path, "utf8");
  } catch (error) {
    throw new Error(
      `${needs}, and ${DIGEST_FILE_VARIABLE} names ${JSON.stringify(path)}, which cannot be read (${error instanceof Error ? error.message : String(error)}): ${USAGE}`,
      { cause: error }
    );
  }
  const digest = DIGEST.exec(text)?.[1];
  if (digest === undefined)
    throw new Error(
      `${needs}, and ${DIGEST_FILE_VARIABLE} names ${JSON.stringify(path)}, which holds ${JSON.stringify(text.slice(0, 80))}, no 64-hex SHA-256 digest: ${USAGE}`
    );
  return digest;
}

/**
 * The eighth of the transition cover a run holds and its second seed. Each comes from its own
 * variable, ATTEMPT_ORDERS_EIGHTH or ATTEMPT_ORDERS_SECOND_SEED, where it is set, and otherwise
 * from the digest in the file ATTEMPT_ORDERS_DIGEST_FILE names: the eighth is the digest's first
 * 8 hex digits as an integer modulo 8, and the second seed its next 8 hex digits as an unsigned
 * 32-bit integer. A run that needs the digest and cannot read one is refused, as a run without a
 * shard is, and so is a malformed value of any of the three: it is never run whole or skipped,
 * since it could not say which orders it held.
 */
export function orderDraw(environment: Environment = process.env): OrderDraw {
  const eighthValue = environment[EIGHTH_VARIABLE];
  const secondSeedValue = environment[SECOND_SEED_VARIABLE];
  const path = environment[DIGEST_FILE_VARIABLE];
  const eighth = eighthValue === undefined ? undefined : eighthOf(eighthValue);
  const secondSeed =
    secondSeedValue === undefined ? undefined : unsigned32(SECOND_SEED_VARIABLE, secondSeedValue);
  if (path === "")
    throw new Error(`${DIGEST_FILE_VARIABLE} is set to "", which names no file: ${USAGE}`);
  if (eighth !== undefined && secondSeed !== undefined)
    return {
      eighth,
      secondSeed,
      eighthFrom: EIGHTH_VARIABLE,
      secondSeedFrom: SECOND_SEED_VARIABLE,
    };
  const digest =
    eighth === undefined && secondSeed === undefined
      ? readDigest(
          path,
          `${EIGHTH_VARIABLE} and ${SECOND_SEED_VARIABLE} are unset`,
          "its eighth of the transition cover and its second seed"
        )
      : eighth === undefined
        ? readDigest(path, `${EIGHTH_VARIABLE} is unset`, "its eighth of the transition cover")
        : readDigest(path, `${SECOND_SEED_VARIABLE} is unset`, "its second seed");
  const fromDigest = `digest ${digest.slice(0, 12)}`;
  return {
    eighth: eighth ?? Number.parseInt(digest.slice(0, 8), 16) % 8,
    secondSeed: secondSeed ?? Number.parseInt(digest.slice(8, 16), 16),
    eighthFrom: eighth === undefined ? fromDigest : EIGHTH_VARIABLE,
    secondSeedFrom: secondSeed === undefined ? fromDigest : SECOND_SEED_VARIABLE,
  };
}

/** The command that runs `shard`'s orders of `seed` and `draw` again, from `host`'s package
 *  directory (`rerunAgain`). */
export function rerunLine(
  host: AttemptHost,
  shard: OrderShard,
  seed: number,
  draw: OrderDraw
): string {
  return `${SHARD_VARIABLE}=${shard.index}/${shard.count} ${SEED_VARIABLE}=${seed} ${EIGHTH_VARIABLE}=${draw.eighth} ${SECOND_SEED_VARIABLE}=${draw.secondSeed} bun run test:orders:${host}`;
}

/** Where and how `shard`'s orders of `seed` and `draw` run again: `host`'s package directory,
 *  from the repository's root, and `rerunLine`'s command, as a summary and a failure print it. */
export function rerunAgain(
  host: AttemptHost,
  shard: OrderShard,
  seed: number,
  draw: OrderDraw
): string {
  return `in ${HOST_PACKAGE[host]}, ${rerunLine(host, shard, seed, draw)} runs them again`;
}

/** One order a shard holds, with its selection and its index in the whole selection, and for a
 *  cover order the eighth of the cover that holds it, all of which a failure names. */
export interface ShardOrder {
  readonly selection: OrderSelection;
  readonly index: number;
  readonly order: AttemptOrder;
  readonly eighth?: OrderEighth;
}
export interface ShardPlan {
  /** The shard's orders of the cover's eighth, then of the fixed seed, then of the second seed. */
  readonly orders: readonly ShardOrder[];
  /** Each whole selection's summary, the eighth and both seeds with where each came from, then
   *  what the shard holds of each selection and the line that runs it again. */
  readonly summary: string;
}

/** A shard's order as a failure and a row name it: its selection and its index in the whole
 *  selection, with the call that replays it (`formatSelectedOrder`), after the eighth of the
 *  cover that holds a cover order. */
export function formatShardOrder(held: ShardOrder): string {
  const named = formatSelectedOrder(held.selection, held.index);
  return held.eighth === undefined ? named : `eighth ${held.eighth}: ${named}`;
}

/** The name a summary gives the eighth `eighth` of the transition cover. */
export function eighthName(eighth: OrderEighth): string {
  return eighth === "all"
    ? "the whole transition cover"
    : `eighth ${eighth} of the transition cover`;
}

/** The orders `shard` holds of `draw`'s eighth of the variant's transition cover, and of the
 *  seeded orders of `random`'s seed, the fixed seed, and of `draw`'s second seed, `random.count`
 *  of each; one selection when the two seeds are equal. */
export function shardPlan(
  generated: GeneratedOrders,
  shard: OrderShard,
  draw: OrderDraw,
  random: RandomOrderOptions
): ShardPlan {
  const cover = transitionCover(generated);
  const seeds = draw.secondSeed === random.seed ? [random.seed] : [random.seed, draw.secondSeed];
  const seeded = seeds.map((seed) => randomOrders(generated, { seed, count: random.count }));
  const orders: ShardOrder[] = [];
  // `inEighth` counts the eighth's orders as the loop meets them, so it is each one's position
  // in the eighth, which the shard's partition reads.
  let inEighth = 0;
  for (const [index, order] of cover.orders.entries()) {
    if (draw.eighth !== "all" && index % 8 !== draw.eighth) continue;
    if (inEighth++ % shard.count === shard.index)
      orders.push({ selection: cover, index, order, eighth: draw.eighth });
  }
  const held = [
    `${orders.length} of the ${inEighth} orders of ${eighthName(draw.eighth)} (${cover.orders.length} orders)`,
  ];
  for (const selection of seeded) {
    const before = orders.length;
    for (const [index, order] of selection.orders.entries())
      if (index % shard.count === shard.index) orders.push({ selection, index, order });
    held.push(
      `${orders.length - before} of ${selection.orders.length} random seed ${selection.seed} orders`
    );
  }
  const { host, kind, mode } = generated;
  const variant = `${host}/${kind}/${mode}`;
  const second =
    seeds.length === 1
      ? `seed ${random.seed}, which is also the second seed (from ${draw.secondSeedFrom})`
      : `seeds ${random.seed} and ${draw.secondSeed} (the second from ${draw.secondSeedFrom})`;
  return {
    orders,
    summary: [
      ...[cover, ...seeded].map((selection) => selectionSummary(generated, selection)),
      `${variant} runs ${eighthName(draw.eighth)} (from ${draw.eighthFrom}) and the orders of ${second}`,
      `${variant} shard ${shard.index}/${shard.count} holds ${held.join(", ")}; ${rerunAgain(host, shard, random.seed, draw)}`,
    ].join("\n"),
  };
}
