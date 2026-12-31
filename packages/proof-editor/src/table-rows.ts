export const TABLE_PAGE_SIZE = 50;

export const TABLE_FRAME = "[data-markdown-table-frame]";
export const FIRST_PAGE_ATTR = "data-markdown-table-first-page";
export const REVEAL_ROWS_EVENT = "proof-table-reveal-rows";

const ACTIVE = `${TABLE_FRAME}[data-markdown-table-active]`;

export function frozenTable(table: Element): boolean {
  return table.closest(ACTIVE) !== null;
}

function hiddenRowOf(element: Element): { frame: Element; hidden: boolean } | undefined {
  const row = element.closest<HTMLTableRowElement>(
    `${TABLE_FRAME} [data-markdown-table-content] > tr:not(:first-child)`
  );
  const frame = row?.closest(TABLE_FRAME);
  if (row == null || frame == null) return undefined;
  return {
    frame,
    hidden: frame.hasAttribute(FIRST_PAGE_ATTR) && row.sectionRowIndex > TABLE_PAGE_SIZE,
  };
}

export function shownTableAnchor(element: Element): Element {
  const row = hiddenRowOf(element);
  return row !== undefined && (row.frame.matches(ACTIVE) || row.hidden) ? row.frame : element;
}

export function revealTableRowsAt(element: Element): void {
  const row = hiddenRowOf(element);
  if (row === undefined || !row.hidden || row.frame.matches(ACTIVE)) return;
  const Event = element.ownerDocument.defaultView?.Event ?? globalThis.Event;
  row.frame.dispatchEvent(new Event(REVEAL_ROWS_EVENT));
}
