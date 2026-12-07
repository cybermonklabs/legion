import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import { Transform } from "@milkdown/kit/prose/transform";

import type { DocumentJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

type Json = { readonly attrs?: Readonly<Record<string, unknown>>; readonly content?: Json[] };
// The editor's Enter and Tab make tight lists.
const tight = ({ attrs, content, ...rest }: Json): Json => ({
  ...rest,
  ...(attrs === undefined
    ? {}
    : { attrs: "spread" in attrs ? { ...attrs, spread: false } : attrs }),
  ...(content === undefined ? {} : { content: content.map(tight) }),
});

/** A list item as a test compares it: its own words (its first paragraph's text, "" when it opens
 *  with none), its checked state, the kinds of its blocks, and its sub-items. */
interface Item {
  readonly words: string;
  readonly checked: boolean | null;
  readonly blocks: readonly string[];
  readonly items: readonly Item[];
}

/** The list items of `node` in document order, each holding its sub-items; a quote around a list
 *  adds no level. */
function itemTree(node: ProseMirrorNode): Item[] {
  const items: Item[] = [];
  node.forEach((child) => {
    if (child.type.name !== "list_item") {
      items.push(...itemTree(child));
      return;
    }
    const first = child.firstChild;
    items.push({
      words: first?.type.name === "paragraph" ? first.textContent : "",
      checked: child.attrs.checked as boolean | null,
      blocks: child.content.content.map((block) => block.type.name),
      items: itemTree(child),
    });
  });
  return items;
}

/** `doc` with `words` deleted from the task item they open, so that item holds an empty paragraph
 *  first, and the item tree that document must reopen with. */
function emptyTask(doc: ProseMirrorNode, words: string): readonly [ProseMirrorNode, Item[]] {
  let at = -1;
  doc.descendants((node, pos) => {
    if (node.isText && node.text === words) at = pos;
  });
  const item = doc.resolve(at).before(-1);
  const emptied = new Transform(doc).delete(at, at + words.length).doc;
  // No Markdown reads an empty task back as a task, so the item reopens as a plain item.
  return [emptied, itemTree(new Transform(emptied).setNodeAttribute(item, "checked", null).doc)];
}

/** A node as the round-trip tables compare it: its type and its children, except that a textblock
 *  gives its inline nodes, each as its type and its text or HTML value, and a heading its level
 *  too. No block id, `spread` or other attribute takes part. */
interface Shape {
  readonly type: string;
  readonly level?: number;
  readonly inline?: readonly (readonly [type: string, value: string])[];
  readonly content?: readonly Shape[];
}

function shape(node: ProseMirrorNode): Shape {
  const type = node.type.name;
  if (!node.isTextblock) return { type, content: node.content.content.map(shape) };
  return {
    type,
    ...(type === "heading" ? { level: node.attrs.level as number } : {}),
    inline: node.content.content.map(
      (child) =>
        [
          child.type.name,
          child.type.name === "html" ? (child.attrs.value as string) : (child.text ?? ""),
        ] as const
    ),
  };
}

/** Writes `doc` with the headless engine's writer and with the live editor's, and requires each
 *  writing to read back with `doc`'s shape, and with the item tree `items` where given. Writing
 *  must leave the live editor's own document with `doc`'s shape too: it may not drop an item's
 *  required empty first paragraph. */
async function expectWritersKeep(
  engine: HeadlessProofEditor,
  doc: ProseMirrorNode,
  items?: Item[]
): Promise<void> {
  const expectReadBack = (writer: string, markdown: string) => {
    const reopened = engine.parseMarkdown(markdown);
    const message = `${writer} wrote ${JSON.stringify(markdown)}`;
    expect(shape(reopened), message).toEqual(shape(doc));
    if (items !== undefined) expect(itemTree(reopened), message).toEqual(items);
  };
  expectReadBack("the headless writer", engine.serializeMarkdown(doc));
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setDocumentJSON(doc.toJSON());
      const live = handle.getMarkdown();
      expect(shape(view.state.doc), "the live editor's document after writing").toEqual(shape(doc));
      expectReadBack("the live writer", live);
    },
    { proofMarks: false }
  );
}

