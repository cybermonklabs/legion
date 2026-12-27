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

function replayedEvent(view: EditorView, text: string, html: string | null): ClipboardEvent {
  const page = view.dom.ownerDocument.defaultView ?? window;
  const clipboardData = new page.DataTransfer();
  if (html !== null) clipboardData.setData("text/html", html);
  clipboardData.setData("text/plain", text);
  return new page.ClipboardEvent("paste", { clipboardData });
}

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

const ANDROID = typeof navigator !== "undefined" && /Android \d/.test(navigator.userAgent);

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

/**
 * Takes two pastes that prosemirror-view leaves to the browser or to a later task, and pastes each
 * through the view's own paste: one made during a composition, once the composition ends or the
 * view's input is taken before a teardown (`pasteWhatWaits`), except on Android, where
 * prosemirror-view pastes during a composition itself; and one whose event carries no clipboard
 * data, caught in a hidden element as prosemirror-view's `capturePaste` catches it and pasted
 * 50 ms later. A paste goes in as its text where it holds text and prefers plain text or holds no
 * HTML, and as its HTML with both formats otherwise, but as its text where the caret stands in a
 * code block: there `pasteHTML`, which passes no text, would parse the HTML, marks and all.
 */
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
