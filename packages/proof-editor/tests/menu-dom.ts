import type { EditorView } from "@milkdown/kit/prose/view";

export const HOST = { receiveFiles() {} };

/** The insert menu's items, in its order, where every one of them fits. */
export const INSERT_ITEMS = [
  "Table",
  "Image",
  "Bullet list",
  "Numbered list",
  "Task list",
  "Heading 1",
  "Heading 2",
  "Heading 3",
  "Quote",
  "Code block",
  "Divider",
  "Link",
];

export function menu(view: EditorView): HTMLElement | null {
  return view.dom.parentElement?.querySelector('[role="menu"]:not([hidden])') ?? null;
}

export function labels(view: EditorView): (string | null)[] {
  return Array.from(
    menu(view)?.querySelectorAll('[role="menuitem"]') ?? [],
    (item) => item.textContent
  );
}
