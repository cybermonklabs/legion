import type { EditorView } from "@milkdown/kit/prose/view";

export function focusView(view: EditorView): void {
  if (!view.editable) {
    if (!view.dom.hasAttribute("tabindex")) view.dom.tabIndex = -1;
    view.dom.focus({ preventScroll: true });
  }
  view.focus();
}
