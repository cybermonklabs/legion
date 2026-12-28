export function documentQuoteRange(editor: HTMLElement): Range | undefined {
  const selection = editor.ownerDocument.getSelection();
  if (selection === null || selection.rangeCount !== 1 || selection.isCollapsed) return undefined;
  const range = selection.getRangeAt(0);
  const start = range.startContainer;
  const end = range.endContainer;
  if (!editor.contains(start) || !editor.contains(end)) return undefined;
  const startHost = start instanceof Element ? start : start.parentElement;
  const endHost = end instanceof Element ? end : end.parentElement;
  if (
    startHost?.closest(".ProseMirror") !== editor ||
    endHost?.closest(".ProseMirror") !== editor ||
    startHost.closest("[contenteditable]") !== editor ||
    endHost.closest("[contenteditable]") !== editor ||
    range.toString().trim() === ""
  ) {
    return undefined;
  }
  const excluded = "[data-quote-skip]";
  if (startHost.closest(excluded) !== null || endHost.closest(excluded) !== null) return undefined;
  const common = range.commonAncestorContainer;
  if (common instanceof Element) {
    for (const control of common.querySelectorAll(excluded)) {
      if (range.intersectsNode(control)) return undefined;
    }
  }
  return range;
}
