import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import { Transform } from "@milkdown/kit/prose/transform";

import type { DocumentJSON } from "../src/document-json";
import { BLOCK_ID_ATTR, createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { serverBlockSchema } from "./block-schema-fixture";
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

/** The tight document the headless engine reads from `markdown`. */
function tightRead(engine: HeadlessProofEditor, markdown: string): ProseMirrorNode {
  return engine.schema.nodeFromJSON(tight(engine.parseMarkdown(markdown).toJSON() as Json));
}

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
 *  first; the item tree that document must reopen with; and the document it must read back as. The
 *  item reopens as the task: each writer puts an empty inline comment on its box's line, which reads
 *  back as the first paragraph's one inline node, and no words. */
function emptyTask(
  doc: ProseMirrorNode,
  words: string
): readonly [ProseMirrorNode, Item[], ProseMirrorNode] {
  let at = -1;
  doc.descendants((node, pos) => {
    if (node.isText && node.text === words) at = pos;
  });
  const emptied = new Transform(doc).delete(at, at + words.length).doc;
  const comment = doc.type.schema.nodes.html.create({ value: "<!-- -->" });
  return [emptied, itemTree(emptied), new Transform(emptied).insert(at, comment).doc];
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
 *  writing to read back with the shape of `readBack`, `doc` unless given, and with the item tree
 *  `items` where given. Writing must leave the live editor's own document with `doc`'s shape too:
 *  it may not drop an item's required empty first paragraph. */
async function expectWritersKeep(
  engine: HeadlessProofEditor,
  doc: ProseMirrorNode,
  items?: Item[],
  readBack: ProseMirrorNode = doc
): Promise<void> {
  const expectReadBack = (writer: string, markdown: string) => {
    const reopened = engine.parseMarkdown(markdown);
    const message = `${writer} wrote ${JSON.stringify(markdown)}`;
    expect(shape(reopened), message).toEqual(shape(readBack));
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

for (const [markdown, emptyMarker, checked] of [
  ["- Before\n- Target\n", /Target\n[-*+][ \t]*\n?$/, null],
  ["9. Before\n10. Target\n", /Target\n\d+\.[ \t]*\n?$/, null],
  // Native Enter after a task creates an empty task, written with its box and an empty comment.
  ["- [ ] Before\n- [ ] Target\n", /Target\n[-*+] \[ \] <!-- -->\n$/, false],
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
        const last = list?.lastChild;
        expect(last?.attrs.checked).toBe(checked);
        expect(last?.firstChild && shape(last.firstChild).inline).toEqual(
          checked === null ? [] : [["html", "<!-- -->"]]
        );
        expect(last?.textContent).toBe("");
        expect(engine.serializeMarkdown(reopened)).not.toContain("<br");
      },
      { proofMarks: false }
    );
  });
}

// A tight list writes an item's words and its sublist on consecutive lines. CommonMark lets no empty
// item interrupt a paragraph, so a nested empty item's bare marker there would read back as more of
// the parent's words, or under `-` as a setext underline that makes them a heading.
// Enter after a task's words makes an empty task, which writes its box and an empty comment on its
// marker's line and stays nested under the parent's words too.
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
  const doc = tightRead(engine, "- Parent\n\n  2. Child\n");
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
// words `X` are deleted after the parse, so the task holds an empty paragraph and then a sublist,
// and it writes its box and an empty comment on its marker's line and its sublist on the next.
// Each writer must write the tight document so that it reopens with the same items at every level:
// each item keeps its blocks, and the parent's words do not change. A row whose empty sub-item
// writes its sublist's first line on its marker's line, or an emptied task its comment, gives the
// exact Markdown both writers write (`written`): the form the Go renderer writes, with `*` for its
// `-` bullets.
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
  ["- [ ] P\n\n  - [ ] X\n\n    - B\n", "* [ ] P\n  * [ ] <!-- -->\n    * B\n", "X"],
  ["- [ ] P\n- [ ] X\n\n  - B\n", "* [ ] P\n* [ ] <!-- -->\n  * B\n", "X"],
];
for (const [markdown, written, emptied] of emptySubItemRows) {
  const deleted = emptied === undefined ? "" : ` with ${JSON.stringify(emptied)} deleted`;
  test(`what an empty sub-item holds reopens under it: ${JSON.stringify(markdown)}${deleted}`, async () => {
    const engine = await createHeadlessProof();
    const read = tightRead(engine, markdown);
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

// An emptied task followed by a code block, a quote or a footnote definition is written with its
// box and an empty comment on its marker's line and its block on the lines after it, and reads back
// as the task, as the Go renderer writes it. The first six rows are tight documents: three tasks as
// a task list's second item and three as the first sub-item under words. The last three rows leave
// the nested task spread, so a blank line stands between the comment and the block, and they also
// fail if a writer drops the task's empty paragraph.
const emptiedTaskBlockRows: readonly (readonly [
  markdown: string,
  written: string,
  spread?: boolean,
])[] = [
  ["- [ ] A\n- [ ] X\n  ```\n  x\n  ```\n", "* [ ] A\n* [ ] <!-- -->\n  ```\n  x\n  ```\n"],
  ["- [ ] B\n- [ ] X\n  > q\n", "* [ ] B\n* [ ] <!-- -->\n  > q\n"],
  ["- [ ] C[^n]\n- [ ] X\n  [^n]: note\n", "* [ ] C[^n]\n* [ ] <!-- -->\n  [^n]: note\n"],
  ["- P\n  - [ ] X\n    ```\n    x\n    ```\n", "* P\n  * [ ] <!-- -->\n    ```\n    x\n    ```\n"],
  ["- P\n  - [ ] X\n    > q\n", "* P\n  * [ ] <!-- -->\n    > q\n"],
  ["- P[^m]\n  - [ ] X\n    [^m]: note\n", "* P[^m]\n  * [ ] <!-- -->\n    [^m]: note\n"],
  [
    "- P\n  - [ ] X\n\n    ```\n    x\n    ```\n",
    "* P\n  * [ ] <!-- -->\n\n    ```\n    x\n    ```\n",
    true,
  ],
  ["- P\n  - [ ] X\n\n    > q\n", "* P\n  * [ ] <!-- -->\n\n    > q\n", true],
  ["- P[^m]\n  - [ ] X\n\n    [^m]: note\n", "* P[^m]\n  * [ ] <!-- -->\n\n    [^m]: note\n", true],
];
for (const [markdown, written, spread = false] of emptiedTaskBlockRows) {
  test(`an emptied ${spread ? "spread " : "tight "}task before a block keeps its box: ${JSON.stringify(markdown)}`, async () => {
    const engine = await createHeadlessProof();
    const parsed = engine.parseMarkdown(markdown).toJSON() as Json;
    const read = engine.schema.nodeFromJSON(spread ? parsed : tight(parsed));
    const [doc, items, readBack] = emptyTask(read, "X");
    const item = doc.firstChild?.lastChild;
    const sublist = item?.lastChild;
    const task = sublist?.type.name === "bullet_list" ? sublist.firstChild : item;
    expect(task?.attrs.checked).toBe(false);
    expect(task?.attrs.spread).toBe(spread);
    expect(task?.firstChild?.content.size).toBe(0);
    expect(engine.serializeMarkdown(doc)).toBe(written);
    expect(itemTree(engine.parseMarkdown(written))).toEqual(items);
    expect(shape(engine.parseMarkdown(written))).toEqual(shape(readBack));
    await withMarksEditor(
      "",
      ({ handle }) => {
        handle.setDocumentJSON(doc.toJSON());
        expect(handle.getMarkdown()).toBe(written);
      },
      { proofMarks: false }
    );
  });
}

// An item with words whose sublist's first item holds an empty paragraph and then another block: a
// code block, a footnote definition, a quote, a heading, a rule, a table or a typed block, in a
// bullet and in an ordered list. In the tight rows every list is tight, as the editor's Enter and
// Tab make it. A bare marker interrupts no paragraph, so the sub-item's marker written alone on
// the line after the item's words would read back as more of those words, and the sublist would be
// lost: each writer puts a blank line before that marker. A heading is the exception: each writer
// writes it on the sub-item's marker line, as Go does, and needs no blank line. In the spread rows
// the sub-item also holds a paragraph `y` after the block, so it is spread. A blank line after its bare marker would
// end it there, so each writer writes the block on its marker line, as Go does, and a list whose
// item opens with a rule with `-`, since `*` would make that line a rule. Each writer gives the
// exact Markdown `written` builds, and the engine reads it back as the exact tree, block ids left
// out, and spread too in a tight row (a blank line before the marker spreads the item). pmdoc's
// sublist_opening_with_a_block_test.go reads the same bytes back in Go.
const sublistBlocks: readonly (readonly [
  name: string,
  node: string,
  lines: readonly string[],
  writtenLines?: readonly string[],
  next?: string,
])[] = [
  ["code block", "code_block", ["```", "x", "```"]],
  ["footnote definition", "footnote_definition", ["[^n]: note"], undefined, "Q[^n]"],
  ["quote", "blockquote", ["> q"]],
  ["heading", "heading", ["# h"]],
  ["rule", "hr", ["***"]],
  [
    "table",
    "table",
    ["| a | b |", "| --- | --- |", "| c | d |"],
    ["| a | b |", "| - | - |", "| c | d |"],
  ],
  ["callout", "callout", [':::callout{#c1 kind="note" title="T"}', "Body.", ":::"]],
];

/** `node`'s JSON as the rows below compare it: block ids left out, and spread too unless
 *  `withSpread`. */
const exactTree = ({ attrs, content, ...rest }: Json, withSpread: boolean): Json => ({
  ...rest,
  ...(attrs === undefined
    ? {}
    : {
        attrs: Object.fromEntries(
          Object.entries(attrs).filter(
            ([key]) => key !== BLOCK_ID_ATTR && (withSpread || key !== "spread")
          )
        ),
      }),
  ...(content === undefined
    ? {}
    : { content: content.map((child) => exactTree(child, withSpread)) }),
});

for (const spread of [false, true]) {
  for (const ordered of [false, true]) {
    for (const [name, node, lines, writtenLines = lines, next = "Q"] of sublistBlocks) {
      const [parent, second] = ordered ? ["1. ", "2. "] : ["- ", "- "];
      const [proofParent, proofSecond] = ordered ? ["1. ", "2. "] : ["* ", "* "];
      const proofSub = !ordered && spread && node === "hr" ? "- " : proofParent;
      const indent = " ".repeat(parent.length);
      const under = (blockLines: readonly string[]) =>
        blockLines.map((line) => `${indent}${indent}${line}\n`).join("");
      const y = spread ? `\n${indent}${indent}y\n` : "";
      // The input writes the block's first line on the sub-item's marker line, as Go does.
      const markdown = `${parent}P\n${indent}${parent}${lines[0]}\n${under(lines.slice(1))}${y}${second}${next}\n`;
      // A heading goes on the sub-item's marker line in a tight row too: each writer writes an
      // empty first paragraph before a heading as nothing (`writesSecondBlockOnMarkerLine`).
      const onMarkerLine = spread || node === "heading";
      const written = onMarkerLine
        ? `${proofParent}P\n${indent}${proofSub}${writtenLines[0]}\n${under(writtenLines.slice(1))}${y}${proofSecond}${next}\n`
        : `${proofParent}P\n\n${indent}${proofParent.trimEnd()}\n${under(writtenLines)}${proofSecond}${next}\n`;
      test(`an item with words keeps a ${spread ? "spread " : ""}sublist item that opens with a ${name}: ${JSON.stringify(markdown)}`, async () => {
        const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
        const read = engine.parseMarkdown(markdown).toJSON() as Json;
        const doc = engine.schema.nodeFromJSON(spread ? read : tight(read));
        // The input holds the shape: an item with the words `P` whose sublist's first item holds an
        // empty paragraph and then the block, and in a spread row the paragraph `y` after it.
        const item = doc.firstChild?.firstChild;
        expect(item?.content.content.map((block) => block.type.name)).toEqual([
          "paragraph",
          ordered ? "ordered_list" : "bullet_list",
        ]);
        expect(item?.firstChild?.textContent).toBe("P");
        const sub = item?.lastChild?.firstChild;
        expect(sub?.content.content.map((block) => block.type.name)).toEqual(
          spread ? ["paragraph", node, "paragraph"] : ["paragraph", node]
        );
        expect(sub?.firstChild?.content.size).toBe(0);
        expect(sub?.attrs.spread).toBe(spread);
        const want = exactTree(doc.toJSON() as Json, spread);
        // The headless engine's writer, then the live editor's.
        const saved = engine.serializeMarkdown(doc);
        expect(saved).toBe(written);
        expect(exactTree(engine.parseMarkdown(saved).toJSON() as Json, spread)).toEqual(want);
        await withMarksEditor(
          "",
          ({ handle }) => {
            handle.setDocumentJSON(doc.toJSON());
            const live = handle.getMarkdown();
            expect(live).toBe(written);
            expect(exactTree(engine.parseMarkdown(live).toJSON() as Json, spread)).toEqual(want);
          },
          { blockSchema: serverBlockSchema, proofMarks: false }
        );
      });
    }
  }
}

// An item whose content is a heading holds an empty paragraph first, since the schema requires a
// list item to start with a paragraph. Each row is such a tight item, holding a heading of the text
// `x`, a hard break, then the text `a`, `a` between inline HTML tags, or inline HTML that would
// open a block of HTML at the start of a line: in a bullet list, an ordered list, a sublist under
// another item's words, and a list in a quote. Each writer must write it so that it reads back with
// the same items, the same blocks in each, and the same heading. Were the empty paragraph written
// as a bare marker line before the heading, then the blank line remark writes before a setext
// heading, the form of each of these headings, CommonMark would read an empty item that has ended,
// and the heading would read back outside the list; under another item's words, the bare marker
// would read back as more of those words.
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
    const doc = tightRead(engine, markdown);
    await expectWritersKeep(engine, doc);
  });
}

