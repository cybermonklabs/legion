import { expect, test } from "bun:test";
import type { Mark, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { type MarksEditor, withMarksEditor } from "./marks-editor";

// The marks a person's transaction stores for the text typed next, against the transactions the
// editor's plugins append to it (src/kept-stored-marks.ts, INFRA-4345 R6).

/** The bold run of `SENTENCE`, which the input rule makes bold on its second closing `*`. */
const RUN = "Status quo is not an excuse.";
const SENTENCE = `**${RUN}** Reject historical mistakes.`;
/** The text of the paragraph under the one the person types into. */
const BELOW = "The paragraph below.";

/** Types `text` at the caret one character at a time, as each keystroke reaches the editor: every
 *  plugin's `handleTextInput` is offered it first, and it goes in as the browser puts it in where
 *  none takes it. Nothing sets the selection between characters, since a selection change clears
 *  the stored marks under test. */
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

function select(view: EditorView, pos: number): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, pos)));
}

/** Presses Mod-b, the bold toggle, as a reader does: the keydown is offered to every plugin's
 *  `handleKeyDown`, as marks-editor's `press` offers its chords, from the window `withDomWindow`
 *  installs. */
function toggleBold(view: EditorView): void {
  const event = new window.KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    ctrlKey: true,
    key: "b",
    keyCode: 66,
  });
  view.someProp("handleKeyDown", (handleKeyDown) => handleKeyDown(view, event));
}

/** Records each dispatch from here on: the transaction dispatched, then those the plugins appended
 *  to it, applied as `EditorView.dispatch` applies them when no `dispatchTransaction` is set. */
function recordDispatches(view: EditorView): (readonly Transaction[])[] {
  expect(view.props.dispatchTransaction).toBeUndefined();
  const dispatches: (readonly Transaction[])[] = [];
  view.setProps({
    dispatchTransaction: (tr) => {
      const { state, transactions } = view.state.applyTransaction(tr);
      dispatches.push(transactions);
      view.updateState(state);
    },
  });
  return dispatches;
}

/** The names of stored marks, or null where none are stored and the next character takes the
 *  marks of the text before the caret. */
function storedMarkNames(marks: readonly Mark[] | null): string[] | null {
  return marks?.map((mark) => mark.type.name) ?? null;
}

function textUnder(doc: ProseMirrorNode, markName: string): string {
  let text = "";
  doc.descendants((node) => {
    if (node.isText && node.marks.some((mark) => mark.type.name === markName)) text += node.text;
    return true;
  });
  return text;
}

/**
 * Adds to the editor's state a plugin that appends a transaction changing the document after each
 * transaction of the person's that changes the document and stores marks, as a mark's input rule
 * does: it strikes through the document's last character, away from the caret. The guard holds
 * the stored marks against any plugin that appends such a transaction, and the editor's own
 * plugins append none to the rules' transactions these rows type through. A row adds it before it
 * types: the new state re-creates the plugin views, and y-prosemirror's re-renders the document
 * with a transaction that sets the selection, which drops stored marks. Returns the transactions
 * it appends.
 */
function appendDocChangeAfterStoredMarks(view: EditorView): Transaction[] {
  const appended: Transaction[] = [];
  const plugin = new Plugin({
    appendTransaction(transactions, _oldState, newState) {
      const stores = transactions.some(
        (tr) =>
          tr.docChanged && tr.storedMarksSet && tr.getMeta("appendedTransaction") === undefined
      );
      if (!stores) return null;
      const end = newState.doc.content.size - 1;
      const tr = newState.tr.addMark(end - 1, end, newState.schema.marks.strike_through.create());
      appended.push(tr);
      return tr;
    },
  });
  view.updateState(view.state.reconfigure({ plugins: [...view.state.plugins, plugin] }));
  return appended;
}

/** Runs `run` with the caret in an empty paragraph above a paragraph of text, as a person starts
 *  a paragraph in a document that already holds one. */
