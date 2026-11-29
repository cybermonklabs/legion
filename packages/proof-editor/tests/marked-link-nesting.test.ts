/**
 * A link whose words hold a mark - `[the **spec** rule](dispatch://CORE-1/spec)` - is one link
 * around all its words. ProseMirror nests a text's marks in the order the schema ranks them, so
 * both schemas rank `link` first, as Go's markdown writer does: ranked after emphasis, strong, code
 * and strikethrough, the link was nested inside each of them and drawn as an anchor for each run.
 */

import { expect, test } from "bun:test";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withMarksEditor } from "./marks-editor";

test("the editor draws a link whose words hold a mark as one anchor", async () => {
  await withMarksEditor("[the **spec** rule](dispatch://CORE-1/spec)", ({ view }) => {
    const anchors = view.dom.querySelectorAll("a[data-dispatch-href]");
    const paragraph = view.dom.querySelector("p")?.outerHTML;
    expect(
      anchors.length,
      `the editor drew the marked link as ${anchors.length} anchors: ${paragraph}`
    ).toBe(1);
    const anchor = anchors[0];
    expect(Array.from(anchor.childNodes, (node) => `${node.nodeName}:${node.textContent}`)).toEqual(
      ["#text:the ", "STRONG:spec", "#text: rule"]
    );
    expect(Object.keys(view.state.schema.marks)[0]).toBe("link");
  });
});

test("the headless schema ranks link before the other marks", async () => {
  const { schema } = await createHeadlessProof();
  const order = Object.keys(schema.marks);
  const read = `the headless schema ranks its marks ${order.join(" ")}`;
  // A schema without `link` would read its index as -1, below every other one.
  expect(order, read).toContain("link");
  for (const mark of ["strong", "emphasis", "inlineCode", "strike_through"]) {
    expect(order.indexOf("link"), `${read}, so link is not before ${mark}`).toBeLessThan(
      order.indexOf(mark)
    );
  }
});
