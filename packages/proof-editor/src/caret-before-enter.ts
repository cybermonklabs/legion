import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import {
  canReadTheCaret,
  proseMirrorTakesThePagesSelection,
  readThePage,
  unreadPageSelection,
} from "./progressive-build";

/** The key code a browser gives a key an input method takes. */
const INPUT_METHOD_KEY_CODE = 229;

/**
 * Has ProseMirror read the reader's caret off the page before Enter, so that Enter acts where the
 * browser shows the caret, also right after keys that moved the caret and before ProseMirror read
 * that move.
 *
 * Why Enter. A key the browser moves the caret with - End, Home, an arrow - moves the page's
 * selection at once, and ProseMirror reads the move only when the browser reports it, a task
 * later (`readThePage` in `./progressive-build.ts` says when). Before a key's handlers run,
 * prosemirror-view's `editHandlers.keydown` reads such a move itself (`DOMObserver.forceFlush`,
 * `patches/prosemirror-view@1.42.3.patch`). On iOS, iPadOS and Android Chrome, Enter is handled
 * before that read, at `view.state.selection`, the caret from before the moves:
 *
 * - On Android Chrome, Milkdown's input rules plugin (`customInputRules`, `@milkdown/prose`
 *   7.22.1) handles Enter in its `handleDOMEvents.keydown`: it calls the `handleKeyDown` props
 *   itself, the keymap's split among them, and prevents the browser's own action. ProseMirror
 *   runs the plugins' `handleDOMEvents` before its `editHandlers.keydown`, and runs no
 *   `editHandlers.keydown` for an event one of them handled.
 * - On iOS and iPadOS, `editHandlers.keydown` returns before its read for Enter, since a key
 *   prevented there confuses the virtual keyboard: it marks the key (`lastIOSEnter`) and lets the
 *   browser put in a paragraph of its own, and `readDOMChange` answers that DOM change by calling
 *   the `handleKeyDown` props with Enter in its place.
 *
 * Why a listener of the capture phase on the editable. prosemirror-view adds each of its
 * listeners to the editable for the bubble phase, the one through which it runs the plugins'
 * `handleDOMEvents` among them. A listener of the capture phase on the same element runs before
 * every one of those, whether the key's target is the editable itself, as it is while the
 * editable has the focus, or an element inside it. So this read comes before each handler of
 * Enter, whatever the order of the plugins.
 *
 * Why the guard. It reads only for Enter, and not for a key an input method takes (`isComposing`,
 * or the key code `INPUT_METHOD_KEY_CODE`, for which the keydown read is skipped too). It reads
 * only where `canReadTheCaret` says the page's caret may be read, for the reasons it gives. It
 * reads only where the page's selection is not the one ProseMirror holds (`unreadPageSelection`):
 * where the two agree, it reads nothing, and where it reads, the keydown read that follows on a
 * desktop finds nothing new. And it reads only where ProseMirror would take the page's selection
 * itself if it read the page now (`proseMirrorTakesThePagesSelection`): it leaves unread a
 * selection a node view ignores, and writes its own back over a caret the browser put at the
 * document's start as the editable took the focus. The listener never prevents or stops the
 * event: each handler after it runs as it would, at the caret the page shows.
 */
export const caretBeforeEnterPlugin = $prose(
  () =>
    new Plugin({
      view: (view) => {
        const editable = view.dom;
        const readBeforeEnter = (event: KeyboardEvent): void => {
          if (event.key !== "Enter" || event.isComposing) return;
          if (event.keyCode === INPUT_METHOD_KEY_CODE || !canReadTheCaret(view)) return;
          if (unreadPageSelection(view) === undefined) return;
          if (proseMirrorTakesThePagesSelection(view)) readThePage(view);
        };
        editable.addEventListener("keydown", readBeforeEnter, { capture: true });
        return {
          destroy: () =>
            editable.removeEventListener("keydown", readBeforeEnter, { capture: true }),
        };
      },
    })
);
