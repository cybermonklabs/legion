import type { Node as ProseMirrorNode } from "@milkdown/prose/model";

export function promotedHeader(
  body: ProseMirrorNode,
  priorHeader?: ProseMirrorNode
): ProseMirrorNode {
  const { table_header_row, table_header } = body.type.schema.nodes;
  const cells = body.children.map((cell, column) => {
    const prior = priorHeader?.maybeChild(column);
    const attrs = prior ? { ...cell.attrs, alignment: prior.attrs.alignment } : cell.attrs;
    return table_header.create(attrs, cell.content, cell.marks);
  });
  return table_header_row.create(body.attrs, cells, body.marks);
}
