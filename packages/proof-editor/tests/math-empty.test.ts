import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createHeadlessProof } from "../src/lib-headless";

const blockSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);

// A person who erases a formula's whole source leaves a formula with no source, and a copy from
// the editor or a priority description's save writes the document as markdown.
for (const [build, version] of [
  ["reading", blockSchema.version],
  ["creating", blockSchema.version + 1],
] as const) {
  test(`a ${build} engine writes a document holding formulas with no source`, async () => {
    const engine = await createHeadlessProof({ blockSchema: { ...blockSchema, version } });
    const schema = engine.parseMarkdown("x\n").type.schema;
    const doc = schema.nodeFromJSON({
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            { type: "text", text: "Before " },
            { type: "math_inline" },
            { type: "text", text: " after." },
          ],
        },
        { type: "math_block" },
      ],
    });
    let markdown = "";
    expect(() => {
      markdown = engine.serializeMarkdown(doc);
    }).not.toThrow();
    expect(markdown).not.toContain("undefined");
  });
}
