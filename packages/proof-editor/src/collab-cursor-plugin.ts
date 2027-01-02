import { type EditorState, Plugin } from "@milkdown/kit/prose/state";
import type { DecorationSet, EditorView } from "@milkdown/kit/prose/view";
import {
  collabCursorBuilder,
  collabSelectionBuilder,
} from "proof-sdk-upstream/src/editor/plugins/collab-cursors";
import { yCursorPlugin, yCursorPluginKey } from "y-prosemirror";
import type { Awareness } from "y-protocols/awareness";
import { foldAnchor } from "./fold-anchor";
import { canReadTheCaret, readThePage } from "./progressive-build";

const INWARD_LABEL_CLASS = "proof-collab-cursor__label--inward";

export function collabCursorPlugin(awareness: Awareness): Plugin {
  const peerCursors: Plugin = yCursorPlugin(awareness, {
    cursorBuilder: collabCursorBuilder,
    selectionBuilder: collabSelectionBuilder,
  });
  const peerCursorsView = peerCursors.spec.view;
  if (peerCursorsView === undefined) throw new Error("y-prosemirror's cursor plugin has no view");
  let editor: EditorView | undefined;
  return new Plugin({
    ...peerCursors.spec,
    props: {
      ...peerCursors.spec.props,
      decorations: (state) =>
        editor === undefined || editor.hasFocus()
          ? peerDecorationsAwayFromCaret(state)
          : yCursorPluginKey.getState(state),
    },
    view: (view) => {
      if (editor === undefined && !view.hasFocus()) queueMicrotask(() => redrawPeers(view));
      editor = view;
      const redrawOnBlur = (): void => {
        queueMicrotask(() => {
          if (!view.hasFocus()) redrawPeers(view);
        });
      };
      view.dom.addEventListener("focusout", redrawOnBlur);
      const readThePageFirst = (_changes: unknown, origin: unknown): void => {
        if (origin === "local" || !canReadTheCaret(view)) return;
        readThePage(view);
      };
      awareness.on("change", readThePageFirst);
      const peers = peerCursorsView(view);
      const labels = labelPlacement(view);
      return {
        update: (updated, previous) => {
          peers.update?.(updated, previous);
          labels.schedule();
        },
        destroy: () => {
          view.dom.removeEventListener("focusout", redrawOnBlur);
          awareness.off("change", readThePageFirst);
          labels.destroy();
          peers.destroy?.();
        },
      };
    },
  });
}

function redrawPeers(view: EditorView): void {
  if (!view.isDestroyed) {
    view.dispatch(view.state.tr.setMeta(yCursorPluginKey, { awarenessUpdated: true }));
  }
}

function peerDecorationsAwayFromCaret(state: EditorState): DecorationSet | undefined {
  const peers: DecorationSet | undefined = yCursorPluginKey.getState(state);
  const { selection } = state;
  if (peers === undefined || !selection.empty) return peers;
  const { head } = selection;
  const atCaret = peers.find(head, head).filter(({ from, to }) => from === head && to === head);
  return atCaret.length === 0 ? peers : peers.remove(atCaret);
}

function labelPlacement(view: EditorView): { schedule(): void; destroy(): void } {
  const editorWindow = view.dom.ownerDocument.defaultView;
  if (editorWindow === null) return { destroy: () => {}, schedule: () => {} };
  let frame: number | undefined;
  let watched = new Set<Element>();
  const place = () => {
    frame = undefined;
    if (view.isDestroyed) return;
    const labels = view.dom.querySelectorAll<HTMLElement>(".proof-collab-cursor__label");
    const placed = Array.from(labels, (label) => ({
      label,
      ...labelFit(label, view.dom, editorWindow),
    }));
    for (const { inward, label } of placed) label.classList.toggle(INWARD_LABEL_CLASS, inward);
    const boxes = new Set<Element>();
    for (const { box } of placed) if (box !== null && box !== view.dom) boxes.add(box);
    for (const box of watched) if (!boxes.has(box)) resizes.unobserve(box);
    for (const box of boxes) if (!watched.has(box)) resizes.observe(box);
    watched = boxes;
  };
  const schedule = () => {
    if (frame !== undefined || view.isDestroyed) return;
    const peers: DecorationSet | undefined = yCursorPluginKey.getState(view.state);
    if (peers === undefined || peers.find().length === 0) return;
    frame = editorWindow.requestAnimationFrame(place);
  };
  const resizes = new editorWindow.ResizeObserver(schedule);
  resizes.observe(view.dom);
  schedule();
  return {
    destroy: () => {
      if (frame !== undefined) editorWindow.cancelAnimationFrame(frame);
      resizes.disconnect();
    },
    schedule,
  };
}

function labelFit(
  label: HTMLElement,
  editor: HTMLElement,
  editorWindow: Window
): { box: Element | null; inward: boolean } {
  const caret = label.parentElement;
  if (caret === null || foldAnchor(caret) !== caret) return { box: null, inward: false };
  const { box, end, start } = unscrolledBox(caret, editorWindow);
  const edges = editor.getBoundingClientRect();
  const bar = caret.getBoundingClientRect();
  const at = bar.left + bar.width / 2;
  const { width } = label.getBoundingClientRect();
  return {
    box,
    inward: at + width > Math.min(end, edges.right) && at - width >= Math.max(start, edges.left),
  };
}

function unscrolledBox(
  element: Element,
  editorWindow: Window
): { box: Element | null; end: number; start: number } {
  const { body, documentElement } = element.ownerDocument;
  for (let box = element.parentElement; box !== null && box !== body; box = box.parentElement) {
    if (editorWindow.getComputedStyle(box).overflowX === "visible") continue;
    const start = box.getBoundingClientRect().left + box.clientLeft - box.scrollLeft;
    return { box, end: start + box.clientWidth, start };
  }
  const start = -editorWindow.scrollX;
  return { box: null, end: start + documentElement.clientWidth, start };
}