for (const [markdown, emptyMarker] of [
  ["- Before\n- Target\n", /Target\n[-*+][ \t]*\n?$/],
  ["9. Before\n10. Target\n", /Target\n\d+\.[ \t]*\n?$/],
  // Native Enter creates a plain empty list item after a task.
  ["- [ ] Before\n- [ ] Target\n", /Target\n[-*+][ \t]*\n?$/],
] as const) {
  test(`an empty item survives serialization: ${JSON.stringify(markdown)}`, async () => {
    await withMarksEditor(
      markdown,
      async ({ handle, press, view }) => {
        let caret = 0;
        view.state.doc.descendants((node, pos) => {
          if (node.isText && node.text?.includes("Target"))
            caret = pos + node.text.indexOf("Target") + "Target".length;
        });
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
        view.dom.focus();
        press("Enter");
        const saved = handle.getMarkdown();
        expect(saved).toMatch(emptyMarker);
        expect(saved).not.toContain("<br");
        const engine = await createHeadlessProof();
        const reopened = engine.parseMarkdown(saved);
        const list = reopened.firstChild;
        expect(list?.type.name).toMatch(/^(bullet|ordered)_list$/);
        expect(list?.lastChild?.firstChild?.content.size).toBe(0);
        expect(list?.lastChild?.textContent).toBe("");
        expect(engine.serializeMarkdown(reopened)).not.toContain("<br");
      },
      { proofMarks: false }
    );
  });
}

// A tight list writes an item's words and its sublist on consecutive lines. CommonMark lets no empty
// item interrupt a paragraph, so a nested empty item's bare marker there would read back as more of
// the parent's words, or under `-` as a setext underline that makes them a heading.
// A task's empty item writes no box, so it is a bare marker too.
for (const markdown of ["- Parent\n", "* Parent\n", "1. Parent\n", "- [ ] Parent\n"]) {
  test(`a nested empty item survives serialization: ${JSON.stringify(markdown)}`, async () => {
    const engine = await createHeadlessProof();
    const expectNestedEmptyItem = (saved: string) => {
      expect(saved).not.toContain("<br");
      const reopened = engine.parseMarkdown(saved);
      expect(reopened.childCount).toBe(1);
      expect(reopened.firstChild?.type.name).toMatch(/^(bullet|ordered)_list$/);
      expect(reopened.firstChild?.childCount).toBe(1);
      const parent = reopened.firstChild?.firstChild;
      expect(parent?.childCount).toBe(2);
      expect(parent?.firstChild?.type.name).toBe("paragraph");
      expect(parent?.firstChild?.textContent).toBe("Parent");
      const sublist = parent?.lastChild;
      expect(sublist?.type.name).toMatch(/^(bullet|ordered)_list$/);
      expect(sublist?.childCount).toBe(1);
      expect(sublist?.firstChild?.textContent).toBe("");
    };
    await withMarksEditor(
      markdown,
      ({ handle, press, view }) => {
        let caret = 0;
        view.state.doc.descendants((node, pos) => {
          if (node.isText && node.text === "Parent") caret = pos + node.text.length;
        });
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
        view.dom.focus();
        press("Enter");
        press("Tab");
        // The live editor's writer, then the headless engine's.
        expectNestedEmptyItem(handle.getMarkdown());
        const doc = engine.schema.nodeFromJSON(view.state.doc.toJSON());
        expectNestedEmptyItem(engine.serializeMarkdown(doc));
      },
      { proofMarks: false }
    );
  });
}

for (const [markdown, written] of [
  ["- Parent\n  - Child\n", /^[-*+] Parent\n[ \t]+[-*+] Child\n$/],
  ["- Parent\n  1. Child\n", /^[-*+] Parent\n[ \t]+1\. Child\n$/],
] as const) {
  test(`a sublist that opens with words stays on the line after its parent's words: ${JSON.stringify(markdown)}`, async () => {
    const engine = await createHeadlessProof();
    const saved = engine.serializeMarkdown(engine.parseMarkdown(markdown));
    expect(saved).toMatch(written);
  });
}

// An ordered list starting past 1 interrupts no paragraph, so a tight item's words and such a
// sublist on consecutive lines would read back as one paragraph holding both.
test("an ordered sublist starting past 1 reads back under its parent's words", async () => {
  const engine = await createHeadlessProof();
  const read = engine.parseMarkdown("- Parent\n\n  2. Child\n");
  const doc = engine.schema.nodeFromJSON(tight(read.toJSON() as Json));
  const reopened = engine.parseMarkdown(engine.serializeMarkdown(doc));
  expect(itemTree(reopened)).toEqual(itemTree(doc));
  // The one fact `itemTree` leaves out: the sublist keeps its start number.
  expect(reopened.firstChild?.firstChild?.lastChild?.attrs.order).toBe(2);
});

