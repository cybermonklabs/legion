import { expect, test } from "bun:test";
import type { DocumentJSON } from "../src/document-json.js";
import { createEngineHost } from "../src/engine-host.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

for (const { name, value, width, fence } of [
  { name: "a requested original fence", value: "abcde", width: 2, fence: "``" },
  { name: "an invalid requested fence", value: "ab`cd", width: 1, fence: "``" },
]) {
  test(`${name} preserves the code value and its whole span`, async () => {
    const host = createEngineHost(serverBlockSchema);
    await host.ready;
    const browser = await createHeadlessProof({ blockId: null });
    const doc: DocumentJSON = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [{ type: "text", text: value, marks: [{ type: "inlineCode" }] }],
        },
      ],
    };
    const answer = host.call({ op: "write", doc, inlineCodeFenceWidth: width });
    if (!("markdown" in answer)) throw new Error(JSON.stringify(answer));
    const written = answer.markdown;
    expect(written).toBe(`${fence}${value}${fence}\n`);
    const expected = browser.schema.nodeFromJSON(doc);
    expect(browser.parseMarkdown(written).toJSON()).toEqual(expected.toJSON());
    const parsed = host.call({
      op: "read",
      markdown: written,
      policy: {
        softBreaks: "space",
        rawHtml: "refuse",
        typedBlocks: "none",
        mintIds: false,
      },
      syntax: true,
    });
    if (!("doc" in parsed)) throw new Error(JSON.stringify(parsed));
    expect(parsed.doc).toEqual(expected.toJSON());
    const span = parsed.syntax?.children?.[0]?.children?.[0];
    expect([span?.type, span?.from, span?.to]).toEqual(["inlineCode", 0, written.length - 1]);
    const canonical = host.call({ op: "write", doc });
    if (!("markdown" in canonical)) throw new Error(JSON.stringify(canonical));
    expect(canonical.markdown).toBe(value.includes("`") ? `\`\`${value}\`\`\n` : `\`${value}\`\n`);
  });
}
