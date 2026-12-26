import { expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

interface Inventory {
  readonly generator: string;
  readonly count: number;
  readonly sha256: string;
  readonly members: (output: unknown) => readonly unknown[];
  readonly withoutLast: (output: unknown) => unknown;
}

function fixturesOf(output: unknown): unknown[] {
  if (
    output !== null &&
    typeof output === "object" &&
    "fixtures" in output &&
    Array.isArray(output.fixtures)
  ) {
    return output.fixtures;
  }
  throw new Error("the output is no object with a fixtures array");
}

function treesOf(output: unknown): unknown[] {
  if (Array.isArray(output)) return output;
  throw new Error("the output is no array");
}

const INVENTORIES: readonly Inventory[] = [
  {
    generator: "inline-unicode-boundaries",
    count: 192,
    sha256: "6f3c98c36169af0ecfd81d9961232ef874d924a7397e51eb141b1777b51e2d3f",
    members: fixturesOf,
    withoutLast: (output) => ({ fixtures: fixturesOf(output).slice(0, -1) }),
  },
  {
    generator: "inline-touching-edges",
    count: 1863,
    sha256: "2b949fcccd4ecd1e6d7343d727864b2d3044afdc2e91ce730bf8a24e578bf326",
    members: treesOf,
    withoutLast: (output) => treesOf(output).slice(0, -1),
  },
];

const makeDirectory = temporaryDirectories("inventories");

function byCodePoint(a: string, b: string): number {
  const left = [...a];
  const right = [...b];
  for (let at = 0; at < Math.min(left.length, right.length); at++) {
    const difference = (left[at]?.codePointAt(0) ?? 0) - (right[at]?.codePointAt(0) ?? 0);
    if (difference !== 0) return difference;
  }
  return left.length - right.length;
}

function canonical(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map(canonical).join(",")}]`;
  if (value !== null && typeof value === "object") {
    const entries = Object.entries(value).sort(([a], [b]) => byCodePoint(a, b));
    return `{${entries.map(([key, member]) => `${JSON.stringify(key)}:${canonical(member)}`).join(",")}}`;
  }
  return JSON.stringify(value);
}

function judge(inventory: Inventory, output: unknown): { count: number; sha256: string } {
  return {
    count: inventory.members(output).length,
    sha256: createHash("sha256").update(canonical(output)).digest("hex"),
  };
}

function generate(inventory: Inventory): unknown {
  const out = join(makeDirectory(inventory.generator), `${inventory.generator}.json`);
  const run = spawnSync(
    process.execPath,
    [join("tests", "fixtures", `${inventory.generator}.ts`), out],
    {
      cwd: join(import.meta.dir, ".."),
      encoding: "utf8",
    }
  );
  expect(run.status, `${run.stdout}${run.stderr}`).toBe(0);
  return JSON.parse(readFileSync(out, "utf8"));
}

for (const inventory of INVENTORIES) {
  test(`${inventory.generator}.ts writes ${inventory.count} members with the committed digest`, () => {
    expect(judge(inventory, generate(inventory))).toEqual({
      count: inventory.count,
      sha256: inventory.sha256,
    });
  });

  test(`${inventory.generator}.ts's output without its last member fails the count and the digest`, () => {
    const judged = judge(inventory, inventory.withoutLast(generate(inventory)));
    expect(judged.count).not.toBe(inventory.count);
    expect(judged.sha256).not.toBe(inventory.sha256);
  });
}
