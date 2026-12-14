import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import { Transform } from "@milkdown/kit/prose/transform";

import type { DocumentJSON } from "../src/document-json";
import { BLOCK_ID_ATTR, createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { serverBlockSchema } from "./block-schema-fixture";
import { type MarksEditor, press, typeText, withMarksEditor } from "./marks-editor";
import { placeCaret } from "./paste";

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
 *  first, and the item tree that document must reopen with. */
function emptyTask(doc: ProseMirrorNode, words: string): readonly [ProseMirrorNode, Item[]] {
  let at = -1;
  doc.descendants((node, pos) => {
    if (node.isText && node.text === words) at = pos;
  });
  const item = doc.resolve(at).before(-1);
  const emptied = new Transform(doc).delete(at, at + words.length).doc;
  // No Markdown reads an empty task before a block other than a paragraph back as a task, so the
  // item reopens as a plain item.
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

// An emptied task followed by a code block, a quote or a footnote definition is written as a plain
// item (`isEmptiedTaskBeforeBlock` in src/empty-list-paragraph.ts), as the Go renderer writes such
// a task: remark's task writer would put the task's box at the start of the line after the bare
// marker, and both readers would read the box and the block outside the item. No Markdown reads
// such an empty task back as a task, so the engine must read each writing back as a plain item
// that holds the task's empty paragraph and then its block, the code with its text.
// The first six rows are tight documents: three tasks as a task list's second item, written as a
// bare marker with the block on the line after it, and three as the first sub-item under words,
// written so after a blank line, since a bare marker interrupts no paragraph. The last three rows
// leave the nested task spread: each writer writes its block on the sub-item's marker line, as it
// writes a plain spread first sub-item under words (`withSpreadSubItemsOnMarkerLine`). Each writer
// gives the exact bytes `written`.
const emptiedTaskBlockRows: readonly (readonly [
  markdown: string,
  written: string,
  spread?: boolean,
])[] = [
  ["- [ ] A\n- [ ] X\n  ```\n  x\n  ```\n", "* [ ] A\n*\n  ```\n  x\n  ```\n"],
  ["- [ ] B\n- [ ] X\n  > q\n", "* [ ] B\n*\n  > q\n"],
  ["- [ ] C[^n]\n- [ ] X\n  [^n]: note\n", "* [ ] C[^n]\n*\n  [^n]: note\n"],
  ["- P\n  - [ ] X\n    ```\n    x\n    ```\n", "* P\n\n  *\n    ```\n    x\n    ```\n"],
  ["- P\n  - [ ] X\n    > q\n", "* P\n\n  *\n    > q\n"],
  ["- P[^m]\n  - [ ] X\n    [^m]: note\n", "* P[^m]\n\n  *\n    [^m]: note\n"],
  ["- P\n  - [ ] X\n\n    ```\n    x\n    ```\n", "* P\n  * ```\n    x\n    ```\n", true],
  ["- P\n  - [ ] X\n\n    > q\n", "* P\n  * > q\n", true],
  ["- P[^m]\n  - [ ] X\n\n    [^m]: note\n", "* P[^m]\n  * [^m]: note\n", true],
];
for (const [markdown, written, spread = false] of emptiedTaskBlockRows) {
  test(`an emptied ${spread ? "spread " : "tight "}task before a block is written as a plain item: ${JSON.stringify(markdown)}`, async () => {
    const engine = await createHeadlessProof();
    const parsed = engine.parseMarkdown(markdown).toJSON() as Json;
    const read = engine.schema.nodeFromJSON(spread ? parsed : tight(parsed));
    const [doc, items] = emptyTask(read, "X");
    const item = doc.firstChild?.lastChild;
    const sublist = item?.lastChild;
    const task = sublist?.type.name === "bullet_list" ? sublist.firstChild : item;
    expect(task?.attrs.checked).toBe(false);
    expect(task?.attrs.spread).toBe(spread);
    expect(task?.firstChild?.content.size).toBe(0);
    expect(engine.serializeMarkdown(doc)).toBe(written);
    await withMarksEditor(
      "",
      ({ handle }) => {
        handle.setDocumentJSON(doc.toJSON());
        expect(handle.getMarkdown()).toBe(written);
      },
      { proofMarks: false }
    );
    const reopened = engine.parseMarkdown(written);
    expect(shape(reopened)).toEqual(shape(doc));
    expect(itemTree(reopened)).toEqual(items);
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

// An item's empty first paragraph is written as nothing unless a paragraph with words follows it.
// Each of these items round-trips through both writers, and must keep doing so: words then a
// heading, an empty item alone, over a sublist or over a code block, words then a code block, and
// items with words beside each other and beside an empty item.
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
// task holds an empty paragraph, then its heading; no Markdown reads such an empty task back as a
// task, so it must reopen as a plain item holding the same heading.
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

// The exact-tree rows: states of packages/envoy/internal/dispatch/pmdoc/gen/editor-states.ts,
// each a seed and one edit a person makes in the live editor, which compare-writers.ts beside it
// writes with three writers (Go's renderer, the headless engine and the live editor), where a
// bare marker line, the line after a block or a paragraph's end decides how Markdown reads back.
// Each row writes the state with the live editor's writer and with the headless engine's, and
// each writing must read back as the tree the editor shows, as Markdown can
// hold it (`heldByMarkdown`), with no rule or code block that a misread line would make. Spread is
// left out but in two kinds of row, where each writing must read back with the spread both readers
// read Go's writing of the state with: an item that holds `y` after a quote or a sublist reads
// back spread (but for one quoted row, below), since the blank line before `y` keeps it out of the
// paragraph before it; an item that holds a table or a code block reads back spread where the
// state's item is spread, and tight where it is tight, but where a blank line keeps the block after
// a table out of its rows, which spreads it. The rows of Enter at the end of Zed, which would end
// the new item at its bare marker, and the rows of a table or a code block, which would put a bare
// marker or a row's text on the line right after a table's last row or end the item at its marker,
// give the exact Markdown both writers write.

/** A node as the exact-tree rows compare it: its type, an ordered list's `order`, a list item's
 *  `checked` and a code block's `language` where set, a text's text, and its children in order. */
interface ExactShape {
  readonly type: string;
  readonly order?: unknown;
  readonly level?: unknown;
  readonly checked?: unknown;
  readonly language?: unknown;
  readonly text?: string;
  readonly content?: readonly ExactShape[];
}

function shapeOf(node: ProseMirrorNode): ExactShape {
  const type = node.type.name;
  const { attrs } = node;
  return {
    type,
    ...(type === "ordered_list" ? { order: attrs.order } : {}),
    ...(type === "heading" ? { level: attrs.level } : {}),
    ...(type === "list_item" && attrs.checked != null ? { checked: attrs.checked } : {}),
    ...(type === "code_block" && attrs.language ? { language: attrs.language } : {}),
    ...(node.text === undefined ? {} : { text: node.text }),
    ...(node.childCount === 0 ? {} : { content: node.content.content.map(shapeOf) }),
  };
}

/** `shape` as Markdown holds it: the tree a writing of it reads back as, where that tree keeps
 *  every paragraph. A paragraph loses its final run of hard breaks, since no Markdown holds one at
 *  a paragraph's end, and then the whitespace at its last text's end (a line feed typed as text),
 *  which CommonMark takes off. A row whose state holds a paragraph no Markdown keeps gives the
 *  tree its writing reads back as itself (`read`). */
function heldByMarkdown(shape: ExactShape): ExactShape {
  const { content, ...rest } = shape;
  if (content === undefined) return shape;
  let held = content.map(heldByMarkdown);
  if (shape.type === "paragraph") {
    while (held.at(-1)?.type === "hardbreak") held = held.slice(0, -1);
    const last = held.at(-1);
    if (last?.text !== undefined) {
      const text = last.text.replace(/\s+$/u, "");
      held = text === "" ? held.slice(0, -1) : [...held.slice(0, -1), { ...last, text }];
    }
  }
  return held.length === 0 ? rest : { ...rest, content: held };
}

/** How many nodes of type `type` `doc` holds. */
function countOf(doc: ProseMirrorNode, type: string): number {
  let count = 0;
  doc.descendants((node) => {
    if (node.type.name === type) count++;
  });
  return count;
}

/** The `spread` of each list item of `doc` that holds a block `holds` takes, in document order. */
function spreadsOfItemsHolding(
  doc: ProseMirrorNode,
  holds: (block: ProseMirrorNode) => boolean
): unknown[] {
  const spreads: unknown[] = [];
  doc.descendants((node) => {
    if (node.type.name === "list_item" && node.content.content.some(holds))
      spreads.push(node.attrs.spread);
  });
  return spreads;
}

/** Where `word` starts in the first text of `doc` that holds it. */
function wordAt(doc: ProseMirrorNode, word: string): number {
  let at = -1;
  doc.descendants((node, pos) => {
    if (at < 0 && node.text?.includes(word)) at = pos + node.text.indexOf(word);
    return at < 0;
  });
  if (at < 0) throw new Error(`no ${JSON.stringify(word)} in the document`);
  return at;
}

/** Every list and list item made tight, in one transaction. */
function tightenEveryList(view: MarksEditor["view"]): void {
  const { tr } = view.state;
  view.state.doc.descendants((node, pos) => {
    if ("spread" in node.attrs && node.attrs.spread !== false)
      tr.setNodeMarkup(pos, undefined, { ...node.attrs, spread: false });
  });
  view.dispatch(tr);
}

/** Enter with the caret at the start of `word`, or at its end where `atEnd`. */
const enterAt =
  (word: string, atEnd: boolean) =>
  ({ view }: MarksEditor) => {
    placeCaret(view, wordAt(view.state.doc, word) + (atEnd ? word.length : 0));
    view.dom.focus();
    press(view, "Enter", { keyCode: 13 });
  };

/** Shift+Enter `times` times at the end of `word`, or in its place once it is deleted (`empty`),
 *  once the `deleteAfter` characters after the caret are deleted. */
const shiftEnterAt =
  (word: string, times: number, { empty = false, deleteAfter = 0 } = {}) =>
  ({ view }: MarksEditor) => {
    let at = wordAt(view.state.doc, word);
    if (empty) view.dispatch(view.state.tr.delete(at, at + word.length));
    else at += word.length;
    if (deleteAfter > 0) view.dispatch(view.state.tr.delete(at, at + deleteAfter));
    placeCaret(view, at);
    view.dom.focus();
    for (let n = 0; n < times; n++) press(view, "Enter", { keyCode: 13, shiftKey: true });
  };

/** `text` typed as one text at the end of `word`. */
const typeAfter =
  (word: string, text: string) =>
  ({ view }: MarksEditor) => {
    placeCaret(view, wordAt(view.state.doc, word) + word.length);
    typeText(view, text);
  };

/** `text` typed as one text in the empty first paragraph of the list item `levels` items out from
 *  `word`'s paragraph, then Shift+Enter where `lineBreak`. */
const typeInOuterItem =
  (word: string, levels: number, text: string, lineBreak = false) =>
  ({ view }: MarksEditor) => {
    const $word = view.state.doc.resolve(wordAt(view.state.doc, word));
    let depth = $word.depth;
    for (let items = 0; depth > 0; depth--)
      if ($word.node(depth).type.name === "list_item" && ++items === levels) break;
    placeCaret(view, $word.start(depth) + 1);
    view.dom.focus();
    typeText(view, text);
    if (lineBreak) press(view, "Enter", { keyCode: 13, shiftKey: true });
  };

/** `word` deleted in one transaction, then, where `tighten`, every list made tight in another. */
const deleteWord =
  (word: string, tighten: boolean) =>
  ({ view }: MarksEditor) => {
    const at = wordAt(view.state.doc, word);
    view.dispatch(view.state.tr.delete(at, at + word.length));
    if (tighten) tightenEveryList(view);
  };

/** Each of `words` deleted in turn, each in one transaction, the lists' spread left as it is. */
const deleteWords =
  (...words: string[]) =>
  (editor: MarksEditor) => {
    for (const word of words) deleteWord(word, false)(editor);
  };

/** The seed as it reads, with every list made tight where `tighten`. */
const asSeeded =
  (tighten: boolean) =>
  ({ view }: MarksEditor) => {
    if (tighten) tightenEveryList(view);
  };

/** `markdown` inside a quote: `> ` before each line, and `>` for an empty one. */
const quoted = (markdown: string): string =>
  markdown
    .split("\n")
    .map((line, index, lines) =>
      index === lines.length - 1 && line === "" ? "" : line === "" ? ">" : `> ${line}`
    )
    .join("\n");

interface ExactTreeRow {
  /** The state the row makes. */
  readonly state: string;
  readonly seed: string;
  readonly make: (editor: MarksEditor) => void;
  /** The exact Markdown both writers write, where the row holds it. */
  readonly written?: string;
  /** The tree each writing reads back as, where it is not `heldByMarkdown` of the state. */
  readonly read?: ExactShape;
  /** The `spread` the one list item holding a block `holds` takes reads back with. */
  readonly spread?: {
    readonly holds: (block: ProseMirrorNode) => boolean;
    readonly value: boolean;
  };
}

const exactTreeRows: ExactTreeRow[] = [];
/** Adds the row of `seed`, and the row of `seed` inside a quote. */
function addWithQuote(row: ExactTreeRow): void {
  exactTreeRows.push(row, {
    ...row,
    seed: quoted(row.seed),
    written: row.written === undefined ? undefined : quoted(row.written),
    read:
      row.read === undefined
        ? undefined
        : { type: "doc", content: [{ type: "blockquote", content: row.read.content }] },
  });
}

for (const seed of [
  "- Alpha\n- - Bravo\n",
  "- Alpha\n- - - Bravo\n",
  "- Alpha\n- - - - Bravo\n",
  "- One\n\n* Alpha\n* - - Bravo\n",
  "- One\n\n* Alpha\n* - - - Bravo\n",
  "1. Alpha\n2. - - - Bravo\n",
  "- [ ] Alpha\n- - - Bravo\n",
])
  addWithQuote({ state: "Enter before Bravo", seed, make: enterAt("Bravo", false) });
addWithQuote({
  state: "Zed and a line break at the start of the outer item of the Bravo line",
  seed: "- Alpha\n- - Bravo\n",
  make: typeInOuterItem("Bravo", 2, "Zed", true),
});

const holdsTableOrCode = (block: ProseMirrorNode) =>
  block.type.name === "table" || block.type.name === "code_block";
// The seeds X is deleted from; a seed whose item holds a table gives the bytes of its spread row
// and of its tight one.
const deletedXRows: readonly (readonly [seed: string, written?: string, tightWritten?: string])[] =
  [
    ["- P\n  - - X\n"],
    ["- P\n  - - - X\n"],
    ["- P\n\n  - 2. X\n"],
    ["- 2. X\n"],
    ["- P\n\n  - 2. BX\n"],
    [
      "- | a |\n  | - |\n  | b |\n\n  * - X\n",
      "*\n  | a |\n  | - |\n  | b |\n\n  *\n    *\n",
      "*\n  | a |\n  | - |\n  | b |\n  * *\n",
    ],
    [
      "- | a |\n  | - |\n  | b |\n\n  1. - X\n",
      "*\n  | a |\n  | - |\n  | b |\n\n  1.\n     *\n",
      "*\n  | a |\n  | - |\n  | b |\n  1. *\n",
    ],
  ];
for (const [seed, written, tightWritten] of deletedXRows) {
  const spread = (value: boolean) =>
    written === undefined ? undefined : { holds: holdsTableOrCode, value };
  addWithQuote({
    state: "X deleted",
    seed,
    make: deleteWord("X", false),
    written,
    spread: spread(true),
  });
  if (seed.includes("\n\n"))
    exactTreeRows.push({
      state: "X deleted, every list made tight",
      seed,
      make: deleteWord("X", true),
      written: tightWritten,
      spread: spread(false),
    });
}

for (const [state, seed, written, tightWritten] of [
  [
    "an item whose empty first paragraph is followed by a table and then a list",
    "- | a |\n  | - |\n  | b |\n\n  - c\n",
    "*\n  | a |\n  | - |\n  | b |\n\n  * c\n",
    "*\n  | a |\n  | - |\n  | b |\n  * c\n",
  ],
  [
    "an item whose empty first paragraph is followed by a fenced code block and then a list",
    "- ```\n  x\n  ```\n\n  - c\n",
    "*\n  ```\n  x\n  ```\n\n  * c\n",
    "*\n  ```\n  x\n  ```\n  * c\n",
  ],
] as const) {
  addWithQuote({
    state: `${state}, spread`,
    seed,
    make: asSeeded(false),
    written,
    spread: { holds: holdsTableOrCode, value: true },
  });
  addWithQuote({
    state: `${state}, tight`,
    seed,
    make: asSeeded(true),
    written: tightWritten,
    spread: { holds: holdsTableOrCode, value: false },
  });
}

// A tight item holding words, a table and then a block whose first line, on the line right after
// the table's last row, would read back as one more row of it, or which Go's reader refuses there:
// a paragraph, a table, an ordered sublist starting past 1, and a sublist whose only item is
// empty, bullet and ordered. Each writer puts a blank line between the table and that block, and
// the item then reads back spread, as both readers read Go's writing of it. In the last row the
// sublist's first item holds an empty paragraph and then a code block: its fence opens on the
// item's marker line, right after the table, which interrupts the table, and the item stays tight.
for (const [state, seed, make, written, spread] of [
  [
    "a table and then a paragraph in a tight item",
    "- P\n  | a |\n  | - |\n  | b |\n\n  y\n",
    asSeeded(true),
    "* P\n  | a |\n  | - |\n  | b |\n\n  y\n",
    true,
  ],
  [
    "a table and then a table in a tight item",
    "- P\n  | a |\n  | - |\n  | b |\n\n  | t |\n  | - |\n  | u |\n",
    asSeeded(true),
    "* P\n  | a |\n  | - |\n  | b |\n\n  | t |\n  | - |\n  | u |\n",
    true,
  ],
  [
    "a table and then an ordered sublist starting at 2 in a tight item",
    "- P\n  | a |\n  | - |\n  | b |\n\n  2. w\n",
    asSeeded(true),
    "* P\n  | a |\n  | - |\n  | b |\n\n  2. w\n",
    true,
  ],
  [
    "Z deleted from a tight item's bullet sublist right after a table, its only item",
    "- P\n  | a |\n  | - |\n  | b |\n\n  - Z\n",
    deleteWord("Z", true),
    "* P\n  | a |\n  | - |\n  | b |\n\n  *\n",
    true,
  ],
  [
    "Z deleted from a tight item's ordered sublist right after a table, its only item",
    "- P\n  | a |\n  | - |\n  | b |\n\n  1. Z\n",
    deleteWord("Z", true),
    "* P\n  | a |\n  | - |\n  | b |\n\n  1.\n",
    true,
  ],
  [
    "Z deleted before a code block in a sub-item right after a table in a tight item",
    "- P\n  | a |\n  | - |\n  | b |\n\n  - Z\n    ```\n    d\n    ```\n",
    deleteWord("Z", true),
    "* P\n  | a |\n  | - |\n  | b |\n  * ```\n    d\n    ```\n",
    false,
  ],
] as const)
  addWithQuote({
    state,
    seed,
    make,
    written,
    spread: { holds: (block) => block.type.name === "table", value: spread },
  });

/** `seed`, read with every list tight, with Z replaced by hard break nodes, each soft where
 *  `inline` says so. Both writers must write `written`, which must read back as that tree as
 *  Markdown holds it, and writing must leave the live editor's document as it was. */
async function expectBreaksInPlaceOfZ(
  seed: string,
  inline: readonly boolean[],
  written: string
): Promise<void> {
  const engine = await createHeadlessProof();
  const read = tightRead(engine, seed);
  const at = wordAt(read, "Z");
  const doc = new Transform(read).replaceWith(
    at,
    at + 1,
    inline.map((isInline) => engine.schema.nodes.hardbreak.create({ isInline }))
  ).doc;
  const expected = heldByMarkdown(shapeOf(doc));
  const check = (saved: string) => {
    expect(saved).toBe(written);
    const reopened = engine.parseMarkdown(saved);
    expect(shapeOf(reopened)).toEqual(expected);
  };
  check(engine.serializeMarkdown(doc));
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setDocumentJSON(doc.toJSON());
      check(handle.getMarkdown());
      expect(shapeOf(view.state.doc)).toEqual(shapeOf(doc));
    },
    { proofMarks: false }
  );
}

// An item whose first paragraph holds hard breaks alone, soft (`isInline`) or not, in any order,
// over a sublist that opens with an empty item. Both writers write that paragraph as nothing, as
// Go does: the item writer empties it, since Milkdown writes a soft break before a paragraph's
// last break as a line ending. Right after a table, only the table-adjacent marker-line rule can
// keep the item's bare marker off the line after the table's last row. Under words, the bare
// marker cannot interrupt them, so a blank line stands before it.
for (const [name, inline] of [
  ["a soft break", [true]],
  ["hard breaks ending in a soft break", [false, false, true]],
  ["a soft break then a hard break", [true, false]],
] as const) {
  const seed = "- P\n  | a |\n  | - |\n  | b |\n\n  - Z\n\n    -\n    - Kid\n";
  const written = "* P\n  | a |\n  | - |\n  | b |\n  * *\n    * Kid\n";
  for (const inQuote of [false, true]) {
    test(`a table then an item opening with ${name} and a sublist ${inQuote ? "in a quote" : "at the top level"}`, async () => {
      await expectBreaksInPlaceOfZ(
        inQuote ? quoted(seed) : seed,
        inline,
        inQuote ? quoted(written) : written
      );
    });
  }
}

test("words then an item opening with a soft break then a hard break and a sublist", async () => {
  await expectBreaksInPlaceOfZ(
    "- P\n  - Z\n\n    -\n    - Kid\n",
    [true, false],
    "* P\n\n  *\n    *\n    * Kid\n"
  );
});

// A heading's final breaks must not make the default join spread a tight item: the root handler's
// pass takes them off before any block is written, so the heading is written ATX and opens right
// after the paragraph. A spread item keeps its blank line.
for (const level of [1, 2]) {
  for (const spread of [false, true]) {
    test(`a paragraph then a level-${level} heading ending in two breaks keeps its item ${spread ? "spread" : "tight"}`, async () => {
      const engine = await createHeadlessProof();
      const written = `* P\n${spread ? "\n" : ""}  ${"#".repeat(level)} Zed\n`;
      const read = engine.parseMarkdown(written);
      const hardbreak = engine.schema.nodes.hardbreak;
      const doc = new Transform(read).insert(wordAt(read, "Zed") + 3, [
        hardbreak.create({ isInline: false }),
        hardbreak.create({ isInline: false }),
      ]).doc;
      const check = (markdown: string) => {
        expect(markdown).toBe(written);
        const reopened = engine.parseMarkdown(markdown);
        expect(reopened.firstChild?.firstChild?.attrs.spread).toBe(spread);
      };
      check(engine.serializeMarkdown(doc));
      await withMarksEditor(
        "",
        ({ handle }) => {
          handle.setDocumentJSON(doc.toJSON());
          check(handle.getMarkdown());
        },
        { proofMarks: false }
      );
    });
  }
}

// The join rule reads a heading after the root handler's pass takes its final hard breaks off:
// an empty heading has no children in Milkdown's mdast, and a heading with no remaining line
// ending is written ATX. Neither needs a blank line after a table or a quote in a tight item.
for (const [container, block, writtenBlock] of [
  ["table", "  | a |\n  | :- |\n  | b |", "  | a  |\n  | :- |\n  | b  |"],
  ["quote", "  > q", "  > q"],
] as const) {
  for (const empty of [true, false]) {
    const heading = empty ? "an empty heading" : "a heading ending in two hard breaks";
    for (const writer of ["headless", "live"]) {
      test(`a ${container} then ${heading} in a tight item: ${writer}`, async () => {
        const engine = await createHeadlessProof();
        const read = tightRead(engine, `- P\n${block}\n  #${empty ? "" : " Zed"}\n`);
        const hardbreak = engine.schema.nodes.hardbreak;
        const doc = empty
          ? read
          : new Transform(read).insert(wordAt(read, "Zed") + "Zed".length, [
              hardbreak.create({ isInline: false }),
              hardbreak.create({ isInline: false }),
            ]).doc;
        const expectWriting = (saved: string) => {
          expect(saved).toBe(`* P\n${writtenBlock}\n  #${empty ? "" : " Zed"}\n`);
          expect(shape(engine.parseMarkdown(saved))).toEqual(shape(read));
        };
        if (writer === "headless") {
          expectWriting(engine.serializeMarkdown(doc));
        } else {
          await withMarksEditor(
            "",
            ({ handle, view }) => {
              handle.setDocumentJSON(doc.toJSON());
              expectWriting(handle.getMarkdown());
              expect(shape(view.state.doc)).toEqual(shape(doc));
            },
            { proofMarks: false }
          );
        }
      });
    }
  }
}

// In a quote, both readers read the item that holds x, the sublist and y tight, from Go's writing
// as from this writer's, though a blank line stands between the sublist and y: that row takes the
// reading Go's writing gets (`quotedSpread`).
const holdsY = (block: ProseMirrorNode) =>
  block.type.name === "paragraph" && block.textContent === "y";
const yRows: readonly (readonly [state: string, seed: string, quotedSpread?: boolean])[] = [
  [
    "a quote and then y in a tight sub-item whose first paragraph is empty",
    "- P\n  - > q\n\n    y\n  - b\n- Q\n",
  ],
  [
    "a quote and then y in a tight ordered sub-item whose first paragraph is empty",
    "- P\n  1. > q\n\n     y\n  2. b\n- Q\n",
  ],
  [
    "a quote and then y in a tight sub-item of an ordered item, whose first paragraph is empty",
    "1. P\n   - > q\n\n     y\n   - b\n2. Q\n",
  ],
  [
    "a quote and then y in a tight ordered sub-item of an ordered item, whose first paragraph is empty",
    "1. P\n   1. > q\n\n      y\n   2. b\n2. Q\n",
  ],
  ["a quote and then y in a tight item whose first paragraph holds words", "- x\n  > q\n\n  y\n"],
  [
    "a sublist whose last item holds a, then y, in a tight item that holds x",
    "- x\n  - a\n\n  y\n",
    false,
  ],
];
for (const [state, seed, quotedSpread = true] of yRows)
  exactTreeRows.push(
    { state, seed, make: asSeeded(true), spread: { holds: holdsY, value: true } },
    {
      state,
      seed: quoted(seed),
      make: asSeeded(true),
      spread: { holds: holdsY, value: quotedSpread },
    }
  );

// A spread item holding a sublist and then `y` or a code block: the sublist's only word deleted,
// and then, but in the last row, the word of the item that holds the sublist (`P`, or `Q` a level
// down). The sublist ends in an empty item, which both writers write as its marker alone, with the
// item's next block on the line right after it: a blank line there would end the item for
// goldmark, whose block parser Go's reader keeps, and Go's reader refuses it. On the next line the
// block reads back after the sublist, in the item.
for (const [seed, words, written] of [
  ["- P\n\n  - k\n\n  y\n", ["k", "P"], "*\n  *\n  y\n"],
  ["- P\n\n  - k\n\n  ```\n  c\n  ```\n", ["k", "P"], "*\n  *\n  ```\n  c\n  ```\n"],
  ["- P\n\n  - Q\n\n    - k\n\n    y\n", ["k", "Q"], "* P\n\n  *\n    *\n    y\n"],
  ["- w\n\n  - k\n\n  y\n", ["k"], "* w\n\n  *\n  y\n"],
] as const)
  addWithQuote({
    state: `${words.join(", then ")} deleted, leaving a sublist that ends in an empty item before the item's next block`,
    seed,
    make: deleteWords(...words),
    written,
  });

// A second Shift+Enter in a row makes a new paragraph, and an empty paragraph outside a list item
// is written as nothing, so these rows read back without it.
for (const times of [1, 2, 3])
  exactTreeRows.push({
    state: `Shift+Enter ×${times} at the end of Zed`,
    seed: "Zed\n",
    make: shiftEnterAt("Zed", times),
    read: {
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text: "Zed" }] }],
    },
  });
