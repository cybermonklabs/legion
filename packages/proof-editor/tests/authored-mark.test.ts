import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { type MarksEditor, withMarksEditor } from "./marks-editor";

/** The text of the paragraph under the one the person types into. */
const BELOW = "The paragraph below.";

/**
 * Runs `run` with the caret at the start of an empty paragraph above `BELOW`'s, as a person starts
 * a paragraph in a document that already holds one, so a range marked past the end of the
 * paragraph typed into lands in the next one.
 */
async function withEmptyParagraph(run: (editor: MarksEditor) => void): Promise<void> {
  await withMarksEditor(BELOW, (editor) => {
    const { view } = editor;
    const tr = view.state.tr.insert(0, view.state.schema.nodes.paragraph.create());
    view.dispatch(tr.setSelection(TextSelection.create(tr.doc, 1)));
    run(editor);
  });
}

/**
 * Types `text` at the caret one character at a time, as each keystroke reaches the editor: every
 * plugin's `handleTextInput` is offered it first, the authored tracker's before the input rules',
 * and it goes in as the browser puts it in where none takes it. Nothing sets the selection between
 * characters, since a selection change clears the stored marks.
 */
function type(view: EditorView, text: string): void {
  for (const character of text) {
    const { from, to } = view.state.selection;
    const insert = () => view.state.tr.insertText(character, from, to);
    const taken =
      view.someProp("handleTextInput", (handleTextInput) =>
        handleTextInput(view, from, to, character, insert)
      ) ?? false;
    if (!taken) view.dispatch(insert());
  }
}

/** Selects `from` to `to`, or puts the caret at `from`. */
function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

/** The characters of `doc` that carry the mark named `markName`, in order. */
function textUnder(doc: ProseMirrorNode, markName: string): string {
  let text = "";
  doc.descendants((node) => {
    if (node.isText && node.marks.some((mark) => mark.type.name === markName)) text += node.text;
    return true;
  });
  return text;
}

// The authorship mark (`proofAuthored`) the editor puts on what a person types, against the mark
// input rules that take the keystroke closing a mark (src/authored-tracker.ts).

/** Text already after the caret in the paragraph typed into: a range noted for a keystroke the
 *  rule took, and then marked where the rule's deletions left other text, lands on it. */
const AFTER = " Reject historical mistakes.";
/** `withMarksEditor`'s user is alice, whom `createProofEditor` makes the current actor. */
const ACTOR = "human:alice";
const SENTENCE = "Status quo is not an excuse.";

/** Each mark's input rule, as a run it closes on the run's last keystroke, which the rule takes:
 *  it inserts nothing there and deletes the delimiters. */
const RUNS = [
  {
    closing: "double star",
    markName: "strong",
    typed: "**Status quo is not an excuse.**",
    run: "Status quo is not an excuse.",
  },
  { closing: "star", markName: "emphasis", typed: "*Status quo*", run: "Status quo" },
  { closing: "backtick", markName: "inlineCode", typed: "`status quo`", run: "status quo" },
] as const;

/** The characters of each top-level block that carry the authorship mark, in order. */
function authoredByBlock(doc: ProseMirrorNode): string[] {
  const blocks: string[] = [];
  doc.forEach((block) => {
    let authored = "";
    block.descendants((node) => {
      if (node.isText && node.marks.some((mark) => mark.type.name === "proofAuthored")) {
        authored += node.text;
      }
      return true;
    });
    blocks.push(authored);
  });
  return blocks;
}

/** The actors the authorship marks of `doc` name. */
function authors(doc: ProseMirrorNode): string[] {
  const names = new Set<string>();
  doc.descendants((node) => {
    for (const mark of node.marks) {
      if (mark.type.name === "proofAuthored") names.add(mark.attrs.by);
    }
    return true;
  });
  return [...names];
}

for (const { closing, markName, typed, run } of RUNS) {
  test(`a run that a closing ${closing} ends carries the authorship mark on its own characters alone, and the next paragraph on none`, async () => {
    await withEmptyParagraph(({ view }) => {
      type(view, typed);
      const { doc } = view.state;
      expect(doc.firstChild?.textContent).toBe(run);
      expect(textUnder(doc, markName)).toBe(run);
      expect(authoredByBlock(doc)).toEqual([run, ""]);
      expect(authors(doc)).toEqual([ACTOR]);
    });
  });

  test(`a run that a closing ${closing} ends before text of its own paragraph puts the authorship mark on no character after the caret`, async () => {
    await withMarksEditor(`${AFTER.trimStart()}\n\n${BELOW}`, ({ view }) => {
      // The seeded text drops the leading space markdown cannot hold, so it goes in by hand.
      view.dispatch(view.state.tr.insertText(" ", 1));
      select(view, 1);
      type(view, typed);
      const { doc } = view.state;
      expect(doc.firstChild?.textContent).toBe(`${run}${AFTER}`);
      expect(textUnder(doc, markName)).toBe(run);
      expect(authoredByBlock(doc)).toEqual([run, ""]);
      expect(authors(doc)).toEqual([ACTOR]);
    });
  });
}

test("plain text typed one character at a time carries the current actor's authorship mark on every character", async () => {
  await withEmptyParagraph(({ view }) => {
    type(view, SENTENCE);
    const { doc } = view.state;
    expect(doc.firstChild?.textContent).toBe(SENTENCE);
    expect(authoredByBlock(doc)).toEqual([SENTENCE, ""]);
    expect(authors(doc)).toEqual([ACTOR]);
  });
});

test("text typed over a selection carries the authorship mark, and the text around it none", async () => {
  await withMarksEditor(`Status quo is an excuse.\n\n${BELOW}`, ({ view }) => {
    const from = 1 + "Status quo is ".length;
    select(view, from, from + "an".length);
    type(view, "not an");
    const { doc } = view.state;
    expect(doc.firstChild?.textContent).toBe(SENTENCE);
    expect(authoredByBlock(doc)).toEqual(["not an", ""]);
    expect(authors(doc)).toEqual([ACTOR]);
  });
});
