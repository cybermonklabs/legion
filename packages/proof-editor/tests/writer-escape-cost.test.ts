import { expect, test } from "bun:test";
import { documentFromJSON } from "../src/document-json.js";
import { createHeadlessProof } from "../src/lib-headless.js";

const engine = await createHeadlessProof({ blockId: null });

test("dense punctuation escapes inspect only a linear number of numeric membership candidates", () => {
  const text = "a_b&".repeat(4096);
  const tree = documentFromJSON(engine.schema, {
    type: "doc",
    content: [{ type: "paragraph", content: [{ type: "text", text }] }],
  });
  const includes = Array.prototype.includes;
  let candidates = 0;
  // Native array scans in the JavaScript writer are invisible to the server's work counters.
  Array.prototype.includes = function <T>(this: T[], value: T, from?: number): boolean {
    if (typeof value === "number") candidates += this.length;
    return includes.call(this, value, from);
  };
  let written: string;
  try {
    written = engine.serializeMarkdown(tree);
  } finally {
    Array.prototype.includes = includes;
  }
  expect(engine.parseMarkdown(written).textContent).toBe(text);
  expect(candidates).toBeLessThan(16 * text.length);
});
