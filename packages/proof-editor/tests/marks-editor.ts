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
import { withDomGlobals } from "./paste";

/**
 * The keydown each chord `press` sends, as a browser reports it. A browser reports Shift+Z as key
 * "Z" with key code 90; prosemirror-keymap finds "Mod-Shift-z" through the key code. With Caps
 * Lock on it reports Shift+Z as key "z": prosemirror-keymap finds "Mod-Shift-z" by that name, and
 * then "Mod-z" where that binding declines the key.
 */
const KEYS = {
  "Mod-z": { key: "z", keyCode: 90, ctrlKey: true, shiftKey: false },
  "Mod-Shift-z": { key: "Z", keyCode: 90, ctrlKey: true, shiftKey: true },
  "Mod-Shift-z with Caps Lock": { key: "z", keyCode: 90, ctrlKey: true, shiftKey: true },
  "Mod-y": { key: "y", keyCode: 89, ctrlKey: true, shiftKey: false },
  Backspace: { key: "Backspace", keyCode: 8, ctrlKey: false, shiftKey: false },
  Enter: { key: "Enter", keyCode: 13, ctrlKey: false, shiftKey: false },
  Tab: { key: "Tab", keyCode: 9, ctrlKey: false, shiftKey: false },
  "Shift-Tab": { key: "Tab", keyCode: 9, ctrlKey: false, shiftKey: true },
} as const;

/**
 * Offers a keydown of `key`, with the modifiers and key code `held` gives, to `view` as
 * ProseMirror's own keydown listener does: to every `handleDOMEvents` keydown handler, shared or
 * local undo's among them, and where none takes it or prevents it and the view is editable, to
 * every plugin's `handleKeyDown` in order. A key a keymap takes is prevented. happy-dom does not
 * deliver a synthetic keydown to that listener, so the harness makes the calls itself. True where
 * a handler or a keymap took the key.
 */
export function press(view: EditorView, key: string, held: KeyboardEventInit): boolean {
  const event = new window.KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    key,
    ...held,
  });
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
  /** Presses Mod-z (undo), Mod-Shift-z or Mod-y (redo), or a bare Backspace or Enter, in the
   *  editor, as a reader does (`press`): an editor with shared undo answers Undo and Redo through
   *  Yjs first (`withSharedUndoKeys`), and one with local undo through ProseMirror history first
   *  (`withLocalUndoKeys`). */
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
          const { key, ...held } = KEYS[chord];
          press(view, key, held);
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
