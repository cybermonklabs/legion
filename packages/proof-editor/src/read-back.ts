import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";

const WRITTEN_MARKS = new Set(["link", "strong", "emphasis", "strike_through", "inlineCode"]);

export function withoutUnwrittenMarks(node: ProseMirrorNode): ProseMirrorNode {
  const marks = node.marks.filter((mark) => WRITTEN_MARKS.has(mark.type.name));
  const marked = marks.length === node.marks.length ? node : node.mark(marks);
  if (marked.isLeaf) return marked;
  const children = marked.children.map(withoutUnwrittenMarks);
  return children.every((child, index) => child === marked.child(index))
    ? marked
    : marked.copy(Fragment.fromArray(children));
}
