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
import { arriveLater, clipboardText, deferArrival, pasteEventOf } from "./transfers";

interface PutOff {
  readonly event: ClipboardEvent;
  readonly prefers: boolean;
  readonly duringComposition: boolean;
  takeEvent(): ClipboardEvent;
}

const waiting = new WeakMap<EditorView, PutOff[]>();

function putOff(view: EditorView, paste: PutOff): void {
  const pastes = waiting.get(view);
  if (pastes === undefined) waiting.set(view, [paste]);
  else pastes.push(paste);
}

function pasteNow(view: EditorView, { event, prefers }: PutOff, replayed: ClipboardEvent): void {
  const clipboard = replayed.clipboardData;
  if (clipboard === null || view.isDestroyed || !view.editable) return;
  arriveLater(view, event, clipboard, prefers, () =>
    __doPaste(view, clipboardText(clipboard), clipboard.getData("text/html"), prefers, replayed)
  );
}

export function pasteWhatWaits(view: EditorView): void {
  const pastes = waiting.get(view);
  if (pastes === undefined) return;
  waiting.delete(view);
  for (const paste of pastes) pasteNow(view, paste, paste.takeEvent());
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
    if (paste.duringComposition) pasteNow(view, paste, paste.takeEvent());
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
    takeEvent() {
      target.remove();
      return pasteEventOf(view, caught());
    },
  };
  putOff(view, paste);
  setTimeout(() => {
    const pastes = waiting.get(view);
    const at = pastes?.indexOf(paste) ?? -1;
    if (pastes === undefined || at < 0) return;
    pastes.splice(at, 1);
    const replayed = paste.takeEvent();
    if (view.isDestroyed) return;
    view.focus();
    pasteNow(view, paste, replayed);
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
            const data: DataTransfer | null | undefined = event.clipboardData;
            if (view.composing && !ANDROID) {
              if (!data) return false;
              if (takePastedFiles(view, event)) return true;
              const replayed = pasteEventOf(
                view,
                data.types
                  .filter((type) => type !== "Files")
                  .map((type): [string, string] => [type, data.getData(type)]),
                data.files
              );
              event.preventDefault();
              deferArrival(view, event);
              putOff(view, {
                event,
                prefers: __prefersPlainPaste(view),
                duringComposition: true,
                takeEvent: () => replayed,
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
