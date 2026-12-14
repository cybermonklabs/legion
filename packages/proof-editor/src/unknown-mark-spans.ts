/**
 * A record-mark span of a kind the schema carries no mark for, read as the raw HTML it is.
 *
 * The fork's `remarkProofMarks` reads every `<span data-proof="…">` into a `proofMark` node of the
 * span's kind, and `remarkDispatchMarks` (./dispatch-marks.ts) every `<span data-dispatch="…">`
 * into a `dispatchMark`. The schema's marks read five proof kinds and one dispatch kind, and
 * Milkdown's parser refuses a node no mark reads ("Cannot match target parser"), so a span of any
 * other kind made the whole parse throw. The document service reads such a span as raw HTML (its
 * anchor marks, pmdoc's parse), so each piece of HTML holding one is set aside before the two
 * readers run, as a node of a type neither of them reads, and is HTML again after them.
 */

import { parseAttributes } from "./dispatch-marks.js";

type MdastNode = { type: string; value?: unknown; children?: MdastNode[] };

/** The attribute each reader reads a span's kind from, in the order the two run, and the kinds the
 *  schema's marks read (the fork's `proofMarkPlugins`, ./dispatch-marks.ts's `dispatchAskSchema`).
 *  A span the first reads is not the second's. */
const MARKED_KINDS: readonly (readonly [string, readonly string[]])[] = [
  ["data-proof", ["suggestion", "comment", "flagged", "approved", "authored"]],
  ["data-dispatch", ["ask"]],
];

const SET_ASIDE = "unknownMarkSpanHtml";

/** Whether `value`, a piece of raw HTML, holds a span one of the readers would read into a node of
 *  a kind no mark reads. Each `<span` is read as the readers read it, in either letter case, its
 *  attributes up to the next `>` by their own parse (`parseAttributes`). */
function holdsUnknownSpan(value: string): boolean {
  const lower = value.toLowerCase();
  for (let at = lower.indexOf("<span"); at !== -1; at = lower.indexOf("<span", at + 5)) {
    const end = value.indexOf(">", at);
    if (end === -1) return false;
    const attrs = parseAttributes(value.slice(at + 5, end).trim());
    const read = MARKED_KINDS.find(([name]) => attrs?.[name]);
    if (attrs !== null && read !== undefined && !read[1].includes(attrs[read[0]])) return true;
  }
  return false;
}

function setAside(node: MdastNode): void {
  for (const child of node.children ?? []) {
    if (child.type === "html" && typeof child.value === "string" && holdsUnknownSpan(child.value)) {
      child.type = SET_ASIDE;
    } else {
      setAside(child);
    }
  }
}

function restore(node: MdastNode): void {
  for (const child of node.children ?? []) {
    if (child.type === SET_ASIDE) child.type = "html";
    else restore(child);
  }
}

/** Whether the Markdown `file` holds can hold a span: every piece of HTML of its tree is the
 *  Markdown's own text (mdast-util-from-markdown's HTML handlers), and no step before these makes
 *  one, so where the Markdown holds no `<span` in any letter case no piece of HTML does, and
 *  nothing is set aside. A file with no Markdown is read whole. */
function mayHoldSpan(file: { value?: unknown }): boolean {
  return typeof file.value !== "string" || /<span/i.test(file.value);
}

/** remark transformer: sets aside each piece of HTML that holds a span of an unmarked kind. It
 *  runs right before `remarkProofMarks`. */
export function remarkSetAsideUnknownMarkSpans() {
  return (tree: MdastNode, file: { value?: unknown }): void => {
    if (mayHoldSpan(file)) setAside(tree);
  };
}

/** remark transformer: makes each piece of HTML set aside HTML again, wherever a reader moved it.
 *  It runs right after `remarkDispatchMarks`. */
export function remarkRestoreUnknownMarkSpans() {
  return (tree: MdastNode, file: { value?: unknown }): void => {
    if (mayHoldSpan(file)) restore(tree);
  };
}
