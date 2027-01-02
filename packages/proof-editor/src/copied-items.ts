import { Fragment, type Node, type NodeType, Slice } from "@milkdown/kit/prose/model";
import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import { blockIdOf } from "./editor/schema/block-ids";
import { withChildren } from "./editor/schema/leaf-marks";
import { arrivalOf } from "./transfers";

function parentOf(doc: Node, wanted: Node | null): Node | null {
  let found: Node | null = null;
  doc.descendants((node, _pos, parent) => {
    if (node === wanted) found = parent;
    return found === null && !node.isTextblock;
  });
  return found;
}

function leaving(node: Node, parent: NodeType | undefined): Node {
  const left = withChildren(node, leaving);
  if (parent === undefined || node.type.name !== "list_item") return left;
  const listType = parent.name === "ordered_list" ? "ordered" : "bullet";
  return node.type.create({ ...node.attrs, listType }, left.content, node.marks);
}

export const copiedItemsPlugin = $prose(
  () =>
    new Plugin({
      props: {
        transformCopied({ content, openStart, openEnd }, { state }) {
          const parent = parentOf(state.doc, content.firstChild)?.type;
          const nodes = content.content.map((node) => leaving(node, parent));
          return new Slice(Fragment.from(nodes), openStart, openEnd);
        },
      },
      appendTransaction(transactions, _before, state) {
        if (arrivalOf(transactions) === undefined) return null;
        const tr = state.tr;
        state.doc.descendants((node, pos) => {
          if (
            node.type.name === "bullet_list" &&
            blockIdOf(node) === null &&
            node.children.every((item) => item.attrs.listType === "ordered")
          ) {
            tr.setNodeMarkup(pos, state.schema.nodes.ordered_list, node.attrs);
          }
          return !node.isTextblock;
        });
        return tr.docChanged ? tr : null;
      },
    })
);
