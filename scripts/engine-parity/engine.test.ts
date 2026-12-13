import { expect, test } from "bun:test";
import { resolve } from "node:path";
import { createParityEngine, type ReadPolicy } from "./engine.ts";

const strict: ReadPolicy = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "strict",
  mintIds: true,
};

test("a host refusal reaches the comparison as its message", async () => {
  const engine = await createParityEngine(resolve(import.meta.dir, "../.."), "host");
  const answer = engine.read("<div>\nblock\n</div>\n", strict);
  expect("refusal" in answer).toBe(true);
  if (!("refusal" in answer)) return;
  expect(typeof answer.refusal).toBe("string");
  expect(answer.refusal.length).toBeGreaterThan(0);
  const read = engine.read("A paragraph.\n", strict);
  expect("doc" in read).toBe(true);
});
