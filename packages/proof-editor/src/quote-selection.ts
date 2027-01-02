const TEXT_NODE = 3;

const SHOW_TEXT = 4;

function holdsText(range: Range): boolean {
  const { endContainer, endOffset, startContainer, startOffset } = range;
  const walker = startContainer.ownerDocument?.createTreeWalker(
    range.commonAncestorContainer,
    SHOW_TEXT
  );
  if (walker === undefined) return range.toString().trim() !== "";
  let node: Node | null;
  const after =
    startContainer.nodeType === TEXT_NODE ? startContainer : startContainer.childNodes[startOffset];
  if (after?.nodeType === TEXT_NODE) {
    node = after;
    walker.currentNode = after;
  } else {
    let before: Node = after ?? startContainer;
    if (after === undefined) while (before.lastChild !== null) before = before.lastChild;
    walker.currentNode = before;
    node = walker.nextNode();
  }
  for (; node !== null; node = walker.nextNode()) {
    if (node !== startContainer && range.comparePoint(node, 0) > 0) return false;
    const text = node.nodeValue ?? "";
    const from = node === startContainer ? startOffset : 0;
    const to = node === endContainer ? endOffset : text.length;
    if (/\S/.test(text.slice(from, to))) return true;
  }
  return false;
}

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
    startHost.closest("[contenteditable]") !== endHost.closest("[contenteditable]") ||
    !holdsText(range)
  ) {
    return undefined;
  }
  const selectsWholeCells = editor.querySelector(".selectedCell") !== null;
  if (selectsWholeCells) return undefined;
  const excluded = "[data-quote-skip]";
  const drawnByHost = `${excluded}, [data-portal-slot]`;
  if (startHost.closest(drawnByHost) !== null || endHost.closest(drawnByHost) !== null) {
    return undefined;
  }
  const common = range.commonAncestorContainer;
  if (common instanceof Element) {
    for (const control of common.querySelectorAll(excluded)) {
      if (range.intersectsNode(control)) return undefined;
    }
  }
  return range;
}

export function activateOnTouch(
  event: TouchEvent,
  button: HTMLButtonElement,
  activate: () => void
): void {
  if (
    event.defaultPrevented ||
    !event.cancelable ||
    event.touches.length !== 0 ||
    event.changedTouches.length !== 1
  )
    return;
  const touch = event.changedTouches.item(0);
  if (touch === null) return;
  const hit = button.ownerDocument.elementFromPoint(touch.clientX, touch.clientY);
  if (!button.contains(hit)) return;
  event.preventDefault();
  activate();
}
