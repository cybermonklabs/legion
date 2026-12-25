import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";

export const TASK_FORM_COMMENT = "<!-- -->";

export function isTaskFormCommentParagraph(
  paragraph: ProseMirrorNode,
  parent: ProseMirrorNode | null,
  index: number
): boolean {
  if (index !== 0 || parent === null || parent.type.name !== "list_item") return false;
  if (typeof parent.attrs.checked !== "boolean" || parent.firstChild !== paragraph) return false;
  if (paragraph.type.name !== "paragraph" || paragraph.childCount !== 1) return false;
  const atom = paragraph.firstChild;
  return atom !== null && atom.type.name === "html" && atom.attrs.value === TASK_FORM_COMMENT;
}