// When Tab moves an item into an empty sub-item of an item with words, the sub-item holds an empty
// paragraph and then a sublist. The first eight rows are that shape as the Go renderer writes it:
// under words and under an empty item, in a bullet, an ordered, a task and a quoted list. In the
// next three rows, the empty sub-item's sublist opens with an empty item. In the next row, it is an
// ordered list starting at 2, which interrupts no paragraph. In the last two rows, a task item's
// words `X` are deleted after the parse, so the task holds an empty paragraph and then a sublist.
// Each writer must write the tight document so that it reopens with the same items at every level:
// each item keeps its blocks, and the parent's words do not change. A row whose empty sub-item
// writes its sublist's first line on its marker's line gives the exact Markdown both writers write
// (`written`): the form the Go renderer writes, with `*` for its `-` bullets.
const emptySubItemRows: readonly (readonly [
  markdown: string,
  written?: string,
  emptiedTask?: string,
])[] = [
  ["- P\n  - - B\n", "* P\n  * * B\n"],
  ["1. P\n   1. 1. B\n", "1. P\n   1. 1. B\n"],
  ["- [ ] P\n  - - B\n", "* [ ] P\n  * * B\n"],
  ["> - P\n>   - - B\n", "> * P\n>   * * B\n"],
  ["- A\n- - - B\n", "* A\n* * * B\n"],
  ["1. A\n2. 1. 1. B\n", "1. A\n2. 1. 1. B\n"],
  ["- [ ] A\n- - - B\n", "* [ ] A\n* * * B\n"],
  ["> - A\n> - - - B\n", "> * A\n> * * * B\n"],
  ["- P\n\n  -\n    -\n"],
  ["- P\n\n  -\n    1.\n"],
  ["- P\n\n  -\n    -\n      - B\n"],
  ["- P\n\n  -\n    2. B\n"],
  ["- [ ] P\n\n  - [ ] X\n\n    - B\n", "* [ ] P\n  * * B\n", "X"],
  ["- [ ] P\n- [ ] X\n\n  - B\n", "* [ ] P\n* * B\n", "X"],
];
for (const [markdown, written, emptied] of emptySubItemRows) {
  const deleted = emptied === undefined ? "" : ` with ${JSON.stringify(emptied)} deleted`;
  test(`what an empty sub-item holds reopens under it: ${JSON.stringify(markdown)}${deleted}`, async () => {
    const engine = await createHeadlessProof();
    const read = engine.schema.nodeFromJSON(tight(engine.parseMarkdown(markdown).toJSON() as Json));
    const [doc, items] =
      emptied === undefined ? ([read, itemTree(read)] as const) : emptyTask(read, emptied);
    // The headless engine's writer, then the live editor's.
    const saved = engine.serializeMarkdown(doc);
    if (written !== undefined) expect(saved).toBe(written);
    expect(itemTree(engine.parseMarkdown(saved))).toEqual(items);
    await withMarksEditor(
      "",
      ({ handle }) => {
        handle.setDocumentJSON(doc.toJSON());
        const live = handle.getMarkdown();
        if (written !== undefined) expect(live).toBe(written);
        expect(itemTree(engine.parseMarkdown(live))).toEqual(items);
      },
      { proofMarks: false }
    );
  });
}

// An item whose content is a heading holds an empty paragraph first, since the schema requires a
// list item to start with a paragraph. Written as nothing, then a blank line, that paragraph leaves
// a bare marker followed by a blank line, which CommonMark reads as an empty item that has ended,
// and the heading reads back outside the list. Each row is such a tight item, holding a heading of
// the text `x`, a hard break, then the text `a`, `a` between inline HTML tags, or inline HTML that
// would open a block of HTML at the start of a line: in a bullet list, an ordered list, a sublist
// under another item's words, and a list in a quote. Each writer must write it so that it reads
// back with the same items, the same blocks in each, and the same heading.
const text = (value: string): DocumentJSON => ({ type: "text", text: value });
const html = (value: string): DocumentJSON => ({ type: "html", attrs: { value } });
const paragraph = (...content: DocumentJSON[]): DocumentJSON => ({ type: "paragraph", content });
const listItem = (...content: DocumentJSON[]): DocumentJSON => ({
  type: "list_item",
  attrs: { spread: false },
  content,
});
const bulletList = (item: DocumentJSON): DocumentJSON => ({
  type: "bullet_list",
  attrs: { spread: false },
  content: [item],
});
const afterBreak: Readonly<Record<string, readonly DocumentJSON[]>> = {
  "the text a": [text("a")],
  "the text a between inline HTML tags": [html("<i>"), text("a"), html("</i>")],
  "the inline HTML <div> alone": [html("<div>")],
};
const headingPlaces: Readonly<Record<string, (item: DocumentJSON) => DocumentJSON>> = {
  "a bullet item": bulletList,
  "an ordered item": (item) => ({
    type: "ordered_list",
    attrs: { order: 1, spread: false },
    content: [item],
  }),
  "a sublist item under another item's words": (item) =>
    bulletList(listItem(paragraph(text("p")), bulletList(item))),
  "a bullet item in a blockquote": (item) => ({ type: "blockquote", content: [bulletList(item)] }),
};
for (const level of [1, 2]) {
  for (const [after, inline] of Object.entries(afterBreak)) {
    for (const [place, around] of Object.entries(headingPlaces)) {
      test(`headings with hard breaks remain in their list item: a level ${level} heading with ${after} after its break, in ${place}`, async () => {
        const engine = await createHeadlessProof();
        const heading: DocumentJSON = {
          type: "heading",
          attrs: { level },
          content: [text("x"), { type: "hardbreak" }, ...inline],
        };
        const doc = engine.schema.nodeFromJSON({
          type: "doc",
          content: [around(listItem(paragraph(), heading))],
        });
        await expectWritersKeep(engine, doc);
      });
    }
  }
}