// Each row is an item that holds an empty first paragraph, then a heading. Were that paragraph
// written as a bare marker line before the heading, the marker would interrupt no paragraph under
// another item's words and read back as more of those words, and before a setext heading the blank
// line after it would end the item. In the last row a task item's words `t` are deleted, so the
// task holds an empty paragraph, then its heading; it must reopen as the task, its first paragraph
// holding the empty comment its writing puts on the box's line, and holding the same heading.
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
    const read = tightRead(engine, markdown);
    if (emptied === undefined) {
      await expectWritersKeep(engine, read);
      return;
    }
    const [doc, items, readBack] = emptyTask(read, emptied);
    await expectWritersKeep(engine, doc, items, readBack);
  });
}

// A task whose first paragraph is empty is written with its box and an empty inline comment on its
// marker's line, checked or not, and the blocks after that paragraph on the lines after it, as the
// Go renderer writes it: no Markdown reads a box before a line break or before another block's
// first line as a task, and every reader reads the box before the comment as the task, its first
// paragraph holding the comment. The first nine rows put each block of the planning capture after
// the emptied paragraph, and the tenth no block. In the next two the block is a list that cannot
// interrupt the comment's paragraph, an ordered list starting at 2 and a list whose first item is a
// bare marker, so it stands after a blank line; without that line it would read back as more of
// the paragraph, or as its setext underline. In the last the list's first item is a task of the
// other state emptied too, which writes its own box and comment. Each writer's writing reads back
// as the task with its checked state, its blocks with their words and marks, and a first paragraph
// holding exactly the comment, block ids and spread left out, and that reading is written as the
// same bytes again.
const COMMENT: DocumentJSON = html("<!-- -->");

