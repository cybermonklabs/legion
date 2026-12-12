import { expect, test } from "bun:test";
import {
  type AskBlockTree,
  askBlockNodes,
  createHeadlessProof,
  readAskBlocks,
} from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";

const engine = await createHeadlessProof({
  blockId: null,
  blockSchema: serverBlockSchema,
  typedBlocks: "live",
});

/** `markdown`'s syntax tree, every node read as the fields the ask-block reader reads: mdast's
 *  own types name a root's children apart from the root. */
function parseSyntax(markdown: string): AskBlockTree {
  return engine.parseSyntax(markdown) as unknown as AskBlockTree;
}

// A question block whose opening line names no id, an id named twice, and an ask nested in a
// callout are each a question block node, in document order. A typed block of a type that waits
// on no person, and an opener a fence holds, are none.
const MARKDOWN = [
  ":::ask{#first}",
  "Which?",
  ":::",
  "",
  ':::ask{urgency="high"}',
  "Which one?",
  ":::",
  "",
  "::::callout{}",
  ":::ask{#first}",
  "Again?",
  ":::",
  "::::",
  "",
  "```",
  ":::ask{#fenced}",
  "```",
].join("\n");

test("askBlockNodes gives every question block node, an id-less one and a repeated id among them", () => {
  const nodes = askBlockNodes(parseSyntax(MARKDOWN), serverBlockSchema);
  expect(nodes.map((node) => node.attributes?.id)).toEqual(["first", undefined, "first"]);
});

test("readAskBlocks gives the first block of each id askBlockNodes gives, and none without an id", () => {
  expect(readAskBlocks(parseSyntax(MARKDOWN), serverBlockSchema)).toEqual([
    { id: "first", copiedFrom: "" },
  ]);
});
