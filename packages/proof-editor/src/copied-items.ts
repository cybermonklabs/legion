import { Fragment, type Node, Slice } from "@milkdown/kit/prose/model";
import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import { blockIdOf } from "./editor/schema/block-ids";
import { transferOf } from "./transfers";

function parentOf(doc: Node, wanted: Node | null): Node | null {
  let found: Node | null = null;
  doc.descendants((node, _pos, parent) => {
    if (node === wanted) found = parent;
    return found === null && !node.isTextblock;
  });
  return found;
}

function withListTypes(content: Fragment, parent: Node | null): Fragment {
  return Fragment.from(
    content.content.map((node) => {
      const inner = withListTypes(node.content, node);
      if (parent === null || node.type.name !== "list_item") return node.copy(inner);
      const listType = parent.type.name === "ordered_list" ? "ordered" : "bullet";
      return node.type.create({ ...node.attrs, listType }, inner, node.marks);
    })
  );
}

export const copiedItemsPlugin = $prose(
  () =>
    new Plugin({
      props: {
        transformCopied({ content, openStart, openEnd }, { state }) {
          const parent = parentOf(state.doc, content.firstChild);
          return new Slice(withListTypes(content, parent), openStart, openEnd);
        },
      },
      appendTransaction(transactions, _before, state) {
        const arrives = transactions.some((tr) => {
          const kind = transferOf(tr)?.kind;
          return kind === "paste" || kind === "drop";
        });
        if (!arrives) return null;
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
