import { expect } from "bun:test";
import { undoDepth } from "@milkdown/kit/prose/history";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment, yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import {
  type CreateProofEditorOptions,
  createProofEditor,
  type ProofEditorHandle,
} from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";
import { withDomGlobals } from "./paste";

/**
 * The keydown each chord `press` sends, as a browser reports it. A browser reports Shift+Z as key
 * "Z" with key code 90; prosemirror-keymap finds "Mod-Shift-z" through the key code.
 */
const KEYS = {
  "Mod-z": { key: "z", keyCode: 90, ctrlKey: true, shiftKey: false },
  "Mod-Shift-z": { key: "Z", keyCode: 90, ctrlKey: true, shiftKey: true },
  "Mod-y": { key: "y", keyCode: 89, ctrlKey: true, shiftKey: false },
  Backspace: { key: "Backspace", keyCode: 8, ctrlKey: false, shiftKey: false },
  Enter: { key: "Enter", keyCode: 13, ctrlKey: false, shiftKey: false },
  "Shift-Enter": { key: "Enter", keyCode: 13, ctrlKey: false, shiftKey: true },
  Tab: { key: "Tab", keyCode: 9, ctrlKey: false, shiftKey: false },
  "Shift-Tab": { key: "Tab", keyCode: 9, ctrlKey: false, shiftKey: true },
} as const;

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
 * itself.
 */
export function typeText(view: EditorView, text: string): void {
  const { from, to } = view.state.selection;
  const deflt = () => view.state.tr.insertText(text);
  if (!view.someProp("handleTextInput", (handle) => handle(view, from, to, text, deflt))) {
    view.dispatch(deflt());
  }
}

export interface MarksEditor {
  readonly handle: ProofEditorHandle;
  readonly view: EditorView;
  /** Offers the key to the view and plugins, a bare Backspace, Enter and Shift-Enter among them.
   *  Mod+Z takes ProseMirror history first in local mode; in shared mode it takes Yjs first,
   *  falling back to ProseMirror on an empty stack. */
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
 * Dispatch's margin configures it, over a Y.Doc seeded with `markdown` (parsed with
 * `options.blockSchema` when given); `options` adds to or overrides that configuration (an
 * `onMarkAction`, `access`, a `blockSchema`). The real stack matters:
 * plugins such as commonmark's hard-break mark cleaner append transactions after a mark write, and
 * only the whole stack shows what reaches each undo manager. `options.clientID`, when given, is
 * the Y.Doc's client before its seed is written, so that two runs that make the same edits write
 * the same update bytes (an answer pmdoc's gen.ts records).
 */
export async function withMarksEditor(
  markdown: string,
  run: (editor: MarksEditor) => void | Promise<void>,
  options: Partial<CreateProofEditorOptions> & { clientID?: number } = {}
): Promise<void> {
  const { clientID, ...editorOptions } = options;
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: editorOptions.blockSchema });
  const ydoc = new Y.Doc();
  if (clientID !== undefined) ydoc.clientID = clientID;
  prosemirrorToYXmlFragment(parseMarkdown(markdown), ydoc.getXmlFragment("prosemirror"));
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
          const event = keyEvent(chord);
          view.someProp("handleKeyDown", (handleKeyDown) => handleKeyDown(view, event));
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