for (const seed of ["- Alpha\n- Zed\n", "> Zed\n"])
  exactTreeRows.push({
    state: "Shift+Enter at the end of Zed",
    seed,
    make: shiftEnterAt("Zed", 1),
  });
for (const times of [1, 2])
  exactTreeRows.push({
    state: `X deleted, then Shift+Enter ×${times} in its empty paragraph`,
    seed: "A\n\nX\n\nB\n",
    make: shiftEnterAt("X", times, { empty: true }),
    read: {
      type: "doc",
      content: [
        { type: "paragraph", content: [{ type: "text", text: "A" }] },
        { type: "paragraph", content: [{ type: "text", text: "B" }] },
      ],
    },
  });
exactTreeRows.push({
  state: "the space deleted, then Shift+Enter between Zed and More",
  seed: "Zed More\n",
  make: shiftEnterAt("Zed", 1, { deleteAfter: 1 }),
});

for (const seed of [
  "> Zed\n>\n> More\n",
  "> Zed\n\nOutside\n",
  "> - Alpha\n> - Zed\n\nOutside\n",
  "> - Zed\n> - Bravo\n",
  "- Zed\n- Bravo\n",
])
  exactTreeRows.push({
    state: "a line feed typed at the end of Zed",
    seed,
    make: typeAfter("Zed", "\n"),
  });
