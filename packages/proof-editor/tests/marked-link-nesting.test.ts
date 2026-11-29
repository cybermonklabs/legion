/**
 * A link whose words hold a mark - `[the **spec** rule](dispatch://CORE-1/spec)` - is one link
 * around all its words. ProseMirror nests a text's marks in the order the schema ranks them, so
 * both schemas rank `link` first, as Go's markdown writer does: ranked after emphasis, strong, code
 * and strikethrough, the link was nested inside each of them and drawn as an anchor for each run.
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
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

/** Each character of `doc` that is not white space, with the marks over it but the link's, in
 *  document order. */
function markedCharacters(doc: ProseMirrorNode): string[] {
  const read: string[] = [];
  doc.descendants((node) => {
    if (node.isText) {
      const marks = node.marks
        .map((mark) => mark.type.name)
        .filter((name) => name !== "link")
        .sort()
        .join("+");
      for (const character of node.text ?? "") {
        if (!/\s/.test(character)) read.push(`${character}:${marks}`);
      }
    }
    return true;
  });
  return read;
}

// With `link` ranked first, a link that opens a run under emphasis and strong takes both inside it,
// and the run goes on after it on its own. The headless engine's markdown writer opened that rest
// of the run with a character reference of no character - `***[a](u) [b](v)***` was written as
// `[***a***](u) *&#xNAN;**[b](v)***` - which reads back as the words `&#xNAN;`. Ranked after them,
// the link never opened the run, and the text read back as it was written.
test("the headless engine writes a link that opens a bold and italic run back as the same words", async () => {
  const { parseMarkdown, serializeMarkdown } = await createHeadlessProof();
  for (const written of [
    "***[a](https://a.test) [b](https://b.test)***",
    "***[a](https://a.test) `b`***",
    "***[a](https://a.test) ~~b~~***",
    "***[a](https://a.test) <https://b.test>***",
  ]) {
    const first = parseMarkdown(written);
    const markdown = serializeMarkdown(first);
    const again = parseMarkdown(markdown);
    expect(again.textContent, `${written} was written back as ${markdown.trim()}`).toBe(
      first.textContent
    );
    expect(
      markedCharacters(again),
      `${written} was written back as ${markdown.trim()}, whose words read other marks`
    ).toEqual(markedCharacters(first));
  }
});
