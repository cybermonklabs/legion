import type { EditorView } from "@milkdown/kit/prose/view";
import type { MarkRange } from "proof-sdk-upstream/src/editor/plugins/marks";
import { readThePage } from "./progressive-build";

export function selectionToDefine(view: EditorView): MarkRange | null {
  readThePage(view);
  const { from, to } = view.state.selection;
  if (from === to) return null;
  return { from, to };
}

export function pressOnDefinedWords(view: EditorView, defined: MarkRange, event: MouseEvent): void {
  if (view.editable || event.defaultPrevented || event.button !== 0 || event.detail > 1) return;
  if (event.shiftKey || event.altKey || event.ctrlKey || event.metaKey) return;
  const pressed = view.posAtCoords({ left: event.clientX, top: event.clientY });
  if (pressed === null || pressed.pos < defined.from || pressed.pos > defined.to) return;
  view.dom.ownerDocument.getSelection()?.removeAllRanges();
}
