import { expect, test } from "bun:test";
import { join } from "node:path";
import { Window } from "happy-dom";
import { browserWriters } from "./writers.ts";

const checkout = join(import.meta.dir, "..", "..", "..", "..", "..", "..");

// The headless engine's serializer keeps its state when it throws, so a document written after a
// refused one would begin with the refused one's output.
test("the headless writer writes a document after a refused one as it writes it alone", async () => {
  const window = new Window();
  Object.assign(globalThis, { document: window.document, window });
  try {
    const refused = {
      type: "doc",
      content: [
        { type: "paragraph", content: [{ type: "text", text: "Before the callout." }] },
        {
          type: "callout",
          attrs: { kind: "note" },
          content: [{ type: "paragraph", content: [{ type: "text", text: "Inside." }] }],
        },
      ],
    };
    const after = {
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text: "After." }] }],
    };
    const [first, second] = await (await browserWriters(checkout, window)).headless([
      refused,
      after,
    ]);
    const [alone] = await (await browserWriters(checkout, window)).headless([after]);
    expect(first).toEqual({ error: expect.stringContaining("missing blockId") });
    expect(alone).toEqual({ markdown: "After.\n" });
    expect(second).toEqual(alone);
  } finally {
    await window.happyDOM.close();
  }
});
