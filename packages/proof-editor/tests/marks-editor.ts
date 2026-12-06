import { redoDepth, undoDepth } from "@milkdown/kit/prose/history";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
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

/**
 * The keydown each chord `press` sends, as a browser reports it. A browser reports Shift+Z as key
 * "Z" with key code 90; prosemirror-keymap finds "Mod-Shift-z" through the key code. Mod-y is
 * Milkdown's other redo key. Mod-a selects the whole document (prosemirror-commands'
 * `selectAll`), Shift-Enter writes a hard break, and Mod-b, Mod-i and Mod-e toggle strong,
 * emphasis and inline code over the selection, as Milkdown's commonmark keymap binds them.
 */
const KEYS = {
  "Mod-z": { key: "z", keyCode: 90, ctrlKey: true, shiftKey: false },
  "Mod-Shift-z": { key: "Z", keyCode: 90, ctrlKey: true, shiftKey: true },
  // Chromium reports Playwright's ControlOrMeta+Shift+z as key "z" with Shift held: Playwright's
  // key name "z" is the unshifted key, whichever modifiers are down (playwright-core's
  // `buildLayoutClosure`). prosemirror-keymap finds "Mod-Shift-z" by that key itself, and where
  // every command bound there declines, it looks the key up again without its Shift, as "Mod-z".
  "Mod-Shift-z as key z": { key: "z", keyCode: 90, ctrlKey: true, shiftKey: true },
  "Mod-y": { key: "y", keyCode: 89, ctrlKey: true, shiftKey: false },
  "Mod-a": { key: "a", keyCode: 65, ctrlKey: true, shiftKey: false },
  "Mod-b": { key: "b", keyCode: 66, ctrlKey: true, shiftKey: false },
  "Mod-i": { key: "i", keyCode: 73, ctrlKey: true, shiftKey: false },
  "Mod-e": { key: "e", keyCode: 69, ctrlKey: true, shiftKey: false },
  Backspace: { key: "Backspace", keyCode: 8, ctrlKey: false, shiftKey: false },
  Enter: { key: "Enter", keyCode: 13, ctrlKey: false, shiftKey: false },
  "Shift-Enter": { key: "Enter", keyCode: 13, ctrlKey: false, shiftKey: true },
  Tab: { key: "Tab", keyCode: 9, ctrlKey: false, shiftKey: false },
  "Shift-Tab": { key: "Tab", keyCode: 9, ctrlKey: false, shiftKey: true },
} as const;

export type Chord = keyof typeof KEYS;

export function keyEvent(chord: Chord): KeyboardEvent {
  return new window.KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    ...KEYS[chord],
  });
}

/** `text` typed one character at a time at the selection as ProseMirror's keypress listener
 *  does: every `handleTextInput` first, then its own `insertText` over the selection when none
 *  takes it, as a keyboard does; each transaction takes `time` when it is given. happy-dom does
 *  not deliver a synthetic keypress to that listener, so the harness makes the calls itself. */
export function typeText(view: EditorView, text: string, time?: number): void {
  for (const character of text) {
    const { from, to } = view.state.selection;
    const insert = () => {
      const tr = view.state.tr.insertText(character, from, to);
      return time === undefined ? tr : tr.setTime(time);
    };
    if (!view.someProp("handleTextInput", (handle) => handle(view, from, to, character, insert))) {
      view.dispatch(insert());
    }
  }
}

/** The text of each textblock of `doc`, in document order. */
export function texts(doc: ProseMirrorNode): string[] {
  const out: string[] = [];
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    out.push(node.textContent);
    return false;
  });
  return out;
}

/** Runs the microtasks queued so far, and those they queue. */
export async function microtasks(): Promise<void> {
  for (let round = 0; round < 3; round += 1) await Promise.resolve();
}

export interface MarksEditor {
  readonly handle: ProofEditorHandle;
  readonly view: EditorView;
  /** Presses one of `KEYS`' chords in the editor, offering its keydown to the view and its
   *  plugins as a reader's key does: Mod-z takes ProseMirror history first in local mode; in
   *  shared mode it takes Yjs first, falling back to ProseMirror on an empty stack. */
  press(chord: Chord): void;
  depths(): { history: number; yjs: number };
  /** The two redo depths: prosemirror-history's (`redoDepth`) and the Y.UndoManager's redo
   *  stack. */
  redoDepths(): { history: number; yjs: number };
  readonly ydoc: Y.Doc;
}

/**
 * Runs `run` against the editor `createProofEditor` builds - Milkdown's presets, the collab
 * binding with both undo managers, and every plugin of the stack - in happy-dom, configured as
 * Dispatch's margin configures it, over a Y.Doc seeded with `markdown` (parsed with
 * `options.blockSchema` when given); `options` adds to or overrides that configuration (an
 * `onMarkAction`, `access`, a `blockSchema`). The real stack matters:
 * plugins such as commonmark's hard-break mark cleaner append transactions after a mark write, and
 * only the whole stack shows what reaches each undo manager.
 */
export async function withMarksEditor(
  markdown: string,
  run: (editor: MarksEditor) => void | Promise<void>,
  options: Partial<CreateProofEditorOptions> = {}
): Promise<void> {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: options.blockSchema });
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(markdown), ydoc.getXmlFragment("prosemirror"));
  await withDomWindow(async (window) => {
    const root = window.document.body.appendChild(window.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc,
      ...options,
    });
    const { view } = handle;
    try {
      await run({
        depths: () => ({
          history: undoDepth(view.state),
          yjs: yUndoPluginKey.getState(view.state)?.undoManager.undoStack.length ?? -1,
        }),
        redoDepths: () => ({
          history: redoDepth(view.state),
          yjs: yUndoPluginKey.getState(view.state)?.undoManager.redoStack.length ?? -1,
        }),
        handle,
        press: (chord) => {
          const event = keyEvent(chord);
          view.someProp("handleKeyDown", (handleKeyDown) => handleKeyDown(view, event));
        },
        view,
        ydoc,
      });
    } finally {
      // The editor's own teardown runs after its view's, and its plugins' teardown needs the DOM.
      await handle.destroy();
    }
  });
}
