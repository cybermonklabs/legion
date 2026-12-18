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

/** The class `lib.css` hangs a peer's caret label with back from the caret, toward the line's
 *  start. */
const INWARD_LABEL_CLASS = "proof-collab-cursor__label--inward";

/**
 * y-prosemirror's peer-cursor plugin, except that a peer's caret is not drawn while it sits exactly
 * on the local caret of a focused editor, a caret's name label turns inward where it would pass
 * the end of the box it scrolls in, and ProseMirror reads the page before another reader's
 * awareness change redraws the editor.
 *
 * A peer's caret is a non-editable widget. When the local caret shares its position,
 * prosemirror-view puts the DOM caret directly beside that widget, and Chromium and WebKit then
 * drop or misplace what the local user types: a new line at the end of a code block, the start of
 * a code line, an empty code block. Firefox is unaffected. The local caret already marks that
 * spot, so the peer's caret reappears as soon as the two part. An unfocused editor has no DOM
 * caret, only a stale selection, so it draws every peer; y-prosemirror republishes the local
 * cursor on focusin and focusout, and that awareness change redraws the decorations. The update
 * that installs this plugin into a running editor is read as a focused editor's, since the plugin
 * has no view to ask yet, and the plugin's first view draws an unfocused editor once more. That
 * install calls no plugin view's `update`, so y-prosemirror has published no cursor of the
 * editor's, and its focusout then republishes nothing; a blur dispatches no transaction either.
 * So the plugin also redraws the decorations once an editor has lost the focus.
 * Everything else — the awareness updates, the peer's selection highlight, the builders — is
 * y-prosemirror's own plugin.
 *
 * Why the page is read first. y-prosemirror answers each awareness change with a transaction
 * that changes nothing but its plugin's state (its cursor plugin's `awarenessListener`:
 * `setMeta(view, yCursorPluginKey, { awarenessUpdated: true })`), and the redraw of the
 * decorations that transaction changes has ProseMirror write the selection it holds over the
 * page's. So for an awareness change of another reader's, this plugin has ProseMirror read the
 * page first (`readThePage`), and the redraw then writes the caret the page already shows. Its
 * listener is added before y-prosemirror's own, which `peerCursorsView` adds, because lib0's
 * `Observable.emit` calls the listeners in the order they were added.
 *
 * The read is made only where `canReadTheCaret` says the page's caret may be read, for the
 * reasons it gives. The editor's own cursor publish (origin `"local"`) is left alone:
 * y-prosemirror makes it from its plugin view's `update`, inside ProseMirror's view update, where
 * a dispatch would nest in the update under way. An awareness change reaches the editor outside
 * any Yjs transaction, so the transaction the read dispatches is never written into another
 * person's change (`./caret-through-their-changes.ts` says why that matters).
 */
export function collabCursorPlugin(awareness: Awareness): Plugin {
  const labels = new Set<HTMLElement>();
  const peerCursors: Plugin = yCursorPlugin(awareness, {
    cursorBuilder: (user) => {
      const caret = collabCursorBuilder(user);
      const label = caret.querySelector<HTMLElement>(".proof-collab-cursor__label");
      if (label !== null) labels.add(label);
      return caret;
    },
    selectionBuilder: collabSelectionBuilder,
  });
  const peerCursorsView = peerCursors.spec.view;
  if (peerCursorsView === undefined) throw new Error("y-prosemirror's cursor plugin has no view");
  let editor: EditorView | undefined;
  return new Plugin({
    ...peerCursors.spec,
    props: {
      ...peerCursors.spec.props,
      // The update that installs this plugin into a running editor (`./lib.ts`'s
      // `installCollabCursorsWhenReady`) reads these decorations before ProseMirror makes the
      // plugin's view, so with no editor to ask yet they are read as a focused editor's.
      decorations: (state) =>
        editor === undefined || editor.hasFocus()
          ? peerDecorationsAwayFromCaret(state)
          : yCursorPluginKey.getState(state),
    },
    view: (view) => {
      // The update that made the plugin's first view left out a peer on an unfocused editor's
      // selection, so that view draws it once more. ProseMirror makes the plugin's view again each
      // time the plugin set changes, and by then the decorations already drew every peer.
      if (editor === undefined && !view.hasFocus()) queueMicrotask(() => redrawPeers(view));
      editor = view;
      // The decorations a focused editor drew leave out a peer on its caret, and nothing else
      // redraws them at a blur after an install (the header says why), so the editor that has
      // lost the focus draws that peer once more.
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
      const placement = labelPlacement(view, labels);
      return {
        update: (updated, previous) => {
          peers.update?.(updated, previous);
          placement.schedule();
        },
        destroy: () => {
          view.dom.removeEventListener("focusout", redrawOnBlur);
          awareness.off("change", readThePageFirst);
          placement.destroy();
          peers.destroy?.();
        },
      };
    },
  });
}