/** The first block `markdown` reads as, tight. */
function blockOf(engine: HeadlessProofEditor, markdown: string): DocumentJSON {
  const block = tight(engine.parseMarkdown(markdown).toJSON() as Json).content?.[0];
  if (block === undefined) throw new Error(`${JSON.stringify(markdown)} reads as no block`);
  return block as DocumentJSON;
}

/** A tight list whose one item is a task of `checked` holding a paragraph of `first`, then `blocks`. */
function taskList(
  checked: boolean,
  first: readonly DocumentJSON[],
  blocks: readonly DocumentJSON[]
): DocumentJSON {
  return {
    type: "bullet_list",
    attrs: { spread: false },
    content: [
      {
        type: "list_item",
        attrs: { checked, spread: false },
        content: [paragraph(...first), ...blocks],
      },
    ],
  };
}

type CommentRowBlocks = (
  engine: HeadlessProofEditor,
  checked: boolean,
  first: readonly DocumentJSON[]
) => DocumentJSON[];
const blockAfter =
  (markdown: string): CommentRowBlocks =>
  (engine) => [blockOf(engine, markdown)];
// `written` writes the task's box mark as {box}, and the nested task's as {other}.
const commentRows: readonly (readonly [name: string, blocks: CommentRowBlocks, written: string])[] =
  [
    [
      "a heading",
      blockAfter("# Heading **CHARLIE**\n"),
      "* [{box}] <!-- -->\n  # Heading **CHARLIE**\n",
    ],
    ["a bullet list", blockAfter("- nested CHARLIE\n"), "* [{box}] <!-- -->\n  * nested CHARLIE\n"],
    [
      "an ordered list",
      blockAfter("1. nested CHARLIE\n"),
      "* [{box}] <!-- -->\n  1. nested CHARLIE\n",
    ],
    [
      "a quote",
      blockAfter("> quoted **CHARLIE**\n"),
      "* [{box}] <!-- -->\n  > quoted **CHARLIE**\n",
    ],
    [
      "a table",
      blockAfter("| a | b |\n| --- | --- |\n| CHARLIE | d |\n"),
      "* [{box}] <!-- -->\n  | a       | b |\n  | ------- | - |\n  | CHARLIE | d |\n",
    ],
    [
      "a code block",
      blockAfter("```\ncode CHARLIE\n```\n"),
      "* [{box}] <!-- -->\n  ```\n  code CHARLIE\n  ```\n",
    ],
    ["a rule", blockAfter("***\n"), "* [{box}] <!-- -->\n  ***\n"],
    [
      "a callout",
      blockAfter(':::callout{#c1 kind="note" title="T"}\nCHARLIE\n:::\n'),
      '* [{box}] <!-- -->\n  :::callout{#c1 kind="note" title="T"}\n  CHARLIE\n  :::\n',
    ],
    [
      "a footnote definition",
      blockAfter("[^1]: note CHARLIE\n"),
      "* [{box}] <!-- -->\n  [^1]: note CHARLIE\n",
    ],
    ["no block", () => [], "* [{box}] <!-- -->\n"],
    [
      "an ordered list starting at 2",
      blockAfter("2. nested CHARLIE\n"),
      "* [{box}] <!-- -->\n\n  2. nested CHARLIE\n",
    ],
    [
      "a list whose first item is a bare marker",
      blockAfter("-\n- nested CHARLIE\n"),
      "* [{box}] <!-- -->\n\n  *\n  * nested CHARLIE\n",
    ],
    [
      "a list whose first item is an emptied task",
      (engine, checked, first) => [taskList(!checked, first, [blockOf(engine, "# h\n")])],
      "* [{box}] <!-- -->\n  * [{other}] <!-- -->\n    # h\n",
    ],
  ];