// An item's empty first paragraph is written as nothing. Each of these items round-trips through
// both writers, and must keep doing so: words then a heading, an empty item alone, over a sublist
// or over a code block, words then a code block, and items with words beside each other and beside
// an empty item.
const fillerRows: readonly (readonly [description: string, markdown: string])[] = [
  ["an item with words then a heading with a hard break", "* w\n\n  x\\\n  a\n  --\n"],
  ["an empty item alone", "*\n"],
  ["an empty item over a bullet sublist", "*\n  * b\n"],
  ["an empty item over an ordered sublist", "*\n  1. b\n"],
  ["an empty item over a fenced code block", "*\n  ```\n  x\n  ```\n"],
  ["an item with words then a fenced code block", "* a\n  ```\n  x\n  ```\n"],
  ["two items with words", "* a\n* b\n"],
  ["an empty item between two items with words", "* a\n*\n* b\n"],
];
for (const [description, markdown] of fillerRows) {
  test(`list filler serialization preserves item boundaries: ${description}`, async () => {
    const engine = await createHeadlessProof();
    const doc = engine.schema.nodeFromJSON(tight(engine.parseMarkdown(markdown).toJSON() as Json));
    await expectWritersKeep(engine, doc);
  });
}

// A heading with no hard break is written as an ATX heading on the line after the item's bare
// marker. Under another item's words a bare marker interrupts no paragraph, so it reads back as more
// of those words. In the last row a task item's words `t` are deleted, so the task holds an empty
// paragraph, then its heading; no Markdown reads an empty task back as a task, so it must reopen as
// a plain item holding the same heading.
const emptyFirstParagraphRows: readonly (readonly [
  description: string,
  markdown: string,
  emptiedTask?: string,
])[] = [
  ["a level 2 heading in a sublist item under another item's words", "* p\n  * ## x\n"],
  ["a level 3 heading in a bullet item", "* ### x\n"],
  [
    "a level 2 heading with a hard break in a task item whose words were deleted",
    "- [ ] t\n\n  x\\\n  a\n  --\n",
    "t",
  ],
];
for (const [description, markdown, emptied] of emptyFirstParagraphRows) {
  test(`a heading after an empty first paragraph stays in its item: ${description}`, async () => {
    const engine = await createHeadlessProof();
    const read = engine.schema.nodeFromJSON(tight(engine.parseMarkdown(markdown).toJSON() as Json));
    const [doc, items] =
      emptied === undefined ? ([read, undefined] as const) : emptyTask(read, emptied);
    await expectWritersKeep(engine, doc, items);
  });
}

// An empty item whose content starts on the next line holds its sublist there with no blank line:
// CommonMark lets a list item begin with at most one blank line, so `-` then a blank line ends the
// item, and the marker after it reads back as the next item of the outer list, not as its child.
for (const markdown of [
  "- A\n-\n  -\n",
  "- A\n-\n  1.\n",
  "-\n  -\n    -\n",
  "> - A\n> -\n>   -\n",
]) {
  test(`a sublist under an empty item stays nested: ${JSON.stringify(markdown)}`, async () => {
    const engine = await createHeadlessProof();
    // Node types and text alone: each parse draws new block ids.
    type Shape = { readonly type: string; readonly text?: string; readonly content?: Shape[] };
    const strip = ({ type, text, content }: Shape): Shape => ({
      type,
      ...(text === undefined ? {} : { text }),
      ...(content === undefined ? {} : { content: content.map(strip) }),
    });
    const shape = (doc: { toJSON(): unknown }) => JSON.stringify(strip(doc.toJSON() as Shape));
    const read = engine.parseMarkdown(markdown);
    const saved = engine.serializeMarkdown(read);
    expect(shape(engine.parseMarkdown(saved))).toBe(shape(read));
    await withMarksEditor(
      markdown,
      ({ handle }) => {
        expect(shape(engine.parseMarkdown(handle.getMarkdown()))).toBe(shape(read));
      },
      { proofMarks: false }
    );
  });
}

test("authored HTML inside a list is not stripped", async () => {
  await withMarksEditor("- Authored <br /> text\n- Target\n", ({ handle }) => {
    expect(handle.getMarkdown()).toContain("Authored <br /> text");
  });
});
