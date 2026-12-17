import { describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  DIGEST_FILE_VARIABLE,
  EIGHTH_VARIABLE,
  formatShardOrder,
  type OrderDraw,
  type OrderEighth,
  orderDraw,
  orderSeed,
  orderShard,
  rerunLine,
  SECOND_SEED_VARIABLE,
  SEED_VARIABLE,
  SHARD_VARIABLE,
  type ShardOrder,
  shardPlan,
} from "./attempt-order-shards";
import { ordersFor, transitionCover } from "./attempt-orders";

const generated = ordersFor("codex", "command");
const cover = transitionCover(generated);
const SEED = 2471;
const SECOND_SEED = 7;
const COUNT = 20;
const EIGHTHS = [0, 1, 2, 3, 4, 5, 6, 7] as const;

function draw(eighth: OrderEighth, secondSeed = SECOND_SEED): OrderDraw {
  return {
    eighth,
    secondSeed,
    eighthFrom: EIGHTH_VARIABLE,
    secondSeedFrom: SECOND_SEED_VARIABLE,
  };
}

/** Each held order as its selection and its index there, after checking it is that order. */
function keys(orders: readonly ShardOrder[]): string[] {
  return orders.map((held) => {
    expect<ShardOrder["order"] | undefined>(held.order).toBe(held.selection.orders[held.index]);
    return held.selection.selection === "random"
      ? `seed ${held.selection.seed} ${held.index}`
      : `${held.selection.selection} ${held.index} eighth ${held.eighth}`;
  });
}

/** The keys of every order of `eighth` and of each of `seeds`, each once. */
function expected(eighth: OrderEighth, seeds: readonly number[]): string[] {
  return [
    ...[...cover.orders.keys()]
      .filter((index) => eighth === "all" || index % 8 === eighth)
      .map((index) => `transition-cover ${index} eighth ${eighth}`),
    ...seeds.flatMap((seed) =>
      Array.from({ length: COUNT }, (_, index) => `seed ${seed} ${index}`)
    ),
  ];
}

/** Every order the `count` shards of `eighth` hold together. */
function shardsTogether(eighth: OrderEighth, count: number, secondSeed = SECOND_SEED): string[] {
  return Array.from({ length: count }, (_, index) =>
    keys(
      shardPlan(generated, { index, count }, draw(eighth, secondSeed), { seed: SEED, count: COUNT })
        .orders
    )
  ).flat();
}

describe("shardPlan", () => {
  test("the shards of each eighth hold each order of the eighth and of both seeds exactly once", () => {
    for (const eighth of EIGHTHS)
      for (const count of [1, 3])
        expect(shardsTogether(eighth, count).sort()).toEqual(
          expected(eighth, [SEED, SECOND_SEED]).sort()
        );
  });

  test("the eight eighths together hold each cover order exactly once", () => {
    const held = EIGHTHS.flatMap(
      (eighth) =>
        shardPlan(generated, { index: 0, count: 1 }, draw(eighth), { seed: SEED, count: 0 }).orders
    ).map((order) => order.index);
    expect(held.sort((a, b) => a - b)).toEqual([...cover.orders.keys()]);
  });

  test("all holds the whole cover, and equal seeds are one selection", () => {
    expect(shardsTogether("all", 3, SEED).sort()).toEqual(expected("all", [SEED]).sort());
  });

  test("a cover order's failure names its eighth and its index in the whole cover", () => {
    const [first] = shardPlan(generated, { index: 1, count: 3 }, draw(5), {
      seed: SEED,
      count: COUNT,
    }).orders;
    expect(first?.index).toBe(13);
    expect(formatShardOrder(first as ShardOrder)).toStartWith(
      `eighth 5: codex/command/${generated.mode} transition-cover order 13 of ${cover.orders.length}; replay transitionCover(`
    );
  });

  test("its summary names the eighth, both seeds and the line that runs the shard again", () => {
    const { summary } = shardPlan(generated, { index: 2, count: 3 }, draw(4), {
      seed: SEED,
      count: COUNT,
    });
    expect(summary).toContain(
      `in packages/claude-envoy, ${SHARD_VARIABLE}=2/3 ${SEED_VARIABLE}=${SEED} ${EIGHTH_VARIABLE}=4 ${SECOND_SEED_VARIABLE}=${SECOND_SEED} bun run test:orders:codex runs them again`
    );
    expect(summary).toContain(
      `runs eighth 4 of the transition cover (from ${EIGHTH_VARIABLE}) and the orders of seeds ${SEED} and ${SECOND_SEED}`
    );
  });
});

