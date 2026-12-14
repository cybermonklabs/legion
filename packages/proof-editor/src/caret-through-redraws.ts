import {
  type EditorState,
  Plugin,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { canReadTheCaret, pageSelectionProseMirrorWouldTake } from "./progressive-build";

/** A caret's two ends, as positions of `state`'s document. */
interface Caret {
  readonly state: EditorState;
  readonly anchor: number;
  readonly head: number;
}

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
 * that caret, ProseMirror wrote over it, and this sets it as the editor's selection. A
 * transaction that sets the selection keeps its own.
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
 * Why not while the editable takes the focus. Until the script the focus came in ends, the page's
 * selection is the one from before the focus: `EditorView.focus()` writes the selection its caller
 * asked for only after the focus event, and a click's caret comes after it too
 * (`./caret-on-focus.ts` waits a microtask for the same reason). A transaction a focus handler
 * dispatches, as the reference plugins do, would otherwise take that older caret.
 *
 * Why the guards. Only where `canReadTheCaret` says the page's caret may be read, for the reasons
 * it gives, and only where `pageSelectionProseMirrorWouldTake` answers a selection, one
 * ProseMirror would take if it read the page now. `pageSelectionProseMirrorWouldTake` calls the
 * `createSelectionBetween` props, which run other plugins' code: on a throw this warns and leaves
 * the caret to ProseMirror.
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
  const readUnread = (view: EditorView) => {
    try {
      return pageSelectionProseMirrorWouldTake(view);
    } catch (error) {
      console.warn("caretThroughRedrawsPlugin: could not read the page's selection", error);
      return null;
    }
  };
  const putBack = (view: EditorView) => {
    const caret = lost;
    lost = undefined;
    if (caret === undefined || view.isDestroyed || view.state !== caret.state) return;
    const { doc, tr } = caret.state;
    view.dispatch(
      tr.setSelection(TextSelection.between(doc.resolve(caret.anchor), doc.resolve(caret.head)))
    );
  };
  return new Plugin({
    view: (view) => {
      drawn = view;
      return {
        update: (view) => {
          const caret = unread;
          unread = undefined;
          if (caret === undefined || view.state !== caret.state || !canReadTheCaret(view)) return;
          if (readUnread(view) !== undefined) return;
          const { selection } = view.state;
          if (selection.anchor === caret.anchor && selection.head === caret.head) return;
          lost = caret;
          queueMicrotask(() => putBack(view));
        },
        destroy: () => {
          drawn = undefined;
          unread = undefined;
          lost = undefined;
        },
      };
    },
    props: {
      handleDOMEvents: {
        focus: () => {
          focusing = true;
          queueMicrotask(() => {
            focusing = false;
          });
          return false;
        },
      },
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
      if (view === undefined || focusing || view.state !== oldState) return null;
      if (!canReadTheCaret(view)) return null;
      const page = readUnread(view);
      if (page === undefined || page === null) return null;
      unread = carry({ state: oldState, ...page }, transactions, newState);
      return null;
    },
  });
});
