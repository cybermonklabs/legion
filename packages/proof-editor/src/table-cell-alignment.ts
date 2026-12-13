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
 * a document another reader built with a `null` alignment (`withNullAlignmentsAsNone`). A shared
 * table that an earlier editor wrote can still hold cells with no attribute, and where this editor
 * stores "none" in such a body cell, it stores "none" in that column's header cell too
 * (`noneInHeaderCells`), so the two editors read the column alike.
 *
 * The preset's own Markdown parser gives a `---` column `null`. The headless engine keeps that
 * parser, so its reading, which Go's parse is held to, is unchanged.
 */
import { Fragment, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { type $NodeSchema, $prose } from "@milkdown/kit/utils";
import { tableCellSchema, tableHeaderSchema } from "@milkdown/preset-gfm";
import { withBlockIdSpec } from "./editor/schema/block-ids";
import { eachChangedTable, isADocumentLoad, tablesOf } from "./table-editing";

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

/** Each header cell copy that `noneInHeaderCells` made, so that it copies a header once. */
const copiedHeaders = new WeakSet<ProseMirrorNode>();

/** The table of `tables` whose header row holds one of the cells of `header`, by identity. */
function tableHolding(
  tables: Set<ProseMirrorNode>,
  header: ProseMirrorNode
): ProseMirrorNode | undefined {
  const cells = new Set<ProseMirrorNode>(header.children);
  for (const table of tables) {
    if (table.firstChild?.children.some((cell) => cells.has(cell))) return table;
  }
  return undefined;
}

/** A header cell to copy, and where it stands. */
interface HeaderCopy {
  at: number;
  cell: ProseMirrorNode;
}

/** Each header cell of `table`, at `pos`, to copy: one that holds "none", that the change left as
 *  it was and that no copy made, over a column whose body cell the change made or replaced
 *  against `before`, the same table before the change. */
function headersToCopy(table: ProseMirrorNode, pos: number, before: ProseMirrorNode): HeaderCopy[] {
  const header = table.child(0);
  const columns = new Set<number>();
  for (let row = 1; row < table.childCount; row++) {
    const now = table.child(row);
    const was = before.maybeChild(row);
    if (now === was) continue;
    now.forEach((cell, _offset, column) => {
      if (was?.maybeChild(column) !== cell) columns.add(column);
    });
  }
  if (columns.size === 0) return [];
  const copies: HeaderCopy[] = [];
  const kept = new Set<ProseMirrorNode>(before.child(0).children);
  header.forEach((cell, offset, column) => {
    if (
      columns.has(column) &&
      cell.attrs.alignment === "none" &&
      kept.has(cell) &&
      !copiedHeaders.has(cell)
    ) {
      // The table's header row starts at `pos + 1`, and that row's content at `pos + 2`.
      copies.push({ at: pos + 2 + offset, cell });
    }
  });
  return copies;
}

/**
 * Has y-prosemirror write "none" into the header cell of each column whose body cell a change
 * made or replaced, where that header holds "none" and the shared document may store nothing.
 *
 * An editor of an earlier release reads a cell that stores no alignment as "left", and this one
 * reads it as "none". Milkdown's `keepTableAlignPlugin` gives each body cell its header cell's
 * alignment in each editor, so where a body cell comes to store "none" under a header cell that
 * stores nothing, the earlier editor writes "left" into the body cell, this one writes "none"
 * back, and the two never stop. With "none" stored in the header too, the earlier editor reads the
 * column as "none" and keeps the body cell as it is.
 *
 * y-prosemirror writes a node's attributes only where ProseMirror holds another node than the one
 * it last wrote or read for that element, and then only the attributes that differ
 * (`updateYFragment`). So the plugin gives such a header cell a copy of itself, which stores
 * "none" where the header stored nothing and writes nothing where it stored "none" already. Each
 * copy is made once (`copiedHeaders`), so a header already written is not copied again at the next
 * keystroke. It copies nothing at a load: a `setMarkdown` or `setDocumentJSON` load replaces every
 * cell, so y-prosemirror writes "none" into each one that stored nothing, and the live document's
 * bind from Yjs writes nothing until the first edit, which this plugin then handles.
 */
export const noneInHeaderCells = $prose(
  () =>
    new Plugin({
      key: new PluginKey("dispatch-none-in-header-cells"),
      appendTransaction(transactions, oldState, state) {
        if (oldState.doc === state.doc || transactions.some(isADocumentLoad)) return undefined;
        const copies: HeaderCopy[] = [];
        eachChangedTable(oldState.doc, state.doc, (table, pos) => {
          if (table.childCount < 2) return true;
          const header = table.child(0);
          // `headersToCopy` copies only a header cell that holds "none" and that no copy made.
          const copiable = (cell: ProseMirrorNode) =>
            cell.attrs.alignment === "none" && !copiedHeaders.has(cell);
          if (!header.children.some(copiable)) return true;
          const before = tableHolding(tablesOf(oldState.doc), header);
          if (before !== undefined) copies.push(...headersToCopy(table, pos, before));
          return true;
        });
        if (copies.length === 0) return undefined;
        const tr = state.tr;
        for (const { at, cell } of copies) tr.setNodeMarkup(at, undefined, cell.attrs);
        // A copy keeps its size, so each position still names its cell.
        for (const { at } of copies) {
          const copy = tr.doc.nodeAt(at);
          if (copy !== null) copiedHeaders.add(copy);
        }
        return tr;
      },
    })
);
