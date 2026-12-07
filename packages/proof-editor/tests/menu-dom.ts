import type { EditorView } from "@milkdown/kit/prose/view";

export const HOST = { receiveFiles() {} };

export function menu(view: EditorView): HTMLElement | null {
  return view.dom.parentElement?.querySelector('[role="menu"]:not([hidden])') ?? null;
}

export function labels(view: EditorView): (string | null)[] {
  return Array.from(
    menu(view)?.querySelectorAll('[role="menuitem"]') ?? [],
    (item) => item.textContent
  );
}
