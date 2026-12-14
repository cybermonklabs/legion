import {
  type EditorState,
  Plugin,
  type Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { aPressIsDown, canReadTheCaret, readTheUnreadCaret } from "./progressive-build";

/** A caret's two ends, as positions of `state`'s document. */
interface Caret {
  readonly state: EditorState;
  readonly anchor: number;
  readonly head: number;
}

const PLUGIN = "caretThroughRedrawsPlugin";

/**
 * Puts back the caret the browser shows where an update of the editor wrote ProseMirror's older
 * selection over it, after the reader moved the caret and before ProseMirror read the move.
 *
 * What ProseMirror writes over. A click puts the browser's caret where the reader pressed, and the
 * browser reports it later, in a `selectionchange`, which is when ProseMirror reads it
 * (`readThePage` in `./progressive-build.ts` says when). An update in between that redraws any
 * part of the document, such as one whose decorations changed, makes prosemirror-view write
 * `view.state.selection`, the caret from before the click, over the page's (`updateStateInner`
 * calls `selectionToDOM` once the mouse button is up). The report then finds the editor's own
 * caret, and the click is lost. `./caret-through-their-changes.ts` keeps the caret through
 * another person's change, and the build reads the page before each write of its own; this
 * keeps it through every other transaction.
 *
 * What this does. Before a transaction that sets no selection is drawn, it reads the page's
 * selection where that is one ProseMirror has not read and would take, and carries it through the
 * transaction's changes. Once the view has drawn the transaction, where the page no longer shows
 * that caret, ProseMirror wrote over it, and this sets it as the editor's selection, as
 * ProseMirror's own read of the page makes one (`selectionBetween`): through the
 * `createSelectionBetween` props, which a gap cursor and a table's cell range come from, else as
 * a text selection. A transaction that sets the selection keeps its own.
 *
 * Why after the update, and only where it wrote. Only the update knows whether it writes a
 * selection, and an update that redraws nothing writes none: the page's caret then stays unread
 * until ProseMirror reads it, as without this. The keys that act at a caret ProseMirror has not
 * read are read in that window (`./caret-before-enter.ts`, and prosemirror-view's own read before
 * a key, `patches/prosemirror-view@1.42.3.patch`), so a read of the caret on every transaction
 * would change what they do.
 *
 * Why a microtask. Setting the caret dispatches, and a dispatch inside a plugin view's update would
 * give the plugin views after this one the update it starts before the one they are in. The
 * microtask runs when the script that dispatched ends, before the browser's report of the caret,
 * which comes in a task of its own. A transaction drawn before it is carried into the caret's
 * positions, and one that sets the selection decides it.
 *
 * Why the caret is read against the view's state. `pageSelectionProseMirrorWouldTake` reads
 * positions of the view's drawn document, which is `oldState`'s only in the first round of
 * `appendTransaction`, as `view.state.apply` calls it; a later round, after another plugin
 * appended a transaction, starts from a state the view has not drawn, and carries the caret the
 * first round read.
 *
 * Where it reads nothing: wherever ProseMirror's own read of the page does not decide the caret.
 * - While a DOM change is in flight, waiting in ProseMirror's DOM observer or being applied, as an
 *   input rule's transaction is, which ProseMirror dispatches inside its read of the change: the
 *   page then holds text the document does not, and a position read off it names another place
 *   (`canReadTheCaret`).
 * - While the reader composes (`canReadTheCaret`), and while the editor has no focus.
 * - While a mouse button is down on the editable (`aPressIsDown`): ProseMirror's press handling
 *   decides the caret on `mouseup`, and a drag's range as it goes.
 * - While the editable takes the focus. Until the script the focus came in ends, the page's
 *   selection is the one from before the focus: `EditorView.focus()` writes the selection its
 *   caller asked for only after the focus event, and a click's caret comes after it too
 *   (`./caret-on-focus.ts` waits a microtask for the same reason). A transaction a focus handler
 *   dispatches, as the reference plugins do, would otherwise take that older caret. The guard
 *   goes up in the capture phase at the editor's root, before any focus handler of the editable
 *   runs, whatever the order of the plugins whose handlers ProseMirror calls.
 * - Where `pageSelectionProseMirrorWouldTake` answers no selection, for the reasons it gives.
 *
 * Why the catches. `pageSelectionProseMirrorWouldTake` and the put-back call the
 * `createSelectionBetween` props, which run other plugins' code: on a throw this warns and leaves
 * the caret to ProseMirror (`readTheUnreadCaret` says which prop throws).
 */
export const caretThroughRedrawsPlugin = $prose(() => {
  let drawn: EditorView | undefined;
  let focusing = false;
  // The page's caret, unread, carried into the state the view draws next.
  let unread: Caret | undefined;
  // The caret that state's update wrote over, carried until the microtask puts it back.
  let lost: Caret | undefined;
  const carry = (caret: Caret, transactions: readonly Transaction[], state: EditorState): Caret => {
    const map = (pos: number) =>
      transactions.reduce((at, transaction) => transaction.mapping.map(at), pos);
    return { state, anchor: map(caret.anchor), head: map(caret.head) };
  };
  const putBack = (view: EditorView) => {
    const caret = lost;
    lost = undefined;
    if (caret === undefined || view.isDestroyed || view.state !== caret.state) return;
    const { doc, tr } = caret.state;
    const $anchor = doc.resolve(caret.anchor);
    const $head = doc.resolve(caret.head);
    let selection: Selection;
    try {
      selection =
        view.someProp("createSelectionBetween", (create) => create(view, $anchor, $head)) ??
        TextSelection.between($anchor, $head);
    } catch (error) {
      console.warn(`${PLUGIN}: could not make the page's selection`, error);
      return;
    }
    view.dispatch(tr.setSelection(selection));
  };
  return new Plugin({
    view: (view) => {
      drawn = view;
      const root = view.root;
      const takesTheFocus = (event: Event): void => {
        if (event.target !== view.dom) return;
        focusing = true;
        queueMicrotask(() => {
          focusing = false;
        });
      };
      root.addEventListener("focus", takesTheFocus, true);
      return {
        update: (view) => {
          const caret = unread;
          unread = undefined;
          if (caret === undefined || view.state !== caret.state || !canReadTheCaret(view)) return;
          // The page still shows a caret ProseMirror has not read, or its read threw (null):
          // ProseMirror reads the caret itself.
          if (readTheUnreadCaret(view, PLUGIN) !== undefined) return;
          const { selection } = view.state;
          if (selection.anchor === caret.anchor && selection.head === caret.head) return;
          lost = caret;
          queueMicrotask(() => putBack(view));
        },
        destroy: () => {
          root.removeEventListener("focus", takesTheFocus, true);
          drawn = undefined;
          unread = undefined;
          lost = undefined;
        },
      };
    },
    appendTransaction: (transactions, oldState, newState) => {
      const setsSelection = transactions.some((transaction) => transaction.selectionSet);
      if (lost !== undefined) {
        lost =
          !setsSelection && lost.state === oldState
            ? carry(lost, transactions, newState)
            : undefined;
      }
      const caret = unread;
      unread = undefined;
      if (setsSelection) return null;
      if (caret !== undefined && caret.state === oldState) {
        unread = carry(caret, transactions, newState);
        return null;
      }
      const view = drawn;
      if (view === undefined || focusing || view.state !== oldState || aPressIsDown(view)) {
        return null;
      }
      const page = readTheUnreadCaret(view, PLUGIN);
      if (page === undefined || page === null) return null;
      unread = carry({ state: oldState, ...page }, transactions, newState);
      return null;
    },
  });
});
