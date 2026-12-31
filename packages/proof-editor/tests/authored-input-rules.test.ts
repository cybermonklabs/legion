import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import { markedText } from "./mark-text";
import { typeText, withMarksEditor } from "./marks-editor";
import { inputOf, pasteEvent, withHTMLElementGlobal } from "./paste";

type Runs = [string, string | null][];

const TYPIST = "human:alice";
const OTHER_AUTHOR = "human:bob";
const WORDS = "New words";

const NEXT_PARAGRAPHS: { label: string; markdown: string; runs: Runs }[] = [
  { label: "no marks", markdown: "After", runs: [["After", null]] },
  {
    label: "another author's marks",
    markdown: `<span data-proof="authored" data-by="${OTHER_AUTHOR}">After</span>`,
    runs: [["After", OTHER_AUTHOR]],
  },
];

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

function lastBlockMarkdown(markdown: string): string {
  return markdown.slice(markdown.lastIndexOf("\n\n") + 2);
}

function typeEach(view: EditorView, text: string): void {
  for (const character of text) typeText(view, character);
}

function inBlock(view: EditorView, index: number, offset: number): number {
  return view.state.doc.resolve(0).posAtIndex(index) + 1 + offset;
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

    select(view, inBlock(view, 1, "Af".length));
    typeText(view, "X");
    expect(authorship(view.state.doc.child(1))).toEqual([
      ["Af", OTHER_AUTHOR],
      ["X", TYPIST],
      ["ter words", OTHER_AUTHOR],
    ]);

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

const PASTED = "unknown:pasted";
const BOBS_CODE = "const left = 1; const right = 2;";
const BOBS_MARKS = [
  { type: "proofAuthored", from: 0, to: BOBS_CODE.length, attrs: { by: OTHER_AUTHOR, id: null } },
];
const BOBS_CODE_BLOCK = `\`\`\`ts proof:${btoa(JSON.stringify(BOBS_MARKS))}\n${BOBS_CODE}\n\`\`\`\n`;
const PREFIX: [string, string | null] = ["const ", OTHER_AUTHOR];
const SUFFIX: [string, string | null] = [" = 1; const right = 2;", OTHER_AUTHOR];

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

function holdShift(view: EditorView): void {
  inputOf(view).shiftKey = true;
  inputOf(view).lastKeyCode = 86;
}

for (const shift of [false, true]) {
  for (const { label, html, text, runs } of PASTES) {
    test(`${label} pasted${shift ? " with Shift" : ""} over another author's code is marked as the paste's own, and their code around it stays theirs`, async () => {
      await withMarksEditor(BOBS_CODE_BLOCK, ({ view, ydoc }) => {
        expect(documentRuns(view.state.doc)).toEqual([[BOBS_CODE, OTHER_AUTHOR]]);
        select(view, inBlock(view, 0, "const ".length), inBlock(view, 0, "const left".length));
        if (shift) holdShift(view);
        withHTMLElementGlobal(() => pasteEvent(view, { html, text }));
        expect(documentRuns(view.state.doc)).toEqual(runs);
        const fragment = ydoc.getXmlFragment("prosemirror");
        const shared = yXmlFragmentToProseMirrorRootNode(fragment, view.state.schema);
        expect(documentRuns(shared)).toEqual(runs);
      });
    });
  }
}

for (const proofMarks of [true, false]) {
  test(`a Shift paste over commented words of another author's code, ${proofMarks ? "with" : "without"} proof marks, takes neither the comment nor the authorship around it`, async () => {
    await withMarksEditor(
      BOBS_CODE_BLOCK,
      ({ view }) => {
        const from = inBlock(view, 0, 0);
        const { id } = comment(view, BOBS_CODE, "alice", "", { from, to: from + BOBS_CODE.length });
        select(view, inBlock(view, 0, "const ".length), inBlock(view, 0, "const left".length));
        holdShift(view);
        withHTMLElementGlobal(() => pasteEvent(view, { text: "pasted" }));

        expect(markedText(view.state.doc, id)).toBe("const  = 1; const right = 2;");
        expect(documentRuns(view.state.doc)).toEqual([
          PREFIX,
          ["pasted", proofMarks ? PASTED : null],
          SUFFIX,
        ]);
      },
      { proofMarks }
    );
  });
}
