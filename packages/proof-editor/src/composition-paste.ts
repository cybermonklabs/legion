/**
 * A paste the editor takes itself where prosemirror-view leaves it to the browser or to a later
 * task: a paste during a composition, and a paste whose event carries no clipboard data.
 *
 * prosemirror-view lets the browser paste during a composition (`editHandlers.paste`, except on
 * Android, where the editor is almost always composing) and reads the edit back from the DOM as
 * a difference, so no paste rule of the editor sees it: neither the block-id plugin's
 * (./editor/schema/block-ids-plugin.ts) nor the copied-mark plugin's (./record-mark-copies.ts).
 * This plugin's `handleDOMEvents.paste` runs before prosemirror-view's own handler and takes such
 * a paste instead: it keeps the clipboard's `text/html` and `text/plain`, prevents the browser's
 * paste, and pastes them through the view's own paste once the composition has ended and the
 * page is read (`afterTheComposition`, `readThePage`), as every other paste goes.
 *
 * A paste whose event carries no clipboard data is one prosemirror-view captures through a hidden
 * element it reads 50 ms later (`capturePaste`), with the original event, whose missing data the
 * clipboard's handlers decline, so its text goes in as paragraphs. This plugin takes it with the
 * same element and the same wait, and pastes what the element caught through the view's own
 * paste, with an event that carries those formats.
 *
 * Each such paste is put off past the event, so it holds the event's hand-off of the editor's
 * open cut (`deferPaste`, `pasteInScope`). Whether it prefers plain text (Shift+Ctrl+V) is read at
 * the paste event and carried on the replayed event (`PREFERS_PLAIN_TEXT`), which the clipboard's
 * handlers read before the Shift key (`prefersPlainText`): the key is released by the time the
 * composition ends.
 */
import { Plugin } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { deferPaste, pasteInScope } from "./editor/schema/block-ids-plugin";
import { afterTheComposition, readThePage } from "./progressive-build";

/** The property of a replayed paste event that says whether the paste prefers plain text. */
const PREFERS_PLAIN_TEXT = "dispatchPastePlain";

/** The members of prosemirror-view's `InputState` a paste reads: whether Shift is held, and the
 *  key code of the last key, which Insert (45) is in Shift+Insert, a paste of both formats.
 *  `EditorView` keeps the state in an `input` field its declarations leave out. */
interface PasteInput {
  readonly shiftKey: boolean;
  readonly lastKeyCode: number | null;
}

function inputOf(view: EditorView): PasteInput {
  const withInput = view as unknown as { input: PasteInput };
  return withInput.input;
}

/** Whether a paste at this moment prefers plain text, as prosemirror-view's `doPaste` reads it. */
function shiftPaste(view: EditorView): boolean {
  const input = inputOf(view);
  return input.shiftKey && input.lastKeyCode !== 45;
}

/**
 * Whether the paste `event` prefers plain text: the decision a paste put off by this plugin
 * carries, or else Shift held for a key other than Insert, as prosemirror-view reads it.
 */
export function prefersPlainText(view: EditorView, event: ClipboardEvent): boolean {
  const decided = PREFERS_PLAIN_TEXT in event ? event[PREFERS_PLAIN_TEXT] : undefined;
  return typeof decided === "boolean" ? decided : shiftPaste(view);
}

/** What a paste put off holds: its two formats, and whether it prefers plain text. */
interface Captured {
  html: string;
  text: string;
  plain: boolean;
}

/** A paste event of `view`'s window whose clipboard holds `text/plain` and, where given,
 *  `text/html`, and which carries the paste's decision on plain text. */
function replayedEvent(view: EditorView, text: string, html: string | null, plain: boolean) {
  const page = view.dom.ownerDocument.defaultView ?? window;
  const clipboardData = new page.DataTransfer();
  if (html !== null) clipboardData.setData("text/html", html);
  clipboardData.setData("text/plain", text);
  const event = new page.ClipboardEvent("paste", { clipboardData });
  Object.defineProperty(event, PREFERS_PLAIN_TEXT, { value: plain });
  return event;
}

/**
 * Pastes what a put-off paste held through the view's own paste: its text where it prefers plain
 * text or holds no HTML, with that text alone where it prefers it; its HTML otherwise, with both
 * formats, but where the caret stands in a code block, which a paste reads as text: there
 * `pasteHTML`, which passes no text, would parse the HTML, marks and all.
 */
function replay(view: EditorView, { html, text, plain }: Captured): void {
  if (plain || html.length === 0) {
    view.pasteText(text, replayedEvent(view, text, plain ? null : html, plain));
    return;
  }
  const event = replayedEvent(view, text, html, false);
  if (view.state.selection.$from.parent.type.spec.code) view.pasteText(text, event);
  else view.pasteHTML(html, event);
}

async function replayAfterTheComposition(
  view: EditorView,
  event: ClipboardEvent,
  captured: Captured
): Promise<void> {
  await afterTheComposition(view);
  if (view.isDestroyed) return;
  readThePage(view);
  pasteInScope(view, event, () => replay(view, captured));
}

/** prosemirror-view's own test for Android, where a paste during a composition is the editor's. */
const ANDROID = typeof navigator !== "undefined" && /Android \d/.test(navigator.userAgent);

/** Takes a paste whose event carries no clipboard data into a hidden element, as
 *  prosemirror-view's `capturePaste` does - a textarea where the paste reads as text, an editable
 *  `div` otherwise - and pastes what the element caught 50 ms later. */
function capture(view: EditorView, event: ClipboardEvent): boolean {
  const parent = view.dom.parentNode;
  if (parent === null) return false;
  const page = view.dom.ownerDocument;
  const plain = shiftPaste(view);
  let target: HTMLElement;
  let caught: () => Captured;
  if (inputOf(view).shiftKey || view.state.selection.$from.parent.type.spec.code) {
    const area = page.createElement("textarea");
    caught = () => ({ html: "", text: area.value, plain });
    target = area;
  } else {
    const box = page.createElement("div");
    box.contentEditable = "true";
    caught = () => ({ html: box.innerHTML, text: box.textContent ?? "", plain });
    target = box;
  }
  target.style.cssText = "position: fixed; left: -10000px; top: 10px";
  parent.appendChild(target);
  target.focus();
  deferPaste(view, event);
  setTimeout(() => {
    target.remove();
    if (view.isDestroyed) return;
    view.focus();
    const captured = caught();
    pasteInScope(view, event, () => replay(view, captured));
  }, 50);
  return true;
}

export const compositionPastePlugin = $prose(
  () =>
    new Plugin({
      props: {
        handleDOMEvents: {
          paste(view, event) {
            if (!view.editable) return false;
            // A paste event a page builds may hold no `clipboardData` property at all.
            const data: DataTransfer | null | undefined = event.clipboardData;
            if (view.composing && !ANDROID) {
              if (!data) return false;
              const captured = {
                html: data.getData("text/html"),
                text: data.getData("text/plain"),
                plain: shiftPaste(view),
              };
              event.preventDefault();
              deferPaste(view, event);
              void replayAfterTheComposition(view, event, captured);
              return true;
            }
            return data ? false : capture(view, event);
          },
        },
      },
    })
);