for (const [seed, levels] of [
  ["> - Alpha\n> - - Bravo\n> - Charlie\n", 2],
  ["- Alpha\n- - Bravo\n- Charlie\n", 2],
  ["> - Alpha\n> - - - Bravo\n", 3],
] as const)
  exactTreeRows.push({
    state: '"Zed\\n" typed as one text at the start of the outer item of the Bravo line',
    seed,
    make: typeInOuterItem("Bravo", levels, "Zed\n"),
  });

for (const [seed, written] of [
  ["- Zed\n\n  -\n", "* Zed\n*\n  *\n"],
  ["- Zed\n\n  2. Kid\n", "* Zed\n*\n  2. Kid\n"],
  ["- One\n\n* Zed\n\n  -\n", "* One\n\n- Zed\n-\n  *\n"],
])
  addWithQuote({ state: "Enter at the end of Zed", seed, make: enterAt("Zed", true), written });

for (const { state, seed, make, written, spread, read } of exactTreeRows) {
  test(`what the editor shows reads back: ${state}: ${JSON.stringify(seed)}`, async () => {
    const engine = await createHeadlessProof();
    await withMarksEditor(
      seed,
      (editor) => {
        make(editor);
        const shown = editor.view.state.doc;
        const want = read ?? heldByMarkdown(shapeOf(shown));
        // The live editor's writer, then the headless engine's.
        for (const saved of [
          editor.handle.getMarkdown(),
          engine.serializeMarkdown(engine.schema.nodeFromJSON(shown.toJSON())),
        ]) {
          const reopened = engine.parseMarkdown(saved);
          for (const type of ["hr", "code_block"])
            expect(countOf(reopened, type)).toBeLessThanOrEqual(countOf(shown, type));
          expect(shapeOf(reopened)).toEqual(want);
          if (spread !== undefined)
            expect(spreadsOfItemsHolding(reopened, spread.holds)).toEqual([spread.value]);
          if (written !== undefined) expect(saved).toBe(written);
        }
      },
      { proofMarks: false }
    );
  });
}

