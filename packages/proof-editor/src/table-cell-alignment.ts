import { Fragment, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { type $NodeSchema, $prose } from "@milkdown/kit/utils";
import { tableCellSchema, tableHeaderSchema } from "@milkdown/preset-gfm";
import { withBlockIdSpec } from "./editor/schema/block-ids";
import { eachChangedTable, isADocumentLoad, tablesOf } from "./table-editing";
import { normalizeTableIn } from "./table-frame-protection";

export type CellAlignment = "left" | "center" | "right" | "none";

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

export const liveTableCellSchemas = [
  storingNoAlignmentAsNone(tableCellSchema),
  storingNoAlignmentAsNone(tableHeaderSchema),
].flat();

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

const copiedHeaders = new WeakSet<ProseMirrorNode>();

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

interface HeaderCopy {
  at: number;
  cell: ProseMirrorNode;
}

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
      copies.push({ at: pos + 2 + offset, cell });
    }
  });
  return copies;
}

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
        for (const { at } of copies) {
          const copy = tr.doc.nodeAt(at);
          if (copy !== null) copiedHeaders.add(copy);
        }
        return normalizeTableIn(tr);
      },
    })
);
