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

export const SHARD_VARIABLE = "ATTEMPT_ORDERS_SHARD";
export const SEED_VARIABLE = "ATTEMPT_ORDERS_SEED";
export const DIGEST_FILE_VARIABLE = "ATTEMPT_ORDERS_DIGEST_FILE";
export const EIGHTH_VARIABLE = "ATTEMPT_ORDERS_EIGHTH";
export const SECOND_SEED_VARIABLE = "ATTEMPT_ORDERS_SECOND_SEED";
export const VARIANT_VARIABLE = "ATTEMPT_ORDERS_VARIANT";
const USAGE = `${SHARD_VARIABLE}=<index>/<count>, with 0 <= index < count, names the shard a run holds, of every variant or, with ${VARIANT_VARIABLE}=<kind>/<mode>, of that variant alone, and ${SEED_VARIABLE}=<seed> the fixed seed; ${EIGHTH_VARIABLE}=<0 to 7, or all> and ${SECOND_SEED_VARIABLE}=<seed> name the eighth of the transition cover and the second seed, each of which otherwise comes from the digest in the file ${DIGEST_FILE_VARIABLE} names (Bazel's order targets set it); a run prints the line that runs its orders again`;

const HOST_PACKAGE: Readonly<Record<AttemptHost, string>> = {
  claude: "packages/claude-envoy",
  codex: "packages/claude-envoy",
  pi: "packages/pi-envoy",
};

export interface OrderShard {
  readonly index: number;
  readonly count: number;
  readonly variant?: string;
}
type Environment = Readonly<Record<string, string | undefined>>;

export type OrderEighth = number | "all";

export interface OrderDraw {
  readonly eighth: OrderEighth;
  readonly secondSeed: number;
  readonly eighthFrom: string;
  readonly secondSeedFrom: string;
}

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
  const variant = environment[VARIANT_VARIABLE];
  if (variant === "")
    throw new Error(`${VARIANT_VARIABLE} is set to "", which names no variant: ${USAGE}`);
  return variant === undefined ? { index, count } : { index, count, variant };
}

export function shardVariants<Variant extends { readonly kind: string; readonly mode: string }>(
  variants: readonly Variant[],
  shard: OrderShard
): readonly Variant[] {
  if (shard.variant === undefined) return variants;
  const named = variants.filter(({ kind, mode }) => `${kind}/${mode}` === shard.variant);
  if (named.length === 0)
    throw new Error(
      `${VARIANT_VARIABLE} is ${JSON.stringify(shard.variant)}, which names none of ${variants.map(({ kind, mode }) => `${kind}/${mode}`).join(", ")}: ${USAGE}`
    );
  return named;
}

function unsigned32(variable: string, value: string): number {
  const number = /^(0|[1-9][0-9]*)$/.test(value) ? Number(value) : Number.NaN;
  if (!(number < 2 ** 32))
    throw new Error(
      `${variable} is ${JSON.stringify(value)}, not an unsigned 32-bit integer: ${USAGE}`
    );
  return number;
}

export function orderSeed(environment: Environment = process.env): number {
  const value = environment[SEED_VARIABLE];
  return value === undefined ? randomInt(2 ** 32) : unsigned32(SEED_VARIABLE, value);
}

function eighthOf(value: string): OrderEighth {
  if (value === "all") return "all";
  if (/^[0-7]$/.test(value)) return Number(value);
  throw new Error(
    `${EIGHTH_VARIABLE} is ${JSON.stringify(value)}, neither 0 to 7 nor all: ${USAGE}`
  );
}

const DIGEST = /^([0-9a-f]{64})\n?$/;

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

export function rerunLine(
  host: AttemptHost,
  shard: OrderShard,
  seed: number,
  draw: OrderDraw
): string {
  const variant = shard.variant === undefined ? "" : `${VARIANT_VARIABLE}=${shard.variant} `;
  return `${variant}${SHARD_VARIABLE}=${shard.index}/${shard.count} ${SEED_VARIABLE}=${seed} ${EIGHTH_VARIABLE}=${draw.eighth} ${SECOND_SEED_VARIABLE}=${draw.secondSeed} bun run test:orders:${host}`;
}

export function rerunAgain(
  host: AttemptHost,
  shard: OrderShard,
  seed: number,
  draw: OrderDraw
): string {
  return `in ${HOST_PACKAGE[host]}, ${rerunLine(host, shard, seed, draw)} runs them again`;
}

export interface ShardOrder {
  readonly selection: OrderSelection;
  readonly index: number;
  readonly order: AttemptOrder;
  readonly eighth?: OrderEighth;
}
export interface ShardPlan {
  readonly orders: readonly ShardOrder[];
  readonly summary: string;
}

export function formatShardOrder(held: ShardOrder): string {
  const named = formatSelectedOrder(held.selection, held.index);
  return held.eighth === undefined ? named : `eighth ${held.eighth}: ${named}`;
}

export function eighthName(eighth: OrderEighth): string {
  return eighth === "all"
    ? "the whole transition cover"
    : `eighth ${eighth} of the transition cover`;
}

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