// A bare marker loses the empty paragraph before After. An empty link and a blank line keep the
// two paragraphs separate, and that blank line reads the item back spread, so each writer writes
// it spread and a second writing of the reading gives the same bytes; a task keeps its box before
// the link, and each later paragraph of the item's leading run of empty paragraphs is an empty
// link of its own, after a blank line.
/** The class item as the engine reads it back: `run` empty paragraphs, then After, and `checked`
 *  where it is a task. */
const classItem = (checked: boolean | null, run = 1): ExactShape => ({
  type: "list_item",
  ...(checked === null ? {} : { checked }),
  content: [
    ...Array.from({ length: run }, () => ({ type: "paragraph" })),
    { type: "paragraph", content: [{ type: "text", text: "After" }] },
  ],
});
const emptyThenAfterItem = classItem(null);
const emptyThenAfter: ExactShape = {
  type: "doc",
  content: [{ type: "bullet_list", content: [emptyThenAfterItem] }],
};
/** Where a class item stands: the seed's lines before it and its marker, the lines both writers
 *  write before it and the marker they write, and the document that holds `item`. */
const classPlaces: readonly {
  readonly name: string;
  readonly before: string;
  readonly marker: string;
  readonly writtenBefore: string;
  readonly writtenMarker: string;
  readonly read: (item: ExactShape) => ExactShape;
}[] = [
  {
    name: "dash",
    before: "",
    marker: "- ",
    writtenBefore: "",
    writtenMarker: "* ",
    read: (item) => ({ type: "doc", content: [{ type: "bullet_list", content: [item] }] }),
  },
  {
    name: "star after a dash list",
    before: "- A\n",
    marker: "* ",
    writtenBefore: "* A\n\n",
    writtenMarker: "- ",
    read: (item) => ({
      type: "doc",
      content: [
        {
          type: "bullet_list",
          content: [
            {
              type: "list_item",
              content: [{ type: "paragraph", content: [{ type: "text", text: "A" }] }],
            },
          ],
        },
        { type: "bullet_list", content: [item] },
      ],
    }),
  },
  {
    name: "ordered",
    before: "",
    marker: "1. ",
    writtenBefore: "",
    writtenMarker: "1. ",
    read: (item) => ({
      type: "doc",
      content: [{ type: "ordered_list", order: 1, content: [item] }],
    }),
  },
];

