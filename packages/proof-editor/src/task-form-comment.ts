/**
 * The task form's comment: the HTML comment `<!-- -->` alone in a task's first paragraph. GFM
 * reads a task's box only where it opens a paragraph, so a task whose content is a heading, a
 * quote or another block is written with the box before the comment and that block after it
 * (`- [x] <!-- -->`, then the block indented under it). The predicate below says which
 * paragraphs those are, for a drawing that shows such a paragraph empty while the comment stays
 * in the document and in its Markdown.
 *
 * The predicate reads only the nodes it is handed and the place the paragraph stands at: it walks
 * no ancestors, copies and changes no node, and keeps nothing on one. A node two documents share
 * is judged in each by the parent and index it has there, and a paragraph drawn with no parent,
 * as a fragment cut out of its document is, is never the form's.
 *
 * It imports ProseMirror's types alone, so a bundle that takes it from the display entry loads no
 * prosemirror-model for it.
 */

import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";

/** The comment's characters, exactly. */
export const TASK_FORM_COMMENT = "<!-- -->";

/**
 * Whether `paragraph`, the child at `index` of `parent`, holds the task form's comment: it is the
 * first child of a list item whose `checked` is `true` or `false`, and its one child is an html
 * node whose value is exactly `<!-- -->`. `parent` is `null` where the paragraph stands in no
 * node, as a fragment's own nodes do in ProseMirror's `Fragment.descendants`.
 */
export function isTaskFormCommentParagraph(
  paragraph: ProseMirrorNode,
  parent: ProseMirrorNode | null,
  index: number
): boolean {
  // SCRATCH negative control (INFRA-6469): #8471's hiding reverted, no paragraph is the form's.
  if (paragraph !== null) return false;
  if (index !== 0 || parent === null || parent.type.name !== "list_item") return false;
  if (typeof parent.attrs.checked !== "boolean" || parent.firstChild !== paragraph) return false;
  if (paragraph.type.name !== "paragraph" || paragraph.childCount !== 1) return false;
  const atom = paragraph.firstChild;
  return atom !== null && atom.type.name === "html" && atom.attrs.value === TASK_FORM_COMMENT;
}
