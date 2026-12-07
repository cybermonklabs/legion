import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import { typeText, withMarksEditor } from "./marks-editor";
import { pasteHtml, withHTMLElementGlobal } from "./paste";

// A person types a block's Markdown marker on an empty line, one character at a time, and the
// commonmark preset's input rule takes the last one: it deletes the marker and turns the line into
// the block, and never inserts the space that triggered it. Then they type into the new block.
// The editor is `withMarksEditor`'s, as Dispatch's document builds it, with authorship marks on
// and the reader `alice`, so what she types carries `proofAuthored` by `human:alice`. Authorship
// is read in the editor and in the shared Yjs document, which is where Dispatch stores it: the
// Markdown of a code block typed with no language holds none of its marks (upstream's
// `code-block-ext.ts` writes them after the fence's language), and the server's Markdown holds
// no authorship at all. The next paragraph's Markdown is held to what it was.

/** A text block's text in runs, each with the author its `proofAuthored` mark names, or null
 *  where no authorship mark covers it. */
type Runs = [string, string | null][];

const TYPIST = "human:alice";
const OTHER_AUTHOR = "human:bob";
const WORDS = "New words";

/** The paragraph after the empty line, as the editor's Markdown writes it, and its text's runs. */
const NEXT_PARAGRAPHS: { label: string; markdown: string; runs: Runs }[] = [
  { label: "no marks", markdown: "After", runs: [["After", null]] },
  {
    label: "another author's marks",
    markdown: `<span data-proof="authored" data-by="${OTHER_AUTHOR}">After</span>`,
    runs: [["After", OTHER_AUTHOR]],
  },
];

/** Each marker, the block its input rule makes of the empty line, and that block's text block. */
const MARKERS = [
  {
    marker: "## ",
    made: ["heading", 2],
    block: (node: ProseMirrorNode): unknown[] => [node.type.name, node.attrs.level],
    textblock: (node: ProseMirrorNode) => node,
  },
  {
    marker: "``` ",
    made: ["code_block", ""],
    block: (node: ProseMirrorNode): unknown[] => [node.type.name, node.attrs.language],
    textblock: (node: ProseMirrorNode) => node,
  },
  {
    marker: "> ",
    made: ["blockquote", "paragraph"],
    block: (node: ProseMirrorNode): unknown[] => [node.type.name, node.firstChild?.type.name],
    textblock: (node: ProseMirrorNode) => node.firstChild,
  },
];

function authorship(block: ProseMirrorNode | null): Runs {
  const runs: Runs = [];
  block?.forEach((child) => {
    const mark = child.marks.find((each) => each.type.name === "proofAuthored");
    const by = (mark?.attrs.by as string | undefined) ?? null;
    const last = runs.at(-1);
    if (last !== undefined && last[1] === by) last[0] += child.text ?? "";
    else runs.push([child.text ?? "", by]);
  });
  return runs;
}

/** The Markdown of the document's last block, which is the paragraph after the empty line: the
 *  block after the last blank line, since that paragraph is one line. */
function lastBlockMarkdown(markdown: string): string {
  return markdown.slice(markdown.lastIndexOf("\n\n") + 2);
}

/** Types `text` one character at a time, each through the keystroke's own path (`typeText`). */
function typeEach(view: EditorView, text: string): void {
  for (const character of text) typeText(view, character);
}

/** The position `offset` characters into the text of the document's block `index`. */
function inBlock(view: EditorView, index: number, offset: number): number {
  let pos = 1 + offset;
  for (let i = 0; i < index; i++) pos += view.state.doc.child(i).nodeSize;
  return pos;
}

function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

for (const { marker, made, block, textblock } of MARKERS) {
  for (const next of NEXT_PARAGRAPHS) {
    test(`"${marker}" typed on an empty line before a paragraph with ${next.label} changes no authorship outside the typed text, and the text typed into its block is the typist's`, async () => {
      await withMarksEditor(`Before\n\n${next.markdown}\n`, ({ handle, press, view, ydoc }) => {
        const shared = () =>
          yXmlFragmentToProseMirrorRootNode(ydoc.getXmlFragment("prosemirror"), view.state.schema);
        select(view, inBlock(view, 0, "Before".length));
        press("Enter");
        expect(view.state.doc.childCount).toBe(3);
        expect(view.state.doc.child(1).type.name).toBe("paragraph");
        expect(view.state.doc.child(1).content.size).toBe(0);
        const nextParagraph = view.state.doc.child(2).toJSON();
        const nextMarkdown = lastBlockMarkdown(handle.getMarkdown());
        // The seed: the paragraph after the empty line holds the marks it was written with.
        expect(authorship(view.state.doc.child(2))).toEqual(next.runs);
        expect(shared().child(2).toJSON()).toEqual(nextParagraph);
        expect(nextMarkdown).toBe(`${next.markdown}\n`);

        typeEach(view, marker);
        for (const doc of [view.state.doc, shared()]) {
          expect(doc.childCount).toBe(3);
          expect(block(doc.child(1))).toEqual(made);
          expect(authorship(textblock(doc.child(1)))).toEqual([]);
          expect(doc.child(2).toJSON()).toEqual(nextParagraph);
        }
        expect(lastBlockMarkdown(handle.getMarkdown())).toBe(nextMarkdown);

        typeEach(view, WORDS);
        for (const doc of [view.state.doc, shared()]) {
          expect(block(doc.child(1))).toEqual(made);
          expect(authorship(textblock(doc.child(1)))).toEqual([[WORDS, TYPIST]]);
          expect(doc.child(2).toJSON()).toEqual(nextParagraph);
        }
        expect(lastBlockMarkdown(handle.getMarkdown())).toBe(nextMarkdown);
      });
    });
  }
}

