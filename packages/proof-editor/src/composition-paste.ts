/**
 * A paste the editor takes itself where prosemirror-view leaves it to the browser or to a later
 * task: a paste during a composition, and a paste whose event carries no clipboard data.
 *
 * prosemirror-view lets the browser paste during a composition (`editHandlers.paste`, except on
 * Android, where the editor is almost always composing) and reads the edit back from the DOM as
 * a difference, so no paste rule of the editor sees it: neither the block-id plugin's
 * (./editor/schema/block-ids-plugin.ts) nor the copied-mark plugin's (./record-mark-copies.ts).
 * This plugin's `handleDOMEvents.paste` runs before prosemirror-view's own handler and takes such
 * a paste instead: where the file intake takes no file of it (./file-insertion.ts), it keeps the
 * clipboard's `text/html` and `text/plain`, prevents the browser's paste, and pastes them through
 * the view's own paste once the composition has ended and the page is read
 * (`afterTheComposition`, `readThePage`), as every other paste goes, or at once where the view's
 * input is taken before a teardown first (`pasteWhatWaits`).
 *
 * A paste whose event carries no clipboard data is one prosemirror-view captures through a hidden
 * element it reads 50 ms later (`capturePaste`), with the original event, whose missing data the
 * clipboard's handlers decline, so its text goes in as paragraphs. This plugin takes it with the
 * same element and the same wait, and pastes what the element caught through the view's own
 * paste, with an event that carries those formats.
 *
 * Each such paste is put off past the event, so it holds the event's spent cut (`deferArrival`,
 * `arriveLater`, ./transfers.ts). Whether it prefers plain text (Shift+Ctrl+V) is read at the paste
 * event as prosemirror-view reads it (`__prefersPlainPaste`), and the put-off paste carries it into
 * its own classification: the key is released by the time the composition ends. It is not the
 * classifier's reading at the event (`Arrival.plain`), which reads a paste into a code block as
 * text too: the put-off paste is read again where the caret stands when it goes in. Whether a
 * paste with no clipboard data is caught as plain text is read as prosemirror-view's own capture
 * reads it (`__capturesPasteAsText`, which the repository's patch of prosemirror-view exports).
 */
import { Plugin } from "@milkdown/kit/prose/state";
import {
  __capturesPasteAsText,
  __prefersPlainPaste,
  type EditorView,
} from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { takePastedFiles } from "./file-insertion";
import { afterTheComposition, readThePage } from "./progressive-build";
import { arriveLater, deferArrival, type PasteData } from "./transfers";

/** A paste event of `view`'s window whose clipboard holds `text/plain` and, where given,
 *  `text/html`. */
function replayedEvent(view: EditorView, text: string, html: string | null): ClipboardEvent {
  const page = view.dom.ownerDocument.defaultView ?? window;
  const clipboardData = new page.DataTransfer();
  if (html !== null) clipboardData.setData("text/html", html);
  clipboardData.setData("text/plain", text);
  return new page.ClipboardEvent("paste", { clipboardData });
}

/**
 * Pastes what a put-off paste held through the view's own paste: its text where it holds text and
 * prefers plain text or holds no HTML, with that text alone where it prefers it; its HTML
 * otherwise, with both formats, but where the caret stands in a code block, which a paste reads as
 * text: there `pasteHTML`, which passes no text, would parse the HTML, marks and all.
 */
function replay(view: EditorView, { html, text, prefers }: PasteData): void {
  if (text !== "" && (prefers || html.length === 0)) {
    view.pasteText(text, replayedEvent(view, text, prefers ? null : html));
    return;
  }
  const event = replayedEvent(view, text, html);
  if (view.state.selection.$from.parent.type.spec.code) view.pasteText(text, event);
  else view.pasteHTML(html, event);
}

const waiting = new WeakMap<EditorView, { event: ClipboardEvent; captured: PasteData }[]>();

/**
 * Pastes now, in the order they came, the pastes `view` put off past a composition that have not
 * gone in yet, so a teardown loses none of them (./flush-input.ts). Each goes in once: here, or
 * when its composition ends.
 */
export function pasteWhatWaits(view: EditorView): void {
  const pastes = waiting.get(view);
  if (pastes === undefined) return;
  waiting.delete(view);
  for (const { event, captured } of pastes) {
    arriveLater(view, event, captured, () => replay(view, captured));
  }
}

async function pasteAfterTheComposition(view: EditorView): Promise<void> {
  await afterTheComposition(view);
  if (view.isDestroyed) return;
  readThePage(view);
  pasteWhatWaits(view);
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
  const prefers = __prefersPlainPaste(view);
  let target: HTMLElement;
  let caught: () => PasteData;
  if (__capturesPasteAsText(view)) {
    const area = page.createElement("textarea");
    caught = () => ({ html: "", text: area.value, prefers });
    target = area;
  } else {
    const box = page.createElement("div");
    box.contentEditable = "true";
    caught = () => ({ html: box.innerHTML, text: box.textContent ?? "", prefers });
    target = box;
  }
  target.style.cssText = "position: fixed; left: -10000px; top: 10px";
  parent.appendChild(target);
  target.focus();
  deferArrival(view, event);
  setTimeout(() => {
    target.remove();
    if (view.isDestroyed) return;
    view.focus();
    const captured = caught();
    arriveLater(view, event, captured, () => replay(view, captured));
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
              if (takePastedFiles(view, event)) return true;
              const captured: PasteData = {
                html: data.getData("text/html"),
                text: data.getData("text/plain"),
                prefers: __prefersPlainPaste(view),
              };
              event.preventDefault();
              deferArrival(view, event);
              const pastes = waiting.get(view);
              if (pastes === undefined) waiting.set(view, [{ event, captured }]);
              else pastes.push({ event, captured });
              void pasteAfterTheComposition(view);
              return true;
            }
            return data ? false : capture(view, event);
          },
        },
      },
    })
);
