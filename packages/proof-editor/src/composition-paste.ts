import { Plugin } from "@milkdown/kit/prose/state";
import {
  __capturesPasteAsText,
  __doPaste,
  __prefersPlainPaste,
  type EditorView,
} from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { takePastedFiles } from "./file-insertion";
import { afterTheComposition, readThePage } from "./progressive-build";
import { arriveLater, clipboardText, deferArrival } from "./transfers";

interface PutOff {
  readonly event: ClipboardEvent;
  readonly prefers: boolean;
  readonly duringComposition: boolean;
  takeClipboard(): DataTransfer;
}

const waiting = new WeakMap<EditorView, PutOff[]>();

function putOff(view: EditorView, paste: PutOff): void {
  const pastes = waiting.get(view);
  if (pastes === undefined) waiting.set(view, [paste]);
  else pastes.push(paste);
}

function clipboardOf(view: EditorView, formats: Iterable<[string, string]>): DataTransfer {
  const page = view.dom.ownerDocument.defaultView ?? window;
  const clipboard = new page.DataTransfer();
  for (const [type, data] of formats) clipboard.setData(type, data);
  return clipboard;
}

function pasteNow(view: EditorView, { event, prefers }: PutOff, clipboard: DataTransfer): void {
  if (view.isDestroyed || !view.editable) return;
  const page = view.dom.ownerDocument.defaultView ?? window;
  const replayed = new page.ClipboardEvent("paste", { clipboardData: clipboard });
  arriveLater(view, event, clipboard, prefers, () =>
    __doPaste(view, clipboardText(clipboard), clipboard.getData("text/html"), prefers, replayed)
  );
}

/**
 * Pastes now, in the order they came, the pastes `view` put off that have not gone in yet, those
 * waiting for a composition to end and those caught with no clipboard data alike, so a teardown
 * loses none of them (./flush-input.ts). Each goes in once: here, or when its composition ends or
 * its catch is read.
 */
export function pasteWhatWaits(view: EditorView): void {
  const pastes = waiting.get(view);
  if (pastes === undefined) return;
  waiting.delete(view);
  for (const paste of pastes) pasteNow(view, paste, paste.takeClipboard());
}

async function pasteAfterTheComposition(view: EditorView): Promise<void> {
  await afterTheComposition(view);
  if (view.isDestroyed) return;
  readThePage(view);
  const pastes = waiting.get(view) ?? [];
  waiting.set(
    view,
    pastes.filter((paste) => !paste.duringComposition)
  );
  for (const paste of pastes) {
    if (paste.duringComposition) pasteNow(view, paste, paste.takeClipboard());
  }
}

const ANDROID = typeof navigator !== "undefined" && /Android \d/.test(navigator.userAgent);

function capture(view: EditorView, event: ClipboardEvent): boolean {
  const parent = view.dom.parentNode;
  if (parent === null) return false;
  const page = view.dom.ownerDocument;
  let target: HTMLElement;
  let caught: () => [string, string][];
  if (__capturesPasteAsText(view)) {
    const area = page.createElement("textarea");
    caught = () => [["text/plain", area.value]];
    target = area;
  } else {
    const box = page.createElement("div");
    box.contentEditable = "true";
    caught = () => [
      ["text/html", box.innerHTML],
      ["text/plain", box.textContent ?? ""],
    ];
    target = box;
  }
  target.style.cssText = "position: fixed; left: -10000px; top: 10px";
  parent.appendChild(target);
  target.focus();
  deferArrival(view, event);
  const paste: PutOff = {
    event,
    prefers: __prefersPlainPaste(view),
    duringComposition: false,
    takeClipboard() {
      target.remove();
      return clipboardOf(view, caught());
    },
  };
  putOff(view, paste);
  setTimeout(() => {
    const pastes = waiting.get(view);
    const at = pastes?.indexOf(paste) ?? -1;
    if (pastes === undefined || at < 0) return;
    pastes.splice(at, 1);
    const clipboard = paste.takeClipboard();
    if (view.isDestroyed) return;
    view.focus();
    pasteNow(view, paste, clipboard);
  }, 50);
  return true;
}

/**
 * Takes two pastes that prosemirror-view leaves to the browser or to a later task: one made
 * during a composition, which goes in once the composition ends, except on Android, where
 * prosemirror-view pastes during a composition itself; and one whose event carries no clipboard
 * data, which an event a page builds may lack even as a property, caught in a hidden element as
 * prosemirror-view's `capturePaste` catches it and pasted 50 ms later. A teardown pastes both
 * before their time (`pasteWhatWaits`). Each keeps every format of its clipboard and whether it
 * preferred plain text when it was made, and goes in through the view's own paste with them, as
 * its event would have, once, and only while the view is editable.
 */
export const compositionPastePlugin = $prose(
  () =>
    new Plugin({
      props: {
        handleDOMEvents: {
          paste(view, event) {
            if (!view.editable) return false;
            const data: DataTransfer | null | undefined = event.clipboardData;
            if (view.composing && !ANDROID) {
              if (!data) return false;
              if (takePastedFiles(view, event)) return true;
              const clipboard = clipboardOf(
                view,
                data.types
                  .filter((type) => type !== "Files")
                  .map((type): [string, string] => [type, data.getData(type)])
              );
              event.preventDefault();
              deferArrival(view, event);
              putOff(view, {
                event,
                prefers: __prefersPlainPaste(view),
                duringComposition: true,
                takeClipboard: () => clipboard,
              });
              void pasteAfterTheComposition(view);
              return true;
            }
            return data ? false : capture(view, event);
          },
        },
      },
    })
);
