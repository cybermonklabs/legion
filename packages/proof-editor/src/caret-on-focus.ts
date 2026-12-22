import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import {
  canReadTheCaret,
  pageSelectionProseMirrorWouldTake,
  readThePage,
} from "./progressive-build";

/**
 * Has ProseMirror read the caret the browser put on the page as the editable took the focus,
 * before ProseMirror's focus timer can write the editor's older selection over it.
 *
 * What the timer writes over. A click on an editable that does not have the focus puts the
 * browser's caret where the reader pressed and focuses the editable, and the browser reports
 * that caret with a `selectionchange`, which is when ProseMirror reads it (`readThePage` in
 * `./progressive-build.ts` says when). prosemirror-view's focus handler (`handlers.focus`,
 * `patches/prosemirror-view@1.42.3.patch`) sets a 20 ms timer where the page's selection is not
 * the one it last read, and the timer writes the editor's selection over the page's
 * (`selectionToDOM`) where the page's caret still stands where it stood at the focus. Where the
 * browser reports the click's caret only after that timer, the timer puts the page's caret back
 * where the editor's stood before the click, and the reader's first key goes in there.
 *
 * Why a listener of the focus, and a microtask. prosemirror-view adds its own listeners to the
 * editable before it makes the plugins' views, so this listener, on the same element and for the
 * same phase, runs after its focus handler has recorded the focus (`lastFocus`) and set its timer.
 * The read waits for the end of the script the focus came in, in a microtask, which runs before
 * any timer: `EditorView.focus()` focuses the editable and only then writes the editor's selection
 * to the page, the selection its caller asked for, and a read inside the focus event would take
 * the page's older caret in its place. Once that script has ended the page shows the editor's
 * selection, and the read finds nothing to take.
 *
 * Why the guard. The listener runs only for an editable view: a read-only view's editable takes
 * no focus, and `focus` does not bubble from a descendant. There it reads only where
 * `canReadTheCaret` says the page's caret may be read at the time of the read, so not in an editor
 * destroyed or blurred since the focus, and only where
 * `pageSelectionProseMirrorWouldTake` answers a selection, one ProseMirror has not read and would
 * take if it read the page now, each for the reasons it gives. For keyboard focus without a recent
 * pointer act, where the browser put the caret at the document's start, it reads nothing, and
 * ProseMirror's timer writes the editor's selection over that caret as it does without this. The
 * listener never prevents or stops the event.
 *
 * Why the catch. `pageSelectionProseMirrorWouldTake` calls the `createSelectionBetween` props,
 * which run other plugins' code, and a throw from one would end the microtask uncaught (the throw
 * `./caret-through-their-changes.ts` describes). On such a throw this warns and reads nothing, and
 * ProseMirror's timer and the browser's report act as they do without this. A throw of the read
 * itself (`readThePage`) is ProseMirror's own, and goes through.
 */
export const caretOnFocusPlugin = $prose(
  () =>
    new Plugin({
      view: (view) => {
        const editable = view.dom;
        const readTheFocusCaret = (): void => {
          if (!canReadTheCaret(view)) return;
          try {
            if (pageSelectionProseMirrorWouldTake(view) === undefined) return;
          } catch (error) {
            console.warn("caretOnFocusPlugin: could not read the page's selection", error);
            return;
          }
          readThePage(view);
        };
        const readAfterTheFocus = (): void => queueMicrotask(readTheFocusCaret);
        editable.addEventListener("focus", readAfterTheFocus);
        return { destroy: () => editable.removeEventListener("focus", readAfterTheFocus) };
      },
    })
);