/** Has `view` draw its peers' carets again, with the transaction y-prosemirror's own awareness
 *  listener dispatches for that, unless the view is gone. */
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

/**
 * Decides, for each peer's caret label the editor draws, which way it hangs from its caret.
 *
 * Upstream's label (`collab-cursors.ts`) is placed absolutely at the caret and hangs toward the
 * line's end, one line of up to 200 px. With the caret near a line's end it passed the end of the
 * box the editor scrolls in, and that box scrolled sideways for as long as the caret stood there.
 * Where the label would pass the end of the nearest box that clips or scrolls it, and hanging back
 * toward the line's start keeps it inside that box, it takes `INWARD_LABEL_CLASS`, which mirrors
 * it about the caret (`lib.css`); its look and its whole name stay as they were. Where neither way
 * fits, it keeps upstream's way, which a scroll still reaches, rather than lose its start to the
 * box's edge.
 *
 * A widget's DOM is made by its decoration's `toDOM`, before it is laid out, so the decision is
 * read in the next animation frame after any update that may have moved a caret or redrawn a
 * label, and after the editor or a label's box resizes: every read first, in one layout the
 * frame needs anyway, then every class write. An editor no peer's caret is in reads nothing.
 * prosemirror-view ignores what changes inside a widget, so the class is no edit.
 * A caret inside a hidden block has no visible label, so it reads no box.
 */
function labelPlacement(
  view: EditorView,
  labels: Set<HTMLElement>
): { schedule(): void; destroy(): void } {
  const editorWindow = view.dom.ownerDocument.defaultView;
  if (editorWindow === null) return { destroy: () => {}, schedule: () => {} };
  let frame: number | undefined;
  let watched = new Set<Element>();
  const place = () => {
    frame = undefined;
    if (view.isDestroyed) return;
    const placed: Array<{ label: HTMLElement; box: Element | null; inward: boolean }> = [];
    for (const label of labels) {
      if (view.dom.contains(label)) placed.push({ label, ...labelFit(label, editorWindow) });
      else labels.delete(label);
    }
    for (const { inward, label } of placed) label.classList.toggle(INWARD_LABEL_CLASS, inward);
    const boxes = new Set<Element>();
    for (const { box } of placed) if (box !== null && box !== view.dom) boxes.add(box);
    for (const box of watched) if (!boxes.has(box)) resizes.unobserve(box);
    for (const box of boxes) if (!watched.has(box)) resizes.observe(box);
    watched = boxes;
  };
  const schedule = () => {
    if (frame !== undefined || view.isDestroyed) return;
    if (labels.size === 0 && watched.size === 0) return;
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

/**
 * Whether `label` hangs inward, and the box it is held inside (null for the window). The label is
 * as wide either way, since it never wraps, and upstream's `left: -1px` puts its start at the
 * middle of the caret's 2 px bar, where the inward rule puts its end.
 */
function labelFit(
  label: HTMLElement,
  editorWindow: Window
): { box: Element | null; inward: boolean } {
  const caret = label.parentElement;
  if (caret === null || foldAnchor(caret) !== caret) return { box: null, inward: false };
  const { box, end, start } = unscrolledBox(caret, editorWindow);
  const bar = caret.getBoundingClientRect();
  const at = bar.left + bar.width / 2;
  const { width } = label.getBoundingClientRect();
  return { box, inward: at + width > end && at - width >= start };
}

/**
 * The nearest box around `element` that clips or scrolls it sideways, and where that box's
 * content starts and ends unscrolled, in the window's coordinates: what a label may fill without
 * the box scrolling sideways. With no such box below the body, the window's own width.
 */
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
