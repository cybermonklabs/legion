import { undoDepth } from "@milkdown/kit/prose/history";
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
  withDomGlobals(["KeyboardEvent"], () => view.dispatchEvent(event));
  return event;
}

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

export function words(handle: ProofEditorHandle): string {
  return handle.getMarkdown().replace(/<\/?span[^>]*>/g, "");
}

export interface MarksEditor {
  readonly handle: ProofEditorHandle;
  readonly view: EditorView;
  press(chord: keyof typeof KEYS): void;
  depths(): { history: number; yjs: number };
  readonly ydoc: Y.Doc;
}

export async function withMarksEditor(
  seed: string | Y.Doc,
  run: (editor: MarksEditor) => void | Promise<void>,
  options: Partial<Omit<CreateProofEditorOptions, "ydoc">> = {}
): Promise<void> {
  let ydoc: Y.Doc;
  if (typeof seed === "string") {
    ydoc = new Y.Doc();
    const { parseMarkdown } = await createHeadlessProof({ blockSchema: options.blockSchema });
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
      await handle.destroy();
    }
  });
}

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