/** Each of `words` replaced by that many hard breaks, and then, where `tighten`, every list made
 *  tight. */
const breaksInPlaceOf =
  (words: readonly (readonly [word: string, breaks: number])[], tighten: boolean) =>
  ({ view }: MarksEditor) => {
    for (const [word, breaks] of words) {
      const at = wordAt(view.state.doc, word);
      const { hardbreak } = view.state.schema.nodes;
      const nodes = Array.from({ length: breaks }, () => hardbreak.create({ isInline: false }));
      view.dispatch(view.state.tr.replaceWith(at, at + word.length, nodes));
    }
    if (tighten) tightenEveryList(view);
  };

/** The leading runs of paragraphs written as nothing before After: the words the seed holds in
 *  their place, and the edit that empties them. */
const classRuns: readonly {
  readonly name: string;
  readonly words: readonly string[];
  readonly make: (tighten: boolean) => (editor: MarksEditor) => void;
}[] = [
  { name: "", words: ["X"], make: (tighten) => deleteWord("X", tighten) },
  {
    name: "two empty paragraphs, ",
    words: ["X", "Y"],
    make: (tighten) => (editor) => {
      deleteWord("X", false)(editor);
      deleteWord("Y", tighten)(editor);
    },
  },
  {
    name: "three empty paragraphs, ",
    words: ["X", "Y", "Z"],
    make: (tighten) => (editor) => {
      deleteWords("X", "Y")(editor);
      deleteWord("Z", tighten)(editor);
    },
  },
  {
    name: "a hard break, then two hard breaks, ",
    words: ["X", "Y"],
    make: (tighten) =>
      breaksInPlaceOf(
        [
          ["X", 1],
          ["Y", 2],
        ],
        tighten
      ),
  },
];

const emptyLinkRows: (ExactTreeRow & {
  readonly read: ExactShape;
  readonly written: string;
  readonly breaks?: boolean[];
  /** The class item's blocks as the engine reads them, where they are not its two paragraphs. */
  readonly blocks?: string[];
  /** The class item's checked state as the engine reads it, where it is a task. */
  readonly checked?: boolean;
})[] = [];
for (const place of classPlaces) {
  const indent = " ".repeat(place.marker.length);
  const writtenIndent = " ".repeat(place.writtenMarker.length);
  for (const [taskName, box, checked] of [
    ["plain", "", null],
    ["unchecked", "[ ] ", false],
    ["checked", "[x] ", true],
  ] as const) {
    for (const run of classRuns) {
      const seed = `${place.before}${place.marker}${box}${run.words.join(`\n\n${indent}`)}\n\n${indent}After\n`;
      const links = run.words.map(() => "[]()").join(`\n\n${writtenIndent}`);
      const written = `${place.writtenBefore}${place.writtenMarker}${box}${links}\n\n${writtenIndent}After\n`;
      const read = place.read(classItem(checked, run.words.length));
      for (const inQuote of [false, true]) {
        for (const tighten of [false, true]) {
          emptyLinkRows.push({
            state: `${place.name}, ${taskName}, ${run.name}${inQuote ? "quoted" : "top level"}, ${tighten ? "tight" : "spread"}`,
            seed: inQuote ? quoted(seed) : seed,
            make: run.make(tighten),
            written: inQuote ? quoted(written) : written,
            read: inQuote
              ? { type: "doc", content: [{ type: "blockquote", content: read.content }] }
              : read,
            blocks: run.words.map(() => "paragraph").concat("paragraph"),
            ...(checked === null ? {} : { checked }),
          });
        }
      }
    }
  }
}

/** What follows a leading run of two empty paragraphs: its lines in the seed and as both writers
 *  write them, each at the item's indent, and the block the engine reads back. An empty paragraph
 *  after the first makes the item of the class whatever follows it. */
const runEnds: readonly {
  readonly name: string;
  readonly lines: readonly string[];
  readonly writtenLines: readonly string[];
  readonly block?: ExactShape;
}[] = [
  { name: "nothing", lines: [], writtenLines: [] },
  {
    name: "a code block",
    lines: ["```", "c", "```"],
    writtenLines: ["```", "c", "```"],
    block: { type: "code_block", content: [{ type: "text", text: "c" }] },
  },
  {
    name: "a quote",
    lines: ["> q"],
    writtenLines: ["> q"],
    block: {
      type: "blockquote",
      content: [{ type: "paragraph", content: [{ type: "text", text: "q" }] }],
    },
  },
  {
    name: "a table",
    lines: ["| a |", "| - |", "| b |"],
    writtenLines: ["| a |", "| - |", "| b |"],
    block: {
      type: "table",
      content: [
        {
          type: "table_header_row",
          content: [
            {
              type: "table_header",
              content: [{ type: "paragraph", content: [{ type: "text", text: "a" }] }],
            },
          ],
        },
        {
          type: "table_row",
          content: [
            {
              type: "table_cell",
              content: [{ type: "paragraph", content: [{ type: "text", text: "b" }] }],
            },
          ],
        },
      ],
    },
  },
  {
    name: "a list",
    lines: ["- c"],
    writtenLines: ["* c"],
    block: {
      type: "bullet_list",
      content: [
        {
          type: "list_item",
          content: [{ type: "paragraph", content: [{ type: "text", text: "c" }] }],
        },
      ],
    },
  },
];
for (const place of classPlaces) {
  const indent = " ".repeat(place.marker.length);
  const writtenIndent = " ".repeat(place.writtenMarker.length);
  for (const [taskName, box, checked] of [
    ["plain", "", null],
    ["unchecked", "[ ] ", false],
    ["checked", "[x] ", true],
  ] as const) {
    for (const end of runEnds) {
      const after = (lines: readonly string[], at: string) =>
        lines.length === 0 ? "" : `\n${lines.map((line) => `${at}${line}`).join("\n")}\n`;
      const seed = `${place.before}${place.marker}${box}X\n\n${indent}Y\n${after(end.lines, indent)}`;
      const written = `${place.writtenBefore}${place.writtenMarker}${box}[]()\n\n${writtenIndent}[]()\n${after(end.writtenLines, writtenIndent)}`;
      const read = place.read({
        type: "list_item",
        ...(checked === null ? {} : { checked }),
        content: [{ type: "paragraph" }, { type: "paragraph" }, ...(end.block ? [end.block] : [])],
      });
      for (const inQuote of [false, true]) {
        for (const tighten of [false, true]) {
          emptyLinkRows.push({
            state: `${place.name}, ${taskName}, two empty paragraphs then ${end.name}, ${inQuote ? "quoted" : "top level"}, ${tighten ? "tight" : "spread"}`,
            seed: inQuote ? quoted(seed) : seed,
            make: (editor) => {
              deleteWord("X", false)(editor);
              deleteWord("Y", tighten)(editor);
            },
            written: inQuote ? quoted(written) : written,
            read: inQuote
              ? { type: "doc", content: [{ type: "blockquote", content: read.content }] }
              : read,
            blocks: ["paragraph", "paragraph", ...(end.block ? [end.block.type] : [])],
            ...(checked === null ? {} : { checked }),
          });
        }
      }
    }
  }
}

