import { undoDepth } from "@milkdown/kit/prose/history";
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
 * "Z" with key code 90; prosemirror-keymap finds "Mod-Shift-z" through the key code.
 */
const KEYS = {
  "Mod-z": { key: "z", keyCode: 90, ctrlKey: true, shiftKey: false },
  "Mod-Shift-z": { key: "Z", keyCode: 90, ctrlKey: true, shiftKey: true },
  Backspace: { key: "Backspace", keyCode: 8, ctrlKey: false, shiftKey: false },
  Enter: { key: "Enter", keyCode: 13, ctrlKey: false, shiftKey: false },
} as const;

export interface MarksEditor {
  readonly handle: ProofEditorHandle;
  readonly view: EditorView;
  /** Presses Mod-z (undo) or Mod-Shift-z (redo), or a bare Backspace or Enter, in the editor, as a
   *  reader does: an editor with shared undo answers Mod-z and Mod-Shift-z through Yjs first
   *  (`withSharedUndoKeys`); in one with local undo the history keymap takes them, and the collab
   *  keymap, whose Yjs manager captures nothing (`connectWithLocalUndo`), when that one declines. */
  press(chord: keyof typeof KEYS): void;
  depths(): { history: number; yjs: number };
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
        handle,
        press: (chord) => {
          const event = new window.KeyboardEvent("keydown", {
            bubbles: true,
            cancelable: true,
            ...KEYS[chord],
          }) as unknown as KeyboardEvent;
          // What ProseMirror's own keydown listener does with the event: offer it to every
          // `handleDOMEvents` keydown handler, shared undo's among them, and where none takes it,
          // to every plugin's handleKeyDown in order. happy-dom does not deliver a synthetic
          // keydown to that listener, so the harness makes the calls itself.
          const taken = view.someProp(
            "handleDOMEvents",
            (handlers) => handlers.keydown?.(view, event) || event.defaultPrevented
          );
          if (taken) return;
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