describe("orderDraw", () => {
  const directory = temporaryDirectory("attempt-order-digest-");
  // The first 8 hex digits, 0x9, leave 1 divided by 8; the next 8 are 0x2a, 42.
  const digest = `000000090000002a${"ab".repeat(24)}`;

  function digestFile(name: string, text: string): string {
    const path = join(directory, name);
    writeFileSync(path, text);
    return path;
  }

  test("the digest gives the eighth and the second seed", () => {
    const path = digestFile("digest", `${digest}\n`);
    expect(orderDraw({ [DIGEST_FILE_VARIABLE]: path })).toEqual({
      eighth: 1,
      secondSeed: 42,
      eighthFrom: "digest 000000090000",
      secondSeedFrom: "digest 000000090000",
    });
    const high = digestFile("high", `fffffffeffffffff${"0".repeat(48)}`);
    expect(orderDraw({ [DIGEST_FILE_VARIABLE]: high })).toMatchObject({
      eighth: 0xfffffffe % 8,
      secondSeed: 2 ** 32 - 1,
    });
  });

  test("an override wins over the digest", () => {
    const path = digestFile("override", digest);
    expect(orderDraw({ [DIGEST_FILE_VARIABLE]: path, [EIGHTH_VARIABLE]: "all" })).toEqual({
      eighth: "all",
      secondSeed: 42,
      eighthFrom: EIGHTH_VARIABLE,
      secondSeedFrom: "digest 000000090000",
    });
    expect(orderDraw({ [DIGEST_FILE_VARIABLE]: path, [SECOND_SEED_VARIABLE]: "5" })).toEqual({
      eighth: 1,
      secondSeed: 5,
      eighthFrom: "digest 000000090000",
      secondSeedFrom: SECOND_SEED_VARIABLE,
    });
    expect(orderDraw({ [EIGHTH_VARIABLE]: "7", [SECOND_SEED_VARIABLE]: "0" })).toEqual(draw(7, 0));
  });

  test("a run that needs the digest and has none is refused, naming what it needs and why", () => {
    const missing = join(directory, "missing");
    const short = digestFile("short", "abc123\n");
    const upper = digestFile("upper", digest.toUpperCase());
    const noFile = `, and ${DIGEST_FILE_VARIABLE} is unset`;
    for (const [environment, refusal] of [
      [
        {},
        `${EIGHTH_VARIABLE} and ${SECOND_SEED_VARIABLE} are unset, so this run takes its eighth of the transition cover and its second seed from the digest of its Bazel inputs${noFile}`,
      ],
      [
        { [EIGHTH_VARIABLE]: "3" },
        `${SECOND_SEED_VARIABLE} is unset, so this run takes its second seed from the digest of its Bazel inputs${noFile}`,
      ],
      [
        { [SECOND_SEED_VARIABLE]: "3" },
        `${EIGHTH_VARIABLE} is unset, so this run takes its eighth of the transition cover from the digest of its Bazel inputs${noFile}`,
      ],
      [
        { [DIGEST_FILE_VARIABLE]: missing },
        `${DIGEST_FILE_VARIABLE} names ${JSON.stringify(missing)}, which cannot be read`,
      ],
      [
        { [DIGEST_FILE_VARIABLE]: short },
        `${DIGEST_FILE_VARIABLE} names ${JSON.stringify(short)}, which holds "abc123\\n", no 64-hex SHA-256 digest`,
      ],
      [
        { [DIGEST_FILE_VARIABLE]: upper },
        `${DIGEST_FILE_VARIABLE} names ${JSON.stringify(upper)}, which holds ${JSON.stringify(digest.toUpperCase())}, no 64-hex SHA-256 digest`,
      ],
    ] as const)
      expect(() => orderDraw(environment)).toThrow(refusal);
  });

  test("a malformed value is refused, naming the variable and its value", () => {
    const path = digestFile("malformed", digest);
    for (const [variable, value, reason] of [
      [EIGHTH_VARIABLE, "8", "neither 0 to 7 nor all"],
      [EIGHTH_VARIABLE, "-1", "neither 0 to 7 nor all"],
      [EIGHTH_VARIABLE, "", "neither 0 to 7 nor all"],
      [EIGHTH_VARIABLE, "ALL", "neither 0 to 7 nor all"],
      [SECOND_SEED_VARIABLE, "4294967296", "not an unsigned 32-bit integer"],
      [SECOND_SEED_VARIABLE, "07", "not an unsigned 32-bit integer"],
      [SECOND_SEED_VARIABLE, "x", "not an unsigned 32-bit integer"],
    ] as const)
      expect(() => orderDraw({ [DIGEST_FILE_VARIABLE]: path, [variable]: value })).toThrow(
        `${variable} is ${JSON.stringify(value)}, ${reason}`
      );
    expect(() =>
      orderDraw({ [DIGEST_FILE_VARIABLE]: "", [EIGHTH_VARIABLE]: "1", [SECOND_SEED_VARIABLE]: "1" })
    ).toThrow(`${DIGEST_FILE_VARIABLE} is set to "", which names no file`);
    expect(() => orderSeed({ [SEED_VARIABLE]: "4294967296" })).toThrow(
      `${SEED_VARIABLE} is "4294967296", not an unsigned 32-bit integer`
    );
    expect(() => orderShard({ [SHARD_VARIABLE]: "3/3" })).toThrow(
      `${SHARD_VARIABLE} is "3/3", so this run holds no shard`
    );
  });

  test("the rerun line names every variable a shard's orders come from", () => {
    expect(rerunLine("pi", { index: 0, count: 4 }, SEED, draw("all", 9))).toBe(
      `${SHARD_VARIABLE}=0/4 ${SEED_VARIABLE}=${SEED} ${EIGHTH_VARIABLE}=all ${SECOND_SEED_VARIABLE}=9 bun run test:orders:pi`
    );
  });
});
