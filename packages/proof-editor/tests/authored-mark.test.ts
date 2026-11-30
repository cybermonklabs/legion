import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { EditorState, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import { AddMarkStep } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { marksPluginKey } from "proof-sdk-upstream/src/editor/plugins/marks";
import { createHeadlessProof } from "../src/lib-headless.js";
import { placeTypedRanges, typedRange } from "../src/typed-ranges";
import { withMarksEditor } from "./marks-editor";

// The authorship mark (`proofAuthored`) the editor puts on what a person types, against the mark
// input rules that take the keystroke closing a mark (src/typed-ranges.ts, INFRA-4345 R21).

/** The text of the paragraph under the one the person types into. */
const BELOW = "The paragraph below.";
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

/** Types `text` at the caret one character at a time, as each keystroke reaches the editor: every
 *  plugin's `handleTextInput` is offered it first, the authored tracker's before the input rules',
 *  and it goes in as the browser puts it in where none takes it. */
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

function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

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

function textUnder(doc: ProseMirrorNode, markName: string): string {
  let text = "";
  doc.descendants((node) => {
    if (node.isText && node.marks.some((mark) => mark.type.name === markName)) text += node.text;
    return true;
  });
  return text;
}

/** Runs `run` with the caret at the start of an empty paragraph above `BELOW`'s, so a range marked
 *  past the end of the paragraph typed into lands in the next one. */
async function withEmptyParagraph(run: (view: EditorView) => void): Promise<void> {
  await withMarksEditor(BELOW, ({ view }) => {
    const tr = view.state.tr.insert(0, view.state.schema.nodes.paragraph.create());
    view.dispatch(tr.setSelection(TextSelection.create(tr.doc, 1)));
    run(view);
  });
}

for (const { closing, markName, typed, run } of RUNS) {
  test(`a run that a closing ${closing} ends carries the authorship mark on its own characters alone, and the next paragraph on none`, async () => {
    await withEmptyParagraph((view) => {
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
  await withEmptyParagraph((view) => {
    expect(view.props.dispatchTransaction).toBeUndefined();
    const appended: Transaction[] = [];
    view.setProps({
      dispatchTransaction: (tr) => {
        const { state, transactions } = view.state.applyTransaction(tr);
        appended.push(...transactions.slice(1));
        view.updateState(state);
      },
    });
    type(view, SENTENCE);
    const { doc } = view.state;
    expect(doc.firstChild?.textContent).toBe(SENTENCE);
    expect(authoredByBlock(doc)).toEqual([SENTENCE, ""]);
    expect(authors(doc)).toEqual([ACTOR]);
    // The tracker tags its transaction for the marks plugin the editor installs, so the copy has to
    // reach the very module instance src/lib.ts does.
    const tracker = appended.filter((tr) =>
      tr.steps.some(
        (step) => step instanceof AddMarkStep && step.mark.type.name === "proofAuthored"
      )
    );
    expect(tracker).toHaveLength(SENTENCE.length);
    expect(tracker.map((tr) => tr.getMeta(marksPluginKey))).toEqual(
      tracker.map(() => ({ type: "INTERNAL" }))
    );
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

test("a keystroke noted in a document its transactions do not start from is marked nowhere", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const typedInto = parseMarkdown(BELOW);
  // The same text in another document, as a state set without a transaction leaves the view.
  const replaced = parseMarkdown(BELOW);
  const keystroke = typedRange(typedInto, 1, 1, "a", ACTOR);
  const own = EditorState.create({ doc: typedInto }).tr.insertText("a", 1);
  const other = EditorState.create({ doc: replaced }).tr.insertText("a", 1);
  expect(other.doc.textContent).toBe(own.doc.textContent);
  expect(placeTypedRanges([keystroke], [own], own.doc)).toEqual([{ from: 1, to: 2, by: ACTOR }]);
  expect(placeTypedRanges([keystroke], [other], other.doc)).toEqual([]);
});
