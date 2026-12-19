/**
 * The DOM of a Markdown table's frame, legion's own: the parts the editor's table
 * views (`./table-frame-view.ts`) and Dispatch's painted posts
 * (`packages/dispatch/web/src/components/markdown-table-dom-host.ts`) both build, with the
 * classes the host's sheet styles and the `data-markdown-table-*` marks it selects them by
 * (`./table-frame-marks.ts`). It imports nothing else, so the web app reads it
 * (`@legion/proof-editor/table-frame-dom`) without loading the editor.
 */

import { TABLE_FRAME_MARKS } from "./table-frame-marks";

/** An element of `document`, with its class and attributes. */
function element<K extends keyof HTMLElementTagNameMap>(
  document: Document,
  tag: K,
  className: string,
  attributes: Readonly<Record<string, string>>
): HTMLElementTagNameMap[K] {
  const made = document.createElement(tag);
  if (className !== "") made.className = className;
  for (const [name, value] of Object.entries(attributes)) made.setAttribute(name, value);
  return made;
}

/** A frame, not frozen, holding its bar and then its box that scrolls, which is empty: the
 *  table goes in it. */
export function frameParts(document: Document): {
  readonly frame: HTMLDivElement;
  readonly bar: HTMLDivElement;
  readonly scrollBox: HTMLDivElement;
} {
  const frame = element(document, "div", "dispatch-table-frame", {
    [TABLE_FRAME_MARKS.active]: "false",
    [TABLE_FRAME_MARKS.frame]: "",
  });
  const bar = element(document, "div", "dispatch-table-bar not-prose", {
    contenteditable: "false",
    [TABLE_FRAME_MARKS.bar]: "",
  });
  const scrollBox = element(document, "div", "dispatch-table-scroll", {
    [TABLE_FRAME_MARKS.scroll]: "",
  });
  frame.append(bar, scrollBox);
  return { bar, frame, scrollBox };
}

/** A framed table's `<colgroup>`, empty, and its projected body, hidden: the first and the last
 *  child of the table, around its content body. */
export function tableParts(document: Document): {
  readonly colgroup: HTMLTableColElement;
  readonly projected: HTMLTableSectionElement;
} {
  const colgroup = element(document, "colgroup", "", { [TABLE_FRAME_MARKS.colgroup]: "" });
  const projected = element(document, "tbody", "", {
    contenteditable: "false",
    [TABLE_FRAME_MARKS.projected]: "",
  });
  projected.hidden = true;
  return { colgroup, projected };
}

/**
 * Marks `cell` a framed header and fills it: the inner box, which holds the text slot - with
 * what the cell held - and the controls slot beside it, then the resize slot at its right.
 * Answers the three slots.
 */
export function frameHeaderCell(cell: HTMLTableCellElement): {
  readonly text: HTMLDivElement;
  readonly controls: HTMLSpanElement;
  readonly resize: HTMLSpanElement;
} {
  const document = cell.ownerDocument;
  cell.setAttribute(TABLE_FRAME_MARKS.header, "");
  const text = element(document, "div", "dispatch-table-header-text", {
    [TABLE_FRAME_MARKS.headerText]: "",
  });
  text.append(...cell.childNodes);
  const controls = element(document, "span", "dispatch-table-header-controls not-prose", {
    contenteditable: "false",
    [TABLE_FRAME_MARKS.headerControls]: "",
  });
  const inner = element(document, "div", "dispatch-table-header-inner", {});
  inner.append(text, controls);
  const resize = element(document, "span", "dispatch-table-header-resize not-prose", {
    contenteditable: "false",
    [TABLE_FRAME_MARKS.headerResize]: "",
  });
  cell.replaceChildren(inner, resize);
  return { controls, resize, text };
}