test("text typed into or over another author's words is the typist's, and their words around it stay theirs", async () => {
  const seeded = `<span data-proof="authored" data-by="${OTHER_AUTHOR}">After words</span>`;
  await withMarksEditor(`Before\n\n${seeded}\n`, ({ view, ydoc }) => {
    expect(authorship(view.state.doc.child(1))).toEqual([["After words", OTHER_AUTHOR]]);

    // A caret inside the run: the typed character takes the run's mark as it goes in, and the
    // typist's mark replaces it on that character alone.
    select(view, inBlock(view, 1, "Af".length));
    typeText(view, "X");
    expect(authorship(view.state.doc.child(1))).toEqual([
      ["Af", OTHER_AUTHOR],
      ["X", TYPIST],
      ["ter words", OTHER_AUTHOR],
    ]);

    // Text typed over a selection: the selected words go, and the typed text is the typist's.
    select(view, inBlock(view, 1, "AfX".length), inBlock(view, 1, "AfXter".length));
    typeText(view, "YZ");
    const runs: Runs = [
      ["Af", OTHER_AUTHOR],
      ["XYZ", TYPIST],
      [" words", OTHER_AUTHOR],
    ];
    expect(authorship(view.state.doc.child(1))).toEqual(runs);
    const fragment = ydoc.getXmlFragment("prosemirror");
    const shared = yXmlFragmentToProseMirrorRootNode(fragment, view.state.schema);
    expect(authorship(shared.child(1))).toEqual(runs);
  });
});

// A paste reaches the tracker only where both clipboard plugins before it decline, which is in a
// code block (`clipboardPastePlugin`, src/clipboard-paste.ts, and Milkdown's own): the tracker
// pastes the slice and marks what it put in the document `unknown:pasted`, unless the slice holds
// authorship of its own. Each paste here is a whole browser paste (`pasteHtml`, tests/paste.ts)
// over "left" in a code block whose text Bob wrote. The editor's Markdown keeps a code block's
// marks in its fence's info string, after the language (upstream's `code-block-ext.ts`).

const PASTED = "unknown:pasted";
const BOBS_CODE = "const left = 1; const right = 2;";
const BOBS_MARKS = [
  { type: "proofAuthored", from: 0, to: BOBS_CODE.length, attrs: { by: OTHER_AUTHOR, id: null } },
];
const BOBS_CODE_BLOCK = `\`\`\`ts proof:${btoa(JSON.stringify(BOBS_MARKS))}\n${BOBS_CODE}\n\`\`\`\n`;
const PREFIX: [string, string | null] = ["const ", OTHER_AUTHOR];
const SUFFIX: [string, string | null] = [" = 1; const right = 2;", OTHER_AUTHOR];

/** Every text block's runs, in document order. */
function documentRuns(doc: ProseMirrorNode): Runs {
  const runs: Runs = [];
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    runs.push(...authorship(node));
    return false;
  });
  return runs;
}

const PASTES: { label: string; html: string; text: string; runs: Runs }[] = [
  { label: "plain text", html: "", text: "pasted", runs: [PREFIX, ["pasted", PASTED], SUFFIX] },
  {
    label: "two lines of text",
    html: "",
    text: "one\ntwo",
    runs: [PREFIX, ["one\ntwo", PASTED], SUFFIX],
  },
  {
    label: "two paragraphs of HTML, an open slice,",
    html: "<p>one</p><p>two</p>",
    text: "",
    runs: [PREFIX, ["one", PASTED], ["two", PASTED], SUFFIX],
  },
  {
    label: "HTML holding Carol's authorship",
    html: '<span data-proof="authored" data-by="human:carol">carol</span>',
    text: "",
    runs: [PREFIX, ["carol", "human:carol"], SUFFIX],
  },
];

for (const { label, html, text, runs } of PASTES) {
  test(`${label} pasted over another author's code is marked as the paste's own, and their code around it stays theirs`, async () => {
    await withMarksEditor(BOBS_CODE_BLOCK, ({ view, ydoc }) => {
      expect(documentRuns(view.state.doc)).toEqual([[BOBS_CODE, OTHER_AUTHOR]]);
      select(view, inBlock(view, 0, "const ".length), inBlock(view, 0, "const left".length));
      withHTMLElementGlobal(() => pasteHtml(view, html, text));
      expect(documentRuns(view.state.doc)).toEqual(runs);
      const fragment = ydoc.getXmlFragment("prosemirror");
      const shared = yXmlFragmentToProseMirrorRootNode(fragment, view.state.schema);
      expect(documentRuns(shared)).toEqual(runs);
    });
  });
}