for (const tighten of [false, true]) {
  emptyLinkRows.push(
    {
      state: `under words, ${tighten ? "tight" : "spread"}`,
      seed: "- P\n  - X\n\n    After\n",
      make: deleteWord("X", tighten),
      written: "* P\n  * []()\n\n    After\n",
      read: {
        type: "doc",
        content: [
          {
            type: "bullet_list",
            content: [
              {
                type: "list_item",
                content: [
                  { type: "paragraph", content: [{ type: "text", text: "P" }] },
                  { type: "bullet_list", content: [emptyThenAfterItem] },
                ],
              },
            ],
          },
        ],
      },
    },
    {
      state: `under an empty item, ${tighten ? "tight" : "spread"}`,
      seed: "- X\n  - Y\n\n    After\n",
      make: (editor) => {
        deleteWord("X", false)(editor);
        deleteWord("Y", tighten)(editor);
      },
      written: "* * []()\n\n    After\n",
      read: {
        type: "doc",
        content: [
          {
            type: "bullet_list",
            content: [
              {
                type: "list_item",
                content: [
                  { type: "paragraph" },
                  { type: "bullet_list", content: [emptyThenAfterItem] },
                ],
              },
            ],
          },
        ],
      },
    }
  );
  emptyLinkRows.push({
    state: `a hard break alone, ${tighten ? "tight" : "spread"}`,
    seed: "- X\n\n  After\n",
    make: (editor) => {
      shiftEnterAt("X", 1, { empty: true })(editor);
      if (tighten) tightenEveryList(editor.view);
    },
    written: "* []()\n\n  After\n",
    read: emptyThenAfter,
    breaks: [false],
  });
  for (const inline of [[false, false], [true], [false, true]]) {
    const names = inline.map((isInline) => (isInline ? "soft" : "hard"));
    emptyLinkRows.push({
      state: `breaks alone (${names.join(", ")}), ${tighten ? "tight" : "spread"}`,
      seed: "- X\n\n  After\n",
      make: ({ view }) => {
        const at = wordAt(view.state.doc, "X");
        view.dispatch(
          view.state.tr.replaceWith(
            at,
            at + 1,
            inline.map((isInline) => view.state.schema.nodes.hardbreak.create({ isInline }))
          )
        );
        if (tighten) tightenEveryList(view);
      },
      written: "* []()\n\n  After\n",
      read: emptyThenAfter,
      breaks: inline,
    });
  }
}
emptyLinkRows.push({
  state: "a sublist right after a table in a tight item",
  seed: "- P\n\n  | a |\n  | - |\n  | b |\n\n  - X\n\n    After\n",
  make: deleteWord("X", true),
  written: "* P\n  | a |\n  | - |\n  | b |\n  * []()\n\n    After\n",
  read: {
    type: "doc",
    content: [
      {
        type: "bullet_list",
        content: [
          {
            type: "list_item",
            content: [
              { type: "paragraph", content: [{ type: "text", text: "P" }] },
              {
                type: "table",
                content: [
                  {
                    type: "table_header_row",
                    content: [
                      {
                        type: "table_header",
                        content: [{ type: "paragraph", content: [{ type: "text", text: "a" }] }],
                      },
                    ],
                  },
                  {
                    type: "table_row",
                    content: [
                      {
                        type: "table_cell",
                        content: [{ type: "paragraph", content: [{ type: "text", text: "b" }] }],
                      },
                    ],
                  },
                ],
              },
              { type: "bullet_list", content: [emptyThenAfterItem] },
            ],
          },
        ],
      },
    ],
  },
});
for (const [name, after, blocks, written, last] of [
  [
    "a sublist",
    "- c\n",
    ["paragraph", "paragraph", "bullet_list"],
    "* []()\n\n  After\n\n  * c\n",
    {
      type: "bullet_list",
      content: [
        {
          type: "list_item",
          content: [{ type: "paragraph", content: [{ type: "text", text: "c" }] }],
        },
      ],
    },
  ],
  [
    "a code block",
    "```\n  x\n  ```\n",
    ["paragraph", "paragraph", "code_block"],
    "* []()\n\n  After\n\n  ```\n  x\n  ```\n",
    { type: "code_block", content: [{ type: "text", text: "x" }] },
  ],
] as const)
  emptyLinkRows.push({
    state: `${name} after After in a tight item`,
    seed: `- X\n\n  After\n\n  ${after}`,
    make: deleteWord("X", true),
    written,
    blocks: [...blocks],
    read: {
      type: "doc",
      content: [
        {
          type: "bullet_list",
          content: [
            {
              type: "list_item",
              content: [...(emptyThenAfterItem.content ?? []), last],
            },
          ],
        },
      ],
    },
  });

// A block that cannot open on the line right after a list ending in an item's leading run of empty
// paragraphs takes a blank line, or it would be a lazy line of the last `[]()`. That blank line
// spreads the item holding the list in both readers, so each writer writes that item spread, and a
// second writing of the reading gives the same bytes.
/** A document of one bullet list of one item holding `content`. */
const inOneItem = (content: ExactShape[]): ExactShape => ({
  type: "doc",
  content: [{ type: "bullet_list", content: [{ type: "list_item", content }] }],
});
const twoEmpty: ExactShape[] = [{ type: "paragraph" }, { type: "paragraph" }];
const paragraphOf = (text: string): ExactShape => ({
  type: "paragraph",
  content: [{ type: "text", text }],
});
for (const [name, seed, words, written, read, blocks] of [
  [
    "two empty paragraphs then a list starting at 2",
    "- X\n\n  Y\n\n  2. c\n",
    ["X", "Y"],
    "* []()\n\n  []()\n\n  2. c\n",
    inOneItem([
      ...twoEmpty,
      {
        type: "ordered_list",
        order: 2,
        content: [{ type: "list_item", content: [paragraphOf("c")] }],
      },
    ]),
    ["paragraph", "paragraph", "ordered_list"],
  ],
  [
    "two empty paragraphs then a list whose first item is empty",
    "- X\n\n  Y\n\n  - Z\n  - c\n",
    ["X", "Y", "Z"],
    "* []()\n\n  []()\n\n  *\n  * c\n",
    inOneItem([
      ...twoEmpty,
      {
        type: "bullet_list",
        content: [
          { type: "list_item", content: [{ type: "paragraph" }] },
          { type: "list_item", content: [paragraphOf("c")] },
        ],
      },
    ]),
    ["paragraph", "paragraph", "bullet_list"],
  ],
  [
    "two empty paragraphs then a level-1 heading holding a hard break between two words",
    "- X\n\n  Y\n\n  One\\\n  two\n  ===\n",
    ["X", "Y"],
    "* []()\n\n  []()\n\n  One\\\n  two\n  ===\n",
    inOneItem([
      ...twoEmpty,
      {
        type: "heading",
        level: 1,
        content: [
          { type: "text", text: "One" },
          { type: "hardbreak" },
          { type: "text", text: "two" },
        ],
      },
    ]),
    ["paragraph", "paragraph", "heading"],
  ],
  [
    "two empty paragraphs, a table, then a list whose first item is empty",
    "- X\n\n  Y\n\n  | a |\n  | - |\n  | b |\n\n  - Z\n  - c\n",
    ["X", "Y", "Z"],
    "* []()\n\n  []()\n\n  | a |\n  | - |\n  | b |\n\n  *\n  * c\n",
    inOneItem([
      ...twoEmpty,
      {
        type: "table",
        content: [
          {
            type: "table_header_row",
            content: [{ type: "table_header", content: [paragraphOf("a")] }],
          },
          { type: "table_row", content: [{ type: "table_cell", content: [paragraphOf("b")] }] },
        ],
      },
      {
        type: "bullet_list",
        content: [
          { type: "list_item", content: [{ type: "paragraph" }] },
          { type: "list_item", content: [paragraphOf("c")] },
        ],
      },
    ]),
    ["paragraph", "paragraph", "table", "bullet_list"],
  ],
  [
    "words, then a sublist whose last item holds only two empty paragraphs, then a paragraph",
    "- W\n  - X\n\n    Y\n\n  After\n",
    ["X", "Y"],
    "* W\n\n  * []()\n\n    []()\n\n  After\n",
    inOneItem([
      paragraphOf("W"),
      { type: "bullet_list", content: [{ type: "list_item", content: twoEmpty }] },
      paragraphOf("After"),
    ]),
    undefined,
  ],
  [
    "words, then a sublist ending in a sub-item whose last item holds only two empty paragraphs, then a paragraph",
    "- W\n  - P\n    - X\n\n      Y\n\n  After\n",
    ["X", "Y"],
    "* W\n\n  * P\n    * []()\n\n      []()\n\n  After\n",
    inOneItem([
      paragraphOf("W"),
      {
        type: "bullet_list",
        content: [
          {
            type: "list_item",
            content: [
              paragraphOf("P"),
              { type: "bullet_list", content: [{ type: "list_item", content: twoEmpty }] },
            ],
          },
        ],
      },
      paragraphOf("After"),
    ]),
    undefined,
  ],
] as const)
  emptyLinkRows.push({
    state: `an empty run's join: ${name}, tight`,
    seed,
    make: (editor) => {
      for (const [index, word] of words.entries())
        deleteWord(word, index === words.length - 1)(editor);
    },
    written,
    read,
    ...(blocks === undefined ? {} : { blocks: [...blocks] }),
  });

