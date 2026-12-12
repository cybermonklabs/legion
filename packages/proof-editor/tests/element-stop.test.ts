/**
 * A strict read that weighs its elements against a write's budget (`src/element-stop.ts`) stops
 * its parse once the containers, table body rows and hard breaks micromark has made pass the
 * budget, before it reads on, and gives the refusal of its weight before a schema refusal.
 *
 * Each shape below stops: a read of the same text without a budget meets the inline nesting after
 * it and refuses that, which a read that weighed the whole tree would refuse first too. Where the
 * parse stops, the read of its first lines keeps their block and typed nesting refusals, and over
 * inline nesting the stop stands. The count is a lower bound of the weight: every corpus file, and
 * text whose lines micromark tests for an interruption, reads at a budget of exactly its weight as
 * it reads at a larger one, and the server's bytes ahead of the caller's text count nothing.
 */

import { beforeAll, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { createEngineHost, type EngineAnswer, type EngineHost } from "../src/engine-host.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

const corpus = new URL("../../envoy/internal/dispatch/pmdoc/testdata/corpus/", import.meta.url);

const strict = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "strict",
  mintIds: false,
} as const;

let host: EngineHost;

beforeAll(async () => {
  host = createEngineHost(serverBlockSchema);
  await host.ready;
});

/** A strict read of `markdown` with `remaining` elements left of its budget, or with none. */
function read(markdown: string, remaining?: number, server = 0): EngineAnswer {
  const elements = remaining === undefined ? {} : { elements: { remaining, server } };
  return host.call({
    op: "read",
    markdown,
    policy: { ...strict, ...elements },
  });
}

function refusal(answer: EngineAnswer): { message: string; line?: number; kind?: string } {
  if (!("refusal" in answer)) throw new Error(`expected a refusal, got ${JSON.stringify(answer)}`);
  return answer.refusal;
}

/** Strong marks nested past the inline bound: text the read meets after every block's tokens. */
const inlineNesting = `${"**".repeat(101)}x${"**".repeat(101)}`;
const blockNesting = `${"> ".repeat(101)}x\n`;
const typedNesting = `${":::callout{}\n".repeat(33)}x\n${":::\n".repeat(33)}`;

test.each([
  ["list items", () => "- a\n"],
  ["empty list items", () => "-\n"],
  ["quotes", () => "> a\n\n"],
  ["footnote definitions", (unit: number) => `[^${unit}]: a\n\n`],
  ["typed blocks", () => ":::callout{}\na\n:::\n\n"],
  ["table body rows", (unit: number) => (unit === 0 ? "| a | b |\n| - | - |\n" : "| x | y |\n")],
  ["hard breaks of a backslash", () => "a\\\n"],
  ["hard breaks of trailing spaces", () => "a  \n"],
] as const)("a strict read stops at %s past its budget before it reads on", (_shape, unit) => {
  let units = "";
  for (let index = 0; index < 100; index++) units += unit(index);
  const markdown = `${units}\n\n${inlineNesting}`;
  expect(refusal(read(markdown)).kind).toBe("inlineNesting");
  const stopped = refusal(read(markdown, 64));
  expect(stopped.kind).toBe("elements");
  expect(JSON.parse(stopped.message).at).toBeLessThan(units.length);
});

test("the read of a stopped read's first lines keeps their block and typed nesting refusals, and the stop stands over inline nesting", () => {
  const items = "- a\n".repeat(1_000);
  expect(refusal(read(`${blockNesting}\n${items}`, 500))).toEqual({
    message: "line 1: a block opens past the block bound",
    line: 1,
    kind: "nesting",
  });
  expect(refusal(read(`${typedNesting}\n${items}`, 500))).toEqual({
    message:
      "line 33: a typed block opens inside 32 typed blocks; a document nests at most 32 typed blocks",
    line: 33,
  });
  const stopped = refusal(read(`${inlineNesting}\n\n${items}`, 500));
  expect(stopped.kind).toBe("elements");
  // Past the marker of the 167th item, the first whose weight of three takes the count past 500.
  const at = inlineNesting.length + "\n\n".length + 166 * "- a\n".length + "- ".length;
  expect(JSON.parse(stopped.message)).toEqual({ at, stopped: true });
});

test("a strict read refuses a tree past its budget before the schema's refusals", () => {
  const unknown = ":::nothing{}\nx\n:::\n";
  const headings = "# a\n".repeat(100);
  expect(refusal(read(`${unknown}\n${headings}`, 64))).toEqual({
    message: JSON.stringify({ at: 76 }),
    kind: "elements",
  });
  expect(refusal(read(`${headings}\n${unknown}`, 64))).toEqual({
    message: JSON.stringify({ at: 64 }),
    kind: "elements",
  });
  expect(refusal(read(unknown, 64)).message).toStartWith('unknown typed block "nothing"');
  expect(refusal(read(`${unknown}\n${headings}`)).message).toStartWith(
    'unknown typed block "nothing"'
  );
});

test("a strict read at a budget of exactly its weight reads as at a larger one", () => {
  const files = readdirSync(corpus).filter((file) => file.endsWith(".md"));
  expect(files.length).toBeGreaterThan(200);
  const texts = [
    ...files.sort().map((file) => readFileSync(new URL(file, corpus), "utf8")),
    "a\n# b\n",
    "a\n- b\n",
    "a\n1. b\n",
    "a\n> b\n",
    "a\nb\n===\n",
    "a\n| b |\n| - |\n| c |\n",
    "> a\nb\n",
    "- a\nb\n- c\n",
    "- a\n  - b\n- c\n",
    "-\n-\n\n1)\n2)\n",
    ":::callout{}\n- a\n:::\n",
    "[^1]: a\n\n> [^2]: b\n",
    "a  \nb\\\nc\n",
    // Hard breaks and body rows weigh little beside the text and cells around them, so a count
    // that met each of them twice, as a hook run inside a check micromark throws away would,
    // passes the weight of these.
    "a  \nb  \nc  \nd\n",
    "a\\\nb\\\nc\\\nd\n",
    "| a |\n| - |\n| b |\n| b |\n| b |\n| b |\n",
    "| a |\n| - |\n| b |\n|\nc |\n",
  ];
  let weighed = 0;
  for (const markdown of texts) {
    const measured = read(markdown, Number.MAX_SAFE_INTEGER);
    if (!("elements" in measured) || measured.elements === undefined) continue;
    weighed += 1;
    expect({ markdown, answer: read(markdown, measured.elements) }).toEqual({
      markdown,
      answer: measured,
    });
  }
  expect(weighed).toBeGreaterThan(200);
});

test("the server's bytes ahead of the caller's markdown count nothing while the parse reads", () => {
  const server = "- a\n".repeat(100);
  expect(read(`${server}\n# b\n`, 4, server.length)).toHaveProperty("doc");
  expect(refusal(read(`${server}\n# b\n`, 4)).kind).toBe("elements");
});