for (const [name, blocks, written] of commentRows) {
  for (const checked of [false, true]) {
    test(`an emptied task writes its box and an empty comment on its marker's line: ${name}, checked ${checked}`, async () => {
      const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
      const [box, other] = checked ? ["x", " "] : [" ", "x"];
      const want = written.replaceAll("{box}", box).replaceAll("{other}", other);
      const tree = (first: readonly DocumentJSON[]) =>
        engine.schema.nodeFromJSON({
          type: "doc",
          content: [taskList(checked, first, blocks(engine, checked, first))],
        });
      const doc = tree([]);
      const read = exactTree(tree([COMMENT]).toJSON() as Json, false);
      const expectWriting = (writer: string, markdown: string) => {
        expect(markdown, `${writer}'s writing`).toBe(want);
        const reopened = engine.parseMarkdown(markdown);
        expect(
          exactTree(reopened.toJSON() as Json, false),
          `${writer}'s writing read back`
        ).toEqual(read);
        return reopened;
      };
      const reopened = expectWriting("the headless writer", engine.serializeMarkdown(doc));
      expect(engine.serializeMarkdown(reopened), "the headless writer's second writing").toBe(want);
      await withMarksEditor(
        "",
        ({ handle }) => {
          handle.setDocumentJSON(doc.toJSON());
          expectWriting("the live writer", handle.getMarkdown());
          handle.setMarkdown(want);
          expect(handle.getMarkdown(), "the live writer's second writing").toBe(want);
        },
        { blockSchema: serverBlockSchema, proofMarks: false }
      );
    });
  }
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
    const read = engine.parseMarkdown(markdown);
    const saved = engine.serializeMarkdown(read);
    expect(shape(engine.parseMarkdown(saved))).toEqual(shape(read));
    await withMarksEditor(
      markdown,
      ({ handle }) => {
        expect(shape(engine.parseMarkdown(handle.getMarkdown()))).toEqual(shape(read));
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
