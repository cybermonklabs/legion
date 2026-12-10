/**
 * The alignment the live editor stores for a table cell whose column aligns nowhere: "none".
 *
 * "none" is the table cell schema's default (the `@milkdown/preset-gfm` patch), every reader takes
 * it as no alignment, and both Markdown writers write it as `---`. The document service writes it
 * for an unset alignment too (`live("none")`, packages/envoy/internal/dispatch/pmdoc/attrs.go), and
 * so do the table commands for a new table and a new column (./table-commands.ts). The shared
 * document stores no `null` attribute, since y-prosemirror leaves one out, and an editor built
 * before "none" was the default fills an absent alignment with "left" and writes that back at its
 * next edit of the cell's text. So this editor never stores a cell with no alignment attribute: a
 * `---` column it reads from Markdown holds "none" (`liveTableCellSchemas`), and so does a cell of
 * a document another reader built with a `null` alignment (`withNullAlignmentsAsNone`).
 *
 * The preset's own Markdown parser gives a `---` column `null`. The headless engine keeps that
 * parser, so its reading, which Go's parse is held to, is unchanged.
 */
import { Fragment, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { $NodeSchema } from "@milkdown/kit/utils";
import { tableCellSchema, tableHeaderSchema } from "@milkdown/preset-gfm";
import { withBlockIdSpec } from "./editor/schema/block-ids";

/** The alignments the table cell schema reads off a cell: "none" for a cell that aligns nowhere. */
export type CellAlignment = "left" | "center" | "right" | "none";

/** `schema` with block ids, as `blockIdSchemas` gives every block, and with its Markdown parser
 *  storing "none" where the preset's stores the `null` of a column that aligns nowhere. */
function storingNoAlignmentAsNone<T extends string>(schema: $NodeSchema<T>): $NodeSchema<T> {
  return schema.extendSchema((previous) => (ctx) => {
    const spec = withBlockIdSpec(previous(ctx));
    const { runner } = spec.parseMarkdown;
    return {
      ...spec,
      parseMarkdown: {
        ...spec.parseMarkdown,
        runner: (state, node, type) =>
          runner(state, { ...node, align: node.align ?? "none" }, type),
      },
    };
  });
}

/** The live editor's table cell and table header schemas. `./lib` installs them after the
 *  block-id plugins, whose own `table_cell` and `table_header` they replace. */
export const liveTableCellSchemas = [
  storingNoAlignmentAsNone(tableCellSchema),
  storingNoAlignmentAsNone(tableHeaderSchema),
].flat();

/** `node` with each table cell and table header in it whose alignment is `null` holding "none",
 *  as a Markdown load stores it. A node in which no cell changes is kept, `node` itself included.
 *  A cell holds paragraphs alone, so the walk does not look inside one. */
export function withNullAlignmentsAsNone(node: ProseMirrorNode): ProseMirrorNode {
  const role = node.type.spec.tableRole;
  if (role === "cell" || role === "header_cell") {
    return node.attrs.alignment === null
      ? node.type.create({ ...node.attrs, alignment: "none" }, node.content, node.marks)
      : node;
  }
  if (node.isLeaf || node.isTextblock) return node;
  let children: ProseMirrorNode[] | undefined;
  for (let index = 0; index < node.childCount; index++) {
    const child = node.child(index);
    const stored = withNullAlignmentsAsNone(child);
    if (children === undefined && stored !== child) children = node.content.content.slice(0, index);
    children?.push(stored);
  }
  return children === undefined ? node : node.copy(Fragment.from(children));
}
