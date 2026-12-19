/**
 * The `data-markdown-table-*` mark each part of a Markdown table's frame carries
 * (`./table-frame-dom.ts`), in a module of its own (`@legion/proof-editor/table-frame-marks`) that
 * loads with the table's own code, apart from the web app's first load. The few marks code outside
 * the frame reads are in a module of their own (`./table-frame-shared-marks.ts`), and here too.
 */
import { SHARED_FRAME_MARKS } from "./table-frame-shared-marks";

/** The mark each part of a frame carries. */
export const TABLE_FRAME_MARKS = {
  ...SHARED_FRAME_MARKS,
  /** On the frame: `"true"` while the table is frozen, which hides its own body rows. */
  active: "data-markdown-table-active",
  colgroup: "data-markdown-table-colgroup",
  /** The body that holds the table's own rows, its header row first. */
  content: "data-markdown-table-content",
  frame: "data-markdown-table-frame",
  header: "data-markdown-table-header",
  headerResize: "data-markdown-table-header-resize",
  /** On a post's frame: the place of its table among the table nodes of the document painted,
   *  written on the table as it is painted and by which the frame is paired with its node. */
  node: "data-markdown-table-node",
  /** On the table: `"true"` once a width changed, which lays it out at fixed widths. */
  resized: "data-markdown-table-resized",
  /** On a body row a post paints or a frozen editor table copies: its place among the table's
   *  body rows, which a copy of a sorted table reads. */
  row: "data-markdown-table-row",
} as const;
