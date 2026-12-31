import { expect, spyOn, test } from "bun:test";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import {
  CARD_HEAD_CAP,
  readInboundCard,
  readInboundCardHead,
} from "@legion/envoy-client/inbound-card";
import { AgentStreamPublisher } from "./agent-stream";
import { toolCallTitle } from "./agent-stream-tool-title";

const mib = 1024 * 1024;
const known = "envoy:\n  from: sender\n  message: hello";

function publisher() {
  const stream = new AgentStreamPublisher({
    now: () => 100,
    publish: () => {},
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.noteViewer();
  return stream;
}

const card = (content: string) => ({
  role: "custom",
  customType: "envoy-message",
  display: true,
  timestamp: 1,
  details: { envoyCard: "a" },
  content,
});

test("T13 reads a small TOON head without splitting the 50 MiB body", () => {
  const body = Buffer.alloc(50 * mib, 120).toString();
  const text = `${known}\n${body}`;
  const original = String.prototype.split;
  let largeSplits = 0;
  const split = spyOn(String.prototype, "split").mockImplementation(function (
    this: string,
    ...args: unknown[]
  ) {
    if (this.length === text.length) largeSplits += 1;
    return Reflect.apply(original, this, args);
  } as typeof original);
  try {
    expect(readInboundCardHead(text, CARD_HEAD_CAP)).toEqual(readInboundCard(known));
  } finally {
    split.mockRestore();
  }
  expect(largeSplits).toBe(0);
});

test("T13 treats a TOON head larger than 2 MiB as fenced text", () => {
  const stream = publisher();
  stream.record(
    "frames",
    card(`envoy:\n  from: sender\n  message: ${Buffer.alloc(3 * mib, 120).toString()}`),
    false,
    "journal"
  );
  const frame = stream.replay("session").frames.find((frame) => frame.kind === "message");
  expect(frame?.message.parts[0]).toMatchObject({
    type: "text",
    text: expect.stringContaining("```\nenvoy:\n"),
  });
});

test("T13 title matches main's whitespace and surrogate handling", () => {
  const cap = AGENT_STREAM_LIMITS.toolTitleChars;
  const prefix = Buffer.alloc(cap - 2, 120).toString();
  for (const text of [
    "",
    "\tfoo\u2028bar\n",
    `${prefix}😀___`,
    `${prefix} _ `,
    "\ufeffhi\u00a0there",
  ]) {
    const line = text.replace(/\s+/gu, " ").trim();
    const end = /[\ud800-\udbff]/u.test(line.charAt(cap - 2)) ? cap - 2 : cap - 1;
    expect(toolCallTitle({ command: text })).toBe(
      line.length > cap ? `${line.slice(0, end)}…` : line || undefined
    );
  }
});

test("T13 keeps the title prefix before 10 MiB of whitespace", () => {
  const source = `a${Buffer.alloc(10 * mib, 32).toString()}b`;
  expect(toolCallTitle({ command: source })).toBe("a");
});

test("T13 bounds characters examined in a 10 MiB whitespace title", () => {
  const source = Buffer.alloc(10 * mib, 32).toString();
  const cap = AGENT_STREAM_LIMITS.toolChars + AGENT_STREAM_LIMITS.toolTitleChars;
  const isSource = (value: unknown) => typeof value === "string" && value.length === source.length;
  const single = new Set<PropertyKey>(["at", "charAt", "charCodeAt", "codePointAt"]);
  const copies = new Set<PropertyKey>(["slice", "substr", "substring"]);
  const scans = [
    "exec",
    "test",
    Symbol.match,
    Symbol.matchAll,
    Symbol.replace,
    Symbol.search,
    Symbol.split,
  ];
  let examined = 0;
  const restore: (() => void)[] = [];
  const watch = (
    target: object,
    key: PropertyKey,
    cost: (receiver: unknown, args: unknown[], result: unknown) => number
  ) => {
    const descriptor = Reflect.getOwnPropertyDescriptor(target, key);
    const original: unknown = descriptor?.value;
    if (descriptor === undefined || key === "constructor" || typeof original !== "function") return;
    Reflect.defineProperty(target, key, {
      ...descriptor,
      value: function (this: unknown, ...args: unknown[]) {
        const result: unknown = Reflect.apply(original, this, args);
        examined += cost(this, args, result);
        return result;
      },
    });
    restore.push(() => Reflect.defineProperty(target, key, descriptor));
  };
  let title: string | undefined;
  try {
    for (const key of Reflect.ownKeys(String.prototype)) {
      watch(String.prototype, key, (receiver, _args, result) => {
        if (!isSource(receiver)) return 0;
        if (single.has(key)) return 1;
        if (copies.has(key)) return typeof result === "string" ? result.length : source.length;
        return source.length;
      });
    }
    for (const key of scans) {
      watch(RegExp.prototype, key, (_receiver, args) => (isSource(args[0]) ? source.length : 0));
    }
    title = toolCallTitle({ command: source });
  } finally {
    for (const undo of restore) undo();
  }
  expect(title).toBeUndefined();
  expect(examined).toBeGreaterThan(0);
  expect(examined).toBeLessThanOrEqual(cap);
}, 30_000);
