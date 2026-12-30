import { expect, spyOn, test } from "bun:test";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  capAgentStreamText,
} from "@legion/contracts";
import { boundedArguments } from "./agent-stream-render";

const { toolChars } = AGENT_STREAM_LIMITS;
const suffix = AGENT_STREAM_TRUNCATION_SUFFIX;
const pastCap = toolChars + suffix.length + 1;
function main(value: unknown): string {
  if (value === null || value === undefined) return "";
  try {
    return capAgentStreamText(
      JSON.stringify(
        value,
        (_key, raw: unknown) =>
          typeof raw === "string" ? capAgentStreamText(raw, toolChars) : raw,
        2
      ) ?? "",
      toolChars
    );
  } catch {
    return "[unserialisable arguments]";
  }
}

function seededValues(): unknown[] {
  let state = 245301;
  const pick = (size: number) => {
    state = (Math.imul(1_664_525, state) + 1_013_904_223) >>> 0;
    return (state >>> 8) % size;
  };
  const scalars = [
    -0,
    NaN,
    Infinity,
    -Infinity,
    undefined,
    null,
    true,
    false,
    12.5,
    -1e30,
    '字😀\ud800\u0000\n\t"\\',
    Symbol("symbol"),
    () => 1,
    Object(51),
    Object(false),
    Object("boxed"),
    {},
    [],
  ];
  const value = (depth: number): unknown => {
    if (depth === 0) return scalars[pick(scalars.length)];
    switch (pick(7)) {
      case 0:
        return Array.from({ length: pick(11) }, () => value(depth - 1));
      case 1:
        return { 9: value(depth - 1), 1: value(depth - 1), z: value(depth - 1), a: undefined };
      case 2: {
        const raw = value(depth - 1);
        return {
          toJSON(key: string) {
            return { key, raw };
          },
        };
      }
      case 3:
        return Buffer.alloc(pick(11_000), 97).toString() + "😀";
      case 4:
        return {
          nested: Object("😀\ud800"),
          callback: Object.assign(() => 1, { toJSON: () => 4 }),
        };
      default:
        return value(0);
    }
  };
  return Array.from({ length: 500 }, () => value(4));
}

test("T12 matches main's argument JSON on 500 seeded inputs", () => {
  for (const [index, value] of seededValues().entries()) {
    const expected = main(value);
    expect(boundedArguments(value), `seeded argument ${index}`).toBe(expected);
  }
});

test("T12 passes a callable array element's receiver and index to toJSON", () => {
  let receiver: unknown;
  let key: string | undefined;
  const callable = Object.assign(() => 1, {
    toJSON(this: unknown, index: string) {
      receiver = this;
      key = index;
      return index;
    },
  });
  expect(boundedArguments([callable])).toBe('[\n  "0"\n]');
  expect(receiver).toBe(callable);
  expect(key).toBe("0");
  expect(boundedArguments([Symbol("symbol"), undefined])).toBe("[\n  null,\n  null\n]");
});

test("T12 visits only the displayed prefix of a plain array", () => {
  const args = Array.from({ length: 100_000 }, () => ({ value: 1 }));
  const expected = main(args);
  const descriptor = Object.getOwnPropertyDescriptor;
  const keys = Object.keys;
  let reads = 0;
  const visits = new Map<object, number>();
  const get = spyOn(Object, "getOwnPropertyDescriptor").mockImplementation((target, key) => {
    if (target === args) reads += 1;
    return descriptor(target, key);
  });
  const enumerate = spyOn(Object, "keys").mockImplementation((target) => {
    visits.set(target, (visits.get(target) ?? 0) + 1);
    return keys(target);
  });
  let text: string;
  try {
    text = boundedArguments(args);
  } finally {
    enumerate.mockRestore();
    get.mockRestore();
  }
  expect(text).toBe(expected);
  expect(text.length).toBeLessThanOrEqual(pastCap);
  expect(reads).toBeGreaterThan(0);
  expect(reads).toBeLessThanOrEqual(pastCap);
  expect(visits.size).toBeGreaterThan(0);
  expect(visits.size).toBeLessThanOrEqual(reads);
  expect(Math.max(...visits.values())).toBe(1);
});

test("T12 falls back to main when skipped object values could hide a later property", () => {
  const args: Record<string, unknown> = Object.fromEntries(
    Array.from({ length: 64_001 }, (_, key) => [String(key), undefined])
  );
  args.tail = 1;
  expect(boundedArguments(args)).toBe('{\n  "tail": 1\n}');
});

test("T12 reports early cycles and BigInts and leaves errors beyond the cap unread", () => {
  const cycle: Record<string, unknown> = {};
  cycle.self = cycle;
  const prefix = Buffer.alloc(9_000, 120).toString();
  for (const invalid of [cycle, 1n, Object(1n)]) {
    expect(boundedArguments({ invalid, prefix })).toBe("[unserialisable arguments]");
    expect(boundedArguments({ prefix, invalid })).toBe(main({ prefix, valid: 0 }));
  }
});
