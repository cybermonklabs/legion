import { expect } from "bun:test";
import { undoDepth } from "@milkdown/kit/prose/history";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorProps, EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment, yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import {
  type CreateProofEditorOptions,
  createProofEditor,
  type ProofEditorHandle,
} from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { type Clipboard, cellHolding, copySelection, selectCells, withDomGlobals } from "./paste";

/**
 * The keydown each chord `press` sends, as a browser reports it. A browser reports Shift+Z as key
 * "Z" with key code 90; prosemirror-keymap finds "Mod-Shift-z" through the key code. With Caps
 * Lock on it reports Shift+Z as key "z": prosemirror-keymap finds "Mod-Shift-z" by that name, and
 * then "Mod-z" where that binding declines the key. An arrow keeps its key name with Shift held,
 * as prosemirror-tables' keymap reads it ("Shift-ArrowDown").
 */
const KEYS = {
  "Mod-z": { key: "z", keyCode: 90, ctrlKey: true, shiftKey: false },
  "Mod-Shift-z": { key: "Z", keyCode: 90, ctrlKey: true, shiftKey: true },
  "Mod-Shift-z with Caps Lock": { key: "z", keyCode: 90, ctrlKey: true, shiftKey: true },
  "Mod-y": { key: "y", keyCode: 89, ctrlKey: true, shiftKey: false },
  Backspace: { key: "Backspace", keyCode: 8, ctrlKey: false, shiftKey: false },
  Enter: { key: "Enter", keyCode: 13, ctrlKey: false, shiftKey: false },
  "Shift-Enter": { key: "Enter", keyCode: 13, ctrlKey: false, shiftKey: true },
  Tab: { key: "Tab", keyCode: 9, ctrlKey: false, shiftKey: false },
  "Shift-Tab": { key: "Tab", keyCode: 9, ctrlKey: false, shiftKey: true },
  ArrowDown: { key: "ArrowDown", keyCode: 40, ctrlKey: false, shiftKey: false },
  "Shift-ArrowDown": { key: "ArrowDown", keyCode: 40, ctrlKey: false, shiftKey: true },
  ArrowUp: { key: "ArrowUp", keyCode: 38, ctrlKey: false, shiftKey: false },
  "Shift-ArrowUp": { key: "ArrowUp", keyCode: 38, ctrlKey: false, shiftKey: true },
  "Shift-ArrowRight": { key: "ArrowRight", keyCode: 39, ctrlKey: false, shiftKey: true },
} as const;

/**
 * Offers a keydown of `key`, with the modifiers and key code `held` gives, to `view` as
 * ProseMirror's own keydown listener does: to every `handleDOMEvents` keydown handler, shared or
 * local undo's among them, and where none takes it or prevents it and the view is editable, to
 * every plugin's `handleKeyDown` in order (the editor's tableKeyboardPlugin takes Backspace there
 * first: on a row selection it deletes the selected rows). A key a keymap takes is prevented.
 * It calls them itself rather than through that listener, so it skips the listener's read of the
 * page's selection. The task checkboxes' and the link card's keydown handlers ask whether the
 * event is a `KeyboardEvent`, a global a browser has and Bun does not, so for the press that global
 * is the window's. True where a handler or a keymap took the key.
 */
export function press(view: EditorView, key: string, held: KeyboardEventInit): boolean {
  const event = new window.KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    key,
    ...held,
  });
  return withDomGlobals(["KeyboardEvent"], () => {
    if (
      view.someProp(
        "handleDOMEvents",
        (handlers) => handlers.keydown?.(view, event) || event.defaultPrevented
      )
    )
      return true;
    if (!view.editable) return false;
    const taken = view.someProp("handleKeyDown", (handleKeyDown) => handleKeyDown(view, event));
    if (taken) event.preventDefault();
    return taken === true;
  });
}

export function keyEvent(chord: keyof typeof KEYS): KeyboardEvent {
  return new window.KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    ...KEYS[chord],
  });
}

export function pressKey(view: EditorView, chord: keyof typeof KEYS): KeyboardEvent {
  const event = keyEvent(chord);
  // The checkbox plugin checks the browser's global constructor during DOM dispatch.
  withDomGlobals(["KeyboardEvent"], () => view.dispatchEvent(event));
  return event;
}

/**
 * Types `text` over the selection as ProseMirror's keypress listener does: every
 * `handleTextInput` first, then its own `insertText` over the selection when none takes it.
 * happy-dom does not deliver a synthetic keypress to that listener, so the harness makes the calls
 * itself. `skip` is a `handleTextInput` the text is not offered to.
 */
export function typeText(
  view: EditorView,
  text: string,
  skip?: EditorProps["handleTextInput"]
): void {
  const { from, to } = view.state.selection;
  const deflt = () => view.state.tr.insertText(text);
  const handled = view.someProp("handleTextInput", (handle) =>
    handle === skip ? undefined : handle(view, from, to, text, deflt)
  );
  if (!handled) view.dispatch(deflt());
}