const ancestorTails: readonly {
  readonly name: string;
  readonly seed: string;
  readonly written: string;
  readonly read: ExactShape;
}[] = [
  {
    name: "code",
    seed: "```text\nx\n```\n",
    written: "```text\nx\n```\n",
    read: { type: "code_block", language: "text", content: [{ type: "text", text: "x" }] },
  },
  {
    name: "empty list",
    seed: "- Z\n",
    written: "*\n",
    read: {
      type: "bullet_list",
      content: [{ type: "list_item", content: [{ type: "paragraph" }] }],
    },
  },
  {
    name: "h1 with an internal hard break",
    seed: "h\\\nend\n===\n",
    written: "h\\\nend\n===\n",
    read: {
      type: "heading",
      level: 1,
      content: [{ type: "text", text: "h" }, { type: "hardbreak" }, { type: "text", text: "end" }],
    },
  },
];
const atIndent = (markdown: string, width: number) =>
  markdown.replace(/^(?=.)/gm, " ".repeat(width));
const ancestorItem = (list: ExactShape, words = "outer"): ExactShape => ({
  type: "list_item",
  content: [paragraphOf(words), list, paragraphOf("outside")],
});
for (const tail of ancestorTails) {
  for (const place of ["bullet", "quoted", "two ordered ancestors"] as const) {
    const checked = place === "bullet" ? null : place === "quoted";
    const box = checked === null ? "" : checked ? "[x] " : "[ ] ";
    const run = place === "quoted" ? 3 : 2;
    const opening = run === 3 ? "X\n\n   Y\n\n   V" : "X\n\n   Y";
    const innerSeed = `2. ${box}${opening}\n\n${atIndent(tail.seed, 3)}`;
    const innerWritten = `2. ${box}${Array.from({ length: run }, () => "[]()").join("\n\n   ")}\n\n${atIndent(tail.written, 3)}`;
    let seed = `- outer\n\n${atIndent(innerSeed, 2)}\n  outside\n`;
    let written = `* outer\n\n${atIndent(innerWritten, 2)}${tail.name === "empty list" ? "" : "\n"}  outside\n`;
    const controlInner = `2. ${box}${opening}\n${tail.name === "code" ? "" : "\n"}${atIndent(tail.written, 3)}`;
    let control = `* outer\n\n${atIndent(controlInner, 2)}  outside\n`;
    const item: ExactShape = {
      type: "list_item",
      ...(checked === null ? {} : { checked }),
      content: [...Array.from({ length: run }, () => ({ type: "paragraph" })), tail.read],
    };
    let read: ExactShape = {
      type: "doc",
      content: [
        {
          type: "bullet_list",
          content: [ancestorItem({ type: "ordered_list", order: 2, content: [item] })],
        },
      ],
    };
    if (place === "quoted") {
      seed = quoted(seed);
      written = quoted(written);
      control = quoted(control);
      read = { type: "doc", content: [{ type: "blockquote", content: read.content }] };
    } else if (place === "two ordered ancestors") {
      seed = `1. top\n\n${atIndent(seed.replace("- outer", "2. outer").replace(/^ {2}(?=.)/gm, "   "), 3)}\n   end\n`;
      written = `1. top\n\n${atIndent(written.replace("* outer", "2. outer").replace(/^ {2}(?=.)/gm, "   "), 3)}\n   end\n`;
      control = `1. top\n\n${atIndent(control.replace("* outer", "2. outer").replace(/^ {2}(?=.)/gm, "   "), 3)}\n   end\n`;
      read = {
        type: "doc",
        content: [
          {
            type: "ordered_list",
            order: 1,
            content: [
              {
                type: "list_item",
                content: [
                  paragraphOf("top"),
                  { type: "ordered_list", order: 2, content: read.content?.[0]?.content },
                  paragraphOf("end"),
                ],
              },
            ],
          },
        ],
      };
    }
    emptyLinkRows.push({
      state: `ancestor spread: ${tail.name}, ${place}`,
      seed,
      make: (editor) => {
        if (run === 3) {
          breaksInPlaceOf(
            [
              ["X", 1],
              ["V", 2],
            ],
            false
          )(editor);
          deleteWord("Y", false)(editor);
        } else deleteWords("X", "Y")(editor);
        if (tail.name === "empty list") deleteWord("Z", false)(editor);
        tightenEveryList(editor.view);
      },
      written,
      read,
      blocks: [...Array.from({ length: run }, () => "paragraph"), tail.read.type],
      ...(checked === null ? {} : { checked }),
    });
    test(`a nonclass ancestor keeps its first bytes: ${tail.name}, ${place}`, async () => {
      const engine = await createHeadlessProof();
      await withMarksEditor(
        seed,
        (editor) => {
          if (tail.name === "empty list") deleteWord("Z", false)(editor);
          tightenEveryList(editor.view);
          expect(editor.handle.getMarkdown()).toBe(control);
          expect(engine.serializeMarkdown(editor.view.state.doc)).toBe(control);
        },
        { proofMarks: false }
      );
    });
  }
}
for (const inQuote of [false, true]) {
  const seed = "- W\n  - X\n\n    Y\n\n  After\n";
  const written = "* * []()\n\n    []()\n\n  After\n";
  const read = inOneItem([
    { type: "paragraph" },
    { type: "bullet_list", content: [{ type: "list_item", content: twoEmpty }] },
    paragraphOf("After"),
  ]);
  emptyLinkRows.push({
    state: `ancestor spread: an empty outer item ${inQuote ? "in a quote" : "at top level"}`,
    seed: inQuote ? quoted(seed) : seed,
    make: (editor) => {
      deleteWords("W", "X")(editor);
      deleteWord("Y", true)(editor);
    },
    written: inQuote ? quoted(written) : written,
    read: inQuote
      ? { type: "doc", content: [{ type: "blockquote", content: read.content }] }
      : read,
  });
  test(`a nonclass ordered sublist ending in an empty item keeps its bytes, quoted=${inQuote}`, async () => {
    const engine = await createHeadlessProof();
    await withMarksEditor(
      inQuote ? "> - outer\n>\n>   2. X\n>\n>   outside\n" : "- outer\n\n  2. X\n\n  outside\n",
      (editor) => {
        deleteWord("X", true)(editor);
        const written = "* outer\n\n  2.\n  outside\n";
        const expected = inQuote ? quoted(written) : written;
        expect(editor.handle.getMarkdown()).toBe(expected);
        expect(engine.serializeMarkdown(editor.view.state.doc)).toBe(expected);
      },
      { proofMarks: false }
    );
  });
}
for (const start of [1, 2]) {
  const written = `* outer\n${start === 2 ? "\n" : ""}  ${start}. []()\n\n     After\n\n     \`\`\`text\n     x\n     \`\`\`\n${start === 2 ? "\n" : ""}  outside\n`;
  emptyLinkRows.push({
    state: `ancestor spread: a nonempty second paragraph, sublist starts at ${start}`,
    seed: `- outer\n\n  ${start}. X\n\n     After\n\n     \`\`\`text\n     x\n     \`\`\`\n\n  outside\n`,
    make: deleteWord("X", true),
    written,
    read: inOneItem([
      paragraphOf("outer"),
      {
        type: "ordered_list",
        order: start,
        content: [
          {
            type: "list_item",
            content: [
              { type: "paragraph" },
              paragraphOf("After"),
              { type: "code_block", language: "text", content: [{ type: "text", text: "x" }] },
            ],
          },
        ],
      },
      paragraphOf("outside"),
    ]),
    blocks: ["paragraph", "paragraph", "code_block"],
  });
}