async function withEmptyParagraph(run: (editor: MarksEditor) => void): Promise<void> {
  await withMarksEditor(BELOW, (editor) => {
    const { view } = editor;
    const tr = view.state.tr.insert(0, view.state.schema.nodes.paragraph.create());
    view.dispatch(tr.setSelection(TextSelection.create(tr.doc, 1)));
    run(editor);
  });
}

/** Types `RUN` between its opening `**` and its first closing `*`, then the second `*`, and
 *  returns what that keystroke dispatched: the input rule's transaction, then those plugins
 *  appended to it. */
function closeBoldRun(view: EditorView): readonly Transaction[] {
  type(view, `**${RUN}*`);
  const dispatches = recordDispatches(view);
  type(view, "*");
  expect(dispatches).toHaveLength(1);
  return dispatches[0];
}

test("the input rule that makes a run bold on its second closing asterisk stores no bold for the text typed next", async () => {
  await withEmptyParagraph(({ view }) => {
    const [rule] = closeBoldRun(view);
    expect(rule.before.firstChild?.textContent).toBe(`**${RUN}*`);
    expect(textUnder(rule.before, "strong")).toBe("");
    expect(rule.doc.firstChild?.textContent).toBe(RUN);
    expect(textUnder(rule.doc, "strong")).toBe(RUN);
    expect(storedMarkNames(rule.storedMarks)).toEqual([]);
  });
});

test("the transaction a plugin appends after a bold run closes leaves no bold stored", async () => {
  await withEmptyParagraph(({ view }) => {
    const appended = appendDocChangeAfterStoredMarks(view);
    const [, ...after] = closeBoldRun(view);
    expect(appended).toHaveLength(1);
    expect(after).toContain(appended[0]);
    expect(storedMarkNames(view.state.storedMarks)).toEqual([]);
  });
});

test("a space and a capital typed after a closed bold run are not bold", async () => {
  await withEmptyParagraph(({ view }) => {
    closeBoldRun(view);
    type(view, " R");
    expect(view.state.doc.firstChild?.textContent).toBe(`${RUN} R`);
    expect(textUnder(view.state.doc, "strong")).toBe(RUN);
  });
});

// A plugin appends a transaction while a bold the person turned on is stored only after a mark's
// input rule: the toggle changes no text, so no plugin appends to it, and a typed character takes
// the stored marks into the text. An italic run's rule closes on one `*` and stores again the marks
// the caret had, the person's bold, and the plugin the row adds then appends its transaction.
test("a bold the person turned on is still stored after a plugin appends a transaction, and the next character is bold", async () => {
  await withMarksEditor(BELOW, ({ view }) => {
    const appended = appendDocChangeAfterStoredMarks(view);
    select(view, 1);
    type(view, "*Status quo");
    toggleBold(view);
    const toggled = storedMarkNames(view.state.storedMarks);
    expect(toggled).toContain("strong");
    const dispatches = recordDispatches(view);
    type(view, "*");
    expect(dispatches).toHaveLength(1);
    expect(appended).toHaveLength(1);
    expect(dispatches[0]).toContain(appended[0]);
    expect(storedMarkNames(view.state.storedMarks)).toEqual(toggled);
    type(view, "R");
    expect(textUnder(view.state.doc, "emphasis")).toBe("Status quo");
    expect(textUnder(view.state.doc, "strong")).toBe("R");
  });
});

test("moving the caret clears a stored bold, as ProseMirror clears it", async () => {
  await withEmptyParagraph(({ view }) => {
    type(view, "Status quo");
    toggleBold(view);
    expect(storedMarkNames(view.state.storedMarks)).toContain("strong");
    select(view, 1);
    expect(view.state.storedMarks).toBeNull();
  });
});

test("a sentence typed into an empty paragraph one character at a time is stored as typed", async () => {
  await withEmptyParagraph(({ handle, view }) => {
    type(view, SENTENCE);
    // Dispatch stores the text without the authorship marks the editor keeps on what a person
    // types (packages/dispatch/web/src/features/issue-page/own-act.ts).
    const { state } = view;
    view.dispatch(state.tr.removeMark(0, state.doc.content.size, state.schema.marks.proofAuthored));
    expect(handle.getMarkdown()).toBe(`${SENTENCE}\n\n${BELOW}\n`);
  });
});