export interface MarksEditor {
  readonly handle: ProofEditorHandle;
  readonly view: EditorView;
  /** Presses a chord of `KEYS` in the editor as a reader does (`press`), a bare Backspace, Enter
   *  and Shift-Enter among them: each `handleDOMEvents.keydown`, then `handleKeyDown`. An editor
   *  with shared undo answers Undo and Redo through Yjs first (`withSharedUndoKeys`), and one with
   *  local undo through ProseMirror history first (`withLocalUndoKeys`). */
  press(chord: keyof typeof KEYS): void;
  depths(): { history: number; yjs: number };
  readonly ydoc: Y.Doc;
  /** The Y.Doc's whole state as one update, encoded by the harness's own Yjs, for a reader of the
   *  live document outside this process (pmdoc.Read in Go). */
  update(): Uint8Array;
}

/**
 * Runs `run` against the editor `createProofEditor` builds - Milkdown's presets, the collab
 * binding with both undo managers, and every plugin of the stack - in happy-dom, configured as
 * Dispatch's margin configures it, over `seed`: a string is parsed (with `options.blockSchema`
 * when given) into a new Y.Doc, and a Y.Doc is used as its caller seeded it. `options` adds to or
 * overrides that configuration (an `onMarkAction`, `access`, a `blockSchema`). The real stack
 * matters: plugins such as commonmark's hard-break mark cleaner append transactions after a mark
 * write, and only the whole stack shows what reaches each undo manager. `options.clientID`, when
 * given, is a new Y.Doc's client before its seed is written, so that two runs that make the same
 * edits write the same update bytes (an answer pmdoc's gen.ts records).
 */
export async function withMarksEditor(
  seed: string | Y.Doc,
  run: (editor: MarksEditor) => void | Promise<void>,
  options: Partial<Omit<CreateProofEditorOptions, "ydoc">> & { clientID?: number } = {}
): Promise<void> {
  const { clientID, ...editorOptions } = options;
  let ydoc: Y.Doc;
  if (typeof seed === "string") {
    ydoc = new Y.Doc();
    if (clientID !== undefined) ydoc.clientID = clientID;
    const { parseMarkdown } = await createHeadlessProof({ blockSchema: editorOptions.blockSchema });
    prosemirrorToYXmlFragment(parseMarkdown(seed), ydoc.getXmlFragment("prosemirror"));
  } else {
    ydoc = seed;
  }
  await withDomWindow(async (window) => {
    const root = window.document.body.appendChild(window.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc,
      ...editorOptions,
    });
    const { view } = handle;
    try {
      await run({
        depths: () => ({
          history: undoDepth(view.state),
          yjs: yUndoPluginKey.getState(view.state)?.undoManager.undoStack.length ?? -1,
        }),
        handle,
        press: (chord) => {
          const { key, ...held } = KEYS[chord];
          press(view, key, held);
        },
        update: () => Y.encodeStateAsUpdate(ydoc),
        view,
        ydoc,
      });
    } finally {
      // The editor's own teardown runs after its view's, and its plugins' teardown needs the DOM.
      await handle.destroy();
    }
  });
}

/** The text of the paragraph under the one the person types into. */
export const BELOW = "The paragraph below.";

/**
 * Runs `run` with the caret at the start of an empty paragraph above `BELOW`'s, as a person starts
 * a paragraph in a document that already holds one, so a range marked past the end of the
 * paragraph typed into lands in the next one.
 */
export async function withEmptyParagraph(run: (editor: MarksEditor) => void): Promise<void> {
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
export function type(view: EditorView, text: string): void {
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
export function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

/** The characters of `doc` that carry the mark named `markName`, in order. */
export function textUnder(doc: ProseMirrorNode, markName: string): string {
  let text = "";
  doc.descendants((node) => {
    if (node.isText && node.marks.some((mark) => mark.type.name === markName)) text += node.text;
    return true;
  });
  return text;
}

/** Records each dispatch from here on: the transaction dispatched, then those the plugins appended
 *  to it, applied as `EditorView.dispatch` applies them when no `dispatchTransaction` is set. */
export function recordDispatches(view: EditorView): (readonly Transaction[])[] {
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

/** The clipboard a reader's copy of a table's cells writes: `markdown` loaded by `setMarkdown`
 *  into an editor of the document service's block schema, and the cell selection a drag from the
 *  cell holding `from` to the cell holding `to` makes, copied (`copySelection`). */
export async function clipboardOfCells(
  markdown: string,
  from: string,
  to: string
): Promise<Required<Clipboard>> {
  const ydoc = new Y.Doc();
  try {
    let copied: Required<Clipboard> = { html: "", text: "" };
    await withMarksEditor(
      ydoc,
      ({ handle, view }) => {
        handle.setMarkdown(markdown);
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, from), cellHolding(doc, to));
        copied = copySelection(view);
      },
      { access: "edit", blockSchema: serverBlockSchema }
    );
    if (!copied.html.includes(`>${to}<`)) {
      throw new Error(
        `the copy of the cells from ${JSON.stringify(from)} to ${JSON.stringify(to)} wrote no clipboard HTML holding them`
      );
    }
    return copied;
  } finally {
    ydoc.destroy();
  }
}