for (const inQuote of [false, true]) {
  test(`an emptied definition sub-item keeps the required parent spread, quoted=${inQuote}`, async () => {
    const engine = await createHeadlessProof();
    const seed = "- P\n  - X\n\n    [^note]: a\n\n  tail\n";
    const written = inQuote
      ? "> * P\n>   * [^note]: a\n>\n>   tail\n"
      : "* P\n\n  *\n    [^note]: a\n\n  tail\n";
    const tree = inOneItem([
      paragraphOf("P"),
      {
        type: "bullet_list",
        content: [
          {
            type: "list_item",
            content: [
              { type: "paragraph" },
              { type: "footnote_definition", content: [paragraphOf("a")] },
            ],
          },
        ],
      },
      paragraphOf("tail"),
    ]);
    const read = inQuote
      ? { type: "doc", content: [{ type: "blockquote", content: tree.content }] }
      : tree;
    await withMarksEditor(
      inQuote ? quoted(seed) : seed,
      (editor) => {
        deleteWord("X", true)(editor);
        expect(shapeOf(editor.view.state.doc)).toEqual(read);
        const headless = engine.serializeMarkdown(editor.view.state.doc);
        const live = editor.handle.getMarkdown();
        for (const saved of [headless, live]) {
          expect(saved).toBe(written);
          const back = engine.parseMarkdown(saved);
          expect(shapeOf(back)).toEqual(read);
          expect(
            spreadsOfItemsHolding(back, (block) => /^(bullet|ordered)_list$/.test(block.type.name))
          ).toEqual([!inQuote]);
        }
        expect(engine.serializeMarkdown(engine.parseMarkdown(headless))).toBe(headless);
        editor.handle.setDocumentJSON(engine.parseMarkdown(live).toJSON());
        expect(editor.handle.getMarkdown()).toBe(live);
      },
      { proofMarks: false }
    );
  });
}

/** Every item of `items`, each before its sub-items, without them. */
function everyItem(items: readonly Item[]): Omit<Item, "items">[] {
  return items.flatMap(({ items: sub, ...item }) => [item, ...everyItem(sub)]);
}

for (const { state, seed, make, written, read, breaks, blocks, checked } of emptyLinkRows) {
  test(`an item's empty first paragraph before a paragraph is written as an empty link: ${state}`, async () => {
    const engine = await createHeadlessProof();
    await withMarksEditor(
      seed,
      (editor) => {
        make(editor);
        const shown = editor.view.state.doc;
        if (breaks !== undefined) {
          const first = shown.firstChild?.firstChild?.firstChild;
          expect(first?.content.content.map((node) => node.attrs.isInline)).toEqual(breaks);
        }
        expect(heldByMarkdown(shapeOf(shown))).toEqual(read);
        const check = (saved: string) => {
          expect(saved).toBe(written);
          const reopened = engine.parseMarkdown(saved);
          expect(shapeOf(reopened)).toEqual(read);
          expect(everyItem(itemTree(reopened))).toContainEqual({
            words: "",
            checked: checked ?? null,
            blocks: blocks ?? ["paragraph", "paragraph"],
          });
        };
        const live = editor.handle.getMarkdown();
        const headless = engine.serializeMarkdown(engine.schema.nodeFromJSON(shown.toJSON()));
        check(live);
        check(headless);
        expect(shapeOf(editor.view.state.doc)).toEqual(shapeOf(shown));
        expect(engine.serializeMarkdown(engine.parseMarkdown(headless))).toBe(headless);
        editor.handle.setDocumentJSON(engine.parseMarkdown(live).toJSON());
        expect(editor.handle.getMarkdown()).toBe(live);
      },
      { proofMarks: false }
    );
  });
}

test("the engine reads `- After` and a bare marker before `After` as an item holding only After", async () => {
  const engine = await createHeadlessProof();
  for (const written of ["- After\n", "*\n  After\n"]) {
    const reopened = engine.parseMarkdown(written);
    expect(itemTree(reopened)).toEqual([
      { words: "After", checked: null, blocks: ["paragraph"], items: [] },
    ]);
    expect(shapeOf(reopened)).toEqual({
      type: "doc",
      content: [
        {
          type: "bullet_list",
          content: [
            {
              type: "list_item",
              content: [{ type: "paragraph", content: [{ type: "text", text: "After" }] }],
            },
          ],
        },
      ],
    });
  }
});

// Shapes outside the class keep their pre-change bytes.
for (const [state, seed, make, written] of [
  ["words then a paragraph, spread", "- P\n\n  After\n", asSeeded(false), "* P\n\n  After\n"],
  ["words then a paragraph, tight", "- P\n\n  After\n", asSeeded(true), "* P\n\n  After\n"],
  ["an empty item alone", "- X\n", deleteWord("X", true), "*\n"],
  [
    "an emptied task before code",
    "- [ ] X\n  ```\n  c\n  ```\n",
    deleteWord("X", true),
    "*\n  ```\n  c\n  ```\n",
  ],
  ["an emptied checked task before a list", "- [x] X\n  - c\n", deleteWord("X", true), "* * c\n"],
  ["an emptied task before a quote", "- [ ] X\n  > q\n", deleteWord("X", true), "*\n  > q\n"],
  [
    "an emptied checked task before a table",
    "- [x] X\n\n  | a |\n  | - |\n  | b |\n",
    deleteWord("X", true),
    "*\n  | a |\n  | - |\n  | b |\n",
  ],
  [
    "a task with words before a paragraph",
    "- [ ] P\n\n  After\n",
    asSeeded(false),
    "* [ ] P\n\n  After\n",
  ],
  [
    "a checked task with words before a paragraph, tight",
    "- [x] P\n\n  After\n",
    asSeeded(true),
    "* [x] P\n\n  After\n",
  ],
  [
    "an empty paragraph before code",
    "- X\n  ```\n  c\n  ```\n",
    deleteWord("X", true),
    "*\n  ```\n  c\n  ```\n",
  ],
  [
    "a typed block opening with an empty paragraph",
    ':::callout{#c1 kind="note" title="T"}\nX\n\nAfter\n:::\n',
    deleteWord("X", false),
    ':::callout{#c1 kind="note" title="T"}\n\n\nAfter\n:::\n',
  ],
] as const) {
  test(`empty link controls keep their bytes: ${state}`, async () => {
    const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
    await withMarksEditor(
      seed,
      (editor) => {
        make(editor);
        expect(editor.handle.getMarkdown()).toBe(written);
        expect(
          engine.serializeMarkdown(engine.schema.nodeFromJSON(editor.view.state.doc.toJSON()))
        ).toBe(written);
      },
      { blockSchema: serverBlockSchema, proofMarks: false }
    );
  });
}
