import type { Schema } from "@milkdown/kit/prose/model";
import type { DocumentJSON } from "./document-json";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";

const VERSION_BLOCK_PREFIX = "saved-block-";

export function isVersionBlockId(id: string): boolean {
  return (
    id.startsWith(VERSION_BLOCK_PREFIX) && /^[1-9]\d*$/u.test(id.slice(VERSION_BLOCK_PREFIX.length))
  );
}

export function versionBlockIds(tree: DocumentJSON, schema: Schema): DocumentJSON {
  const used = new Set<string>();
  const collect = (node: DocumentJSON): void => {
    const id = node.attrs?.[BLOCK_ID_ATTR];
    if (typeof id === "string" && id !== "") used.add(id);
    node.content?.forEach(collect);
  };
  collect(tree);

  let serial = 0;
  const assign = (node: DocumentJSON): DocumentJSON => {
    const children = node.content;
    if (children === undefined) return node;
    const id = node.attrs?.[BLOCK_ID_ATTR];
    let attrs = node.attrs;
    if (
      node.type !== "doc" &&
      children.length > 0 &&
      Object.hasOwn(schema.nodes[node.type]?.spec.attrs ?? {}, BLOCK_ID_ATTR) &&
      (typeof id !== "string" || id === "")
    ) {
      let available: string;
      do {
        available = `${VERSION_BLOCK_PREFIX}${++serial}`;
      } while (used.has(available));
      attrs = { ...attrs, [BLOCK_ID_ATTR]: available };
    }
    const content = children.map(assign);
    if (attrs === node.attrs && content.every((child, index) => child === children[index])) {
      return node;
    }
    return attrs === node.attrs ? { ...node, content } : { ...node, attrs, content };
  };
  return assign(tree);
}
