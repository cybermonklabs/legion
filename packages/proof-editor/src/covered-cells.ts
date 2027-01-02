import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { NodeSchema } from "@milkdown/transformer";

const MAX_COLSPAN = 1_000;
const MAX_ADDED_CELLS = 10_000;

function spanOf(count: unknown, most: number): number {
  return Math.min(Number.isInteger(count) ? Math.max(Number(count), 1) : 1, most);
}

function widestOf(rows: readonly { readonly length: number }[]): number {
  return rows.reduce((widest, { length }) => Math.max(widest, length), 0);
}

function emptyLike(row: ProseMirrorNode, like: ProseMirrorNode | undefined): ProseMirrorNode {
  const { table_cell, table_header, paragraph } = row.type.schema.nodes;
  return (row.type.name === "table_header_row" ? table_header : table_cell).create(
    { alignment: like?.attrs.alignment },
    paragraph.create()
  );
}

function coveredGrid(table: ProseMirrorNode): ProseMirrorNode[][] | undefined {
  const width = widestOf(table.children.map((row) => row.children));
  const columns = Math.max(width, MAX_COLSPAN);
  const coveredFromAbove = table.children.map(() => new Map<number, ProseMirrorNode>());
  let covered = 0;
  const grid: ProseMirrorNode[][] = [];
  for (const [rowIndex, row] of table.children.entries()) {
    const cells: ProseMirrorNode[] = [];
    const fromAbove = coveredFromAbove[rowIndex];
    for (const cell of row.children) {
      while (fromAbove.has(cells.length)) cells.push(emptyLike(row, fromAbove.get(cells.length)));
      const column = cells.length;
      const across = spanOf(
        cell.attrs.colspan,
        Math.max(1, Math.min(MAX_COLSPAN, columns - column))
      );
      const down = spanOf(cell.attrs.rowspan, table.childCount - rowIndex);
      covered += across * down - 1;
      if (covered > MAX_ADDED_CELLS) return undefined;
      cells.push(cell);
      while (cells.length < column + across) cells.push(emptyLike(row, cell));
      for (const below of coveredFromAbove.slice(rowIndex + 1, rowIndex + down)) {
        for (let offset = 0; offset < across; offset++) below.set(column + offset, cell);
      }
    }
    grid.push(cells);
  }
  const added = (widestOf(grid) - width) * table.childCount;
  return covered > 0 && added <= MAX_ADDED_CELLS ? grid : undefined;
}

function withCoveredCellsWritten(table: ProseMirrorNode): ProseMirrorNode {
  const grid = coveredGrid(table);
  if (grid === undefined) return table;
  const [heading, ...body] = grid;
  const width = widestOf(grid);
  for (let column = heading.length; column < width; column++) {
    const under = body.find((cells) => cells.length > column)?.[column];
    heading.push(emptyLike(table.child(0), under));
  }
  return table.copy(
    Fragment.from(table.children.map((row, index) => row.copy(Fragment.from(grid[index]))))
  );
}

export function coveredCellsWritten(spec: NodeSchema): NodeSchema {
  return {
    ...spec,
    toMarkdown: {
      ...spec.toMarkdown,
      runner: (state, node) => spec.toMarkdown.runner(state, withCoveredCellsWritten(node)),
    },
  };
}
