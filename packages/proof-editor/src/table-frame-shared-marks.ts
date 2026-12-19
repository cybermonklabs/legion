/**
 * The marks of a Markdown table frame's parts (`./table-frame-marks.ts`) that code outside the
 * frame reads to tell them apart: the page's names of its scroll boxes, a row's keys and the
 * references in its words, and a cell's one-line width (`./cell-line-widths.ts`). In a module of
 * their own (`@legion/proof-editor/table-frame-shared-marks`), so the web app's first load holds
 * only these; every other mark is the frame's own, and loads with the table's code.
 */
export const SHARED_FRAME_MARKS = {
  bar: "data-markdown-table-bar",
  headerControls: "data-markdown-table-header-controls",
  headerText: "data-markdown-table-header-text",
  /** The second body, which holds the rows a frozen editor table shows. */
  projected: "data-markdown-table-projected",
  scroll: "data-markdown-table-scroll",
} as const;
