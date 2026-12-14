import { type EditorState, Plugin, type Selection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { readTheUnreadCaret, selectionBetween } from "./progressive-build";

/** A caret's two ends, as positions of `state`'s document. */
interface Caret {
  readonly state: EditorState;
  readonly anchor: number;
  readonly head: number;
}

const PLUGIN = "caretThroughRedrawsPlugin";

/**
 * Puts back the caret the browser shows where a redraw of the editor wrote ProseMirror's older
 * selection over it, after the reader moved the caret and before ProseMirror read the move.
 *
 * What ProseMirror writes over. A click puts the browser's caret where the reader pressed, and the
 * browser reports it later, in a `selectionchange`, which is when ProseMirror reads it
 * (`readThePage` in `./progressive-build.ts` says when). An update in between that redraws any
 * part of the document, such as one whose decorations changed, makes prosemirror-view write
 * `view.state.selection`, the caret from before the click, over the page's (`updateStateInner`
 * calls `selectionToDOM`, also while the click's button is still down: it holds back only for a
 * press it leaves to the browser, `delaySelUpdate`). The report then finds the editor's own caret,
 * and the click is lost.
 *
 * Which transactions. Only those that change neither the document nor the selection: redraws of
 * decorations, such as a mark's glow ending, the outline controls following the pointer, or
 * another reader's caret moving (an awareness update). A transaction that changes the document -
 * the reader's own typing, an input rule, another person's edit - leaves the caret to
 * ProseMirror's own read of the page, and another person's edit to
 * `./caret-through-their-changes.ts`; one that sets the selection keeps its own. A batch of
 * transactions with either kind among them also drops any caret this holds.
 *
 * What this does. Before such a transaction is drawn, it reads the page's selection where that is
 * one ProseMirror has not read and would take. Once the view has drawn the transaction, where the
 * page no longer shows that caret, ProseMirror wrote over it, and this sets it as the editor's
 * selection, as ProseMirror's own read of the page makes one (`selectionBetween`): through the
 * `createSelectionBetween` props, which a gap cursor and a table's cell range come from, else as
 * a text selection.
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
 * which comes in a task of its own. A transaction drawn before it that changes the document or
 * sets the selection decides the caret.
 *
 * Why the caret is read against the view's state. `pageSelectionProseMirrorWouldTake` reads
 * positions of the view's drawn document, which is `oldState`'s only in the first round of
 * `appendTransaction`, as `view.state.apply` calls it; a later round, after another plugin
 * appended a transaction, starts from a state the view has not drawn, and keeps the caret the
 * first round read.
 *
 * Where it reads nothing: wherever ProseMirror's own read of the page does not decide the caret.
 * - While a DOM change is in flight (`canReadTheCaret`): the page then holds text the document
 *   does not, and a position read off it names another place. While the change waits in
 *   ProseMirror's DOM observer for ProseMirror's own timer, the check of the observer's queue is
 *   the only guard, since a redraw in that window changes neither the document nor the
 *   selection. While ProseMirror applies the change, the transactions it dispatches inside its
 *   read, an input rule's among them, change the document or set the selection, so "Which
 *   transactions" above already leaves them alone, and the check of the document view's `dirty`
 *   is a second defence.
 * - While the reader composes (`canReadTheCaret`), and while the editor has no focus.
 * - While the editable takes the focus. Until the script the focus came in ends, the page's
 *   selection is the one from before the focus: `EditorView.focus()` writes the selection its
 *   caller asked for only after the focus event, and a click's caret comes after it too
 *   (`./caret-on-focus.ts` waits a microtask for the same reason). A transaction a focus handler
 *   dispatches, as the reference plugins do, would otherwise take that older caret. The guard
 *   goes up in this plugin's own focus handler, which ProseMirror calls with the other plugins'
 *   in the editor's order of plugins, where this one comes before the reference plugins
 *   (`./lib.ts`). It goes down in a microtask, after ProseMirror's focus listener returns. For a
 *   focus the browser dispatches, the browser runs microtasks after each listener, so a guard
 *   raised from an earlier listener, such as one of the capture phase, would be down again
 *   before ProseMirror's listener ran.
 * - Where `pageSelectionProseMirrorWouldTake` answers no selection, for the reasons it gives.
 *
 * Why the catches. `pageSelectionProseMirrorWouldTake` and the put-back call the
 * `createSelectionBetween` props (`selectionBetween`), which run other plugins' code: on a throw
 * this warns and leaves the caret to ProseMirror (`readTheUnreadCaret` says which prop throws).
 */
export const caretThroughRedrawsPlugin = $prose(() => {
  let drawn: EditorView | undefined;
  let focusing = false;
  // The page's caret, unread, held for the state the view draws next.
  let unread: Caret | undefined;
  // The caret that state's update wrote over, held until the microtask puts it back.
  let lost: Caret | undefined;
  const putBack = (view: EditorView) => {
    const caret = lost;
    lost = undefined;
    if (caret === undefined || view.isDestroyed || view.state !== caret.state) return;
    const { doc, tr } = caret.state;
    let selection: Selection;
    try {
      selection = selectionBetween(view, doc.resolve(caret.anchor), doc.resolve(caret.head));
    } catch (error) {
      console.warn(`${PLUGIN}: could not make the page's selection`, error);
      return;
    }
    view.dispatch(tr.setSelection(selection));
  };
  return new Plugin({
    view: (view) => {
      drawn = view;
      return {
        update: (view) => {
          const caret = unread;
          unread = undefined;
          if (caret === undefined || view.state !== caret.state) return;
          // A plugin may not read the caret now, or the read threw (null), or the page still
          // shows a caret ProseMirror has not read: ProseMirror reads the caret itself.
          if (readTheUnreadCaret(view, PLUGIN) !== undefined) return;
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
      if (transactions.some((transaction) => transaction.docChanged || transaction.selectionSet)) {
        unread = undefined;
        lost = undefined;
        return null;
      }
      // No transaction of the batch moved a position, so a caret held keeps its positions.
      if (lost !== undefined) {
        lost = lost.state === oldState ? { ...lost, state: newState } : undefined;
      }
      const caret = unread;
      unread = undefined;
      if (caret !== undefined && caret.state === oldState) {
        unread = { ...caret, state: newState };
        return null;
      }
      const view = drawn;
      if (view === undefined || focusing || view.state !== oldState) return null;
      const page = readTheUnreadCaret(view, PLUGIN);
      if (page === undefined || page === null) return null;
      unread = { state: newState, ...page };
      return null;
    },
  });
});
