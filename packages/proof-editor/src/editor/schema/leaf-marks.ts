/**
 * Marks live on text and on the inline math container, never on inline leaves.
 *
 * An inline *leaf* - a node that is inline, holds no content of its own and is not text:
 * `html`, `image`, `hardbreak`, `footnote_reference` - may carry no mark, however many
 * `**`, `*`, `~~` or `[...](...)` wrap it in the markdown. The rule is structural rather than a
 * list of type names, because that is the shape of the two readers this engine must agree with:
 * Go's reader of the same document, which stores every Dispatch document, refuses a mark on an
 * inline leaf (`packages/envoy/internal/dispatch/pmdoc/node.go`), and the editor's collaborative
 * store drops such a mark on the next round trip. Inline math is a text container, not a leaf;
 * its surrounding marks are stored by the math_inline-specific y-prosemirror encoding.
 *
 * Every import seam applies it (`src/lib-headless.ts`'s `parseMarkdown`, and `src/lib.ts`'s
 * shared `parserCtx`, `setMarkdown` and `setDocumentJSON`), beside `withBlockIds` rather than
 * inside it: `withBlockIds` returns its input unchanged when no block was missing an id, so a
 * tree this walk had changed would be dropped there.
 *
 * The walk builds its result with `node.mark` and `node.copy`, and never through
 * `Node.fromJSON` or `doc.check()`: both validate attributes, and the commonmark preset's own
 * image parser passes mdast's `title` through as `null` where its schema declares
 * `title: { default: '', validate: 'string' }`, so validating here would throw
 * `Expected value of type string for attribute title on type image, got null` for thousands of
 * ordinary documents - and a display surface turns such a throw into a body drawn as its literal
 * source.
 */
import { Fragment, type NodeType, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";

/**
 * `node` with each child replaced by `next(child, node.type)`. Children are copied only once a
 * child has changed: up to that point the walk holds no array at all, and a node whose children
 * all come back unchanged is returned as it came in. The copy joins the text nodes a change left
 * alike (`Fragment.fromArray`). `withoutLeafMarks` and `./refused-marks.ts`'s walk both use it.
 */
export function withChildren(
  node: ProseMirrorNode,
  next: (child: ProseMirrorNode, parent: NodeType) => ProseMirrorNode
): ProseMirrorNode {
  let children: ProseMirrorNode[] | null = null;
  for (let index = 0; index < node.childCount; index += 1) {
    const child = node.child(index);
    const changed = next(child, node.type);
    if (changed === child) {
      children?.push(child);
      continue;
    }
    if (children === null) {
      children = [];
      for (let earlier = 0; earlier < index; earlier += 1) children.push(node.child(earlier));
    }
    children.push(changed);
  }
  return children === null ? node : node.copy(Fragment.fromArray(children));
}

/**
 * `doc` with every inline leaf's marks removed; the input is returned unchanged - the same node,
 * allocating nothing - when it carries none, which is almost every document.
 */
export function withoutLeafMarks(doc: ProseMirrorNode): ProseMirrorNode {
  // A node that may hold no mark: inline, with no content of its own, and not text.
  if (doc.isLeaf) {
    return doc.isInline && !doc.isText && doc.marks.length > 0 ? doc.mark([]) : doc;
  }
  return withChildren(doc, withoutLeafMarks);
}
