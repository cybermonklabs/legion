import { expect, test } from "bun:test";
import { createHeadlessProof } from "../src/lib-headless";

test("first-line inline HTML keeps following text outside its atom", async () => {
  const engine = await createHeadlessProof({ blockId: null });
  const doc = engine.schema.nodeFromJSON({
    type: "doc",
    content: [
      {
        type: "paragraph",
        content: [
          { type: "html", attrs: { value: "<div>" } },
          { type: "text", text: " tail" },
        ],
      },
    ],
  });
  const written = engine.serializeMarkdown(doc);
  expect(written).toBe("[]()<div> tail\n");
  expect(engine.parseMarkdown(written).eq(doc)).toBe(true);
});

test("first-line judgment excludes unknown kinds recognized by the native mark readers", async () => {
  const engine = await createHeadlessProof({ blockId: null });
  const value = '<span data-proof="future" data-id="x1" data-by="ai:x">';
  const doc = engine.schema.nodeFromJSON({
    type: "doc",
    content: [
      { type: "paragraph", content: [{ type: "html", attrs: { value } }] },
      { type: "paragraph", content: [{ type: "text", text: "After" }] },
    ],
  });
  expect(engine.serializeMarkdown(doc)).toBe(`${value}\n\nAfter\n`);
});
