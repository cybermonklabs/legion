import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { NodeSchema, SerializerState } from "@milkdown/transformer";

const MAX_COLSPAN = 1_000;
const MAX_COVERED_CELLS = 100_000;
const MAX_ADDED_CELLS = 10_000;

interface CellsLeft {
  covered: number;
  added: number;
}
const leftInWrite = new WeakMap<object, CellsLeft>();

function cellsLeft(state: SerializerState): CellsLeft {
  const root = (state as unknown as { readonly elements: readonly object[] }).elements.at(0);
  const left = (root && leftInWrite.get(root)) ?? {
    covered: MAX_COVERED_CELLS,
    added: MAX_ADDED_CELLS,
  };
  if (root) leftInWrite.set(root, left);
  return left;
}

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

interface Place {
  readonly cell: ProseMirrorNode | undefined;
  readonly covered: boolean;
}

function coveredGrid(table: ProseMirrorNode, left: CellsLeft): Place[][] | undefined {
  const width = widestOf(table.children.map((row) => row.children));
  const columns = Math.max(width, MAX_COLSPAN);
  const coveredFromAbove = table.children.map(() => new Map<number, ProseMirrorNode>());
  let covered = 0;
  const grid: Place[][] = [];
  for (const [rowIndex, row] of table.children.entries()) {
    const places: Place[] = [];
    const fromAbove = coveredFromAbove[rowIndex];
    for (const cell of row.children) {
      while (fromAbove.has(places.length)) {
        places.push({ cell: fromAbove.get(places.length), covered: true });
      }
      const column = places.length;
      const across = spanOf(
        cell.attrs.colspan,
        Math.max(1, Math.min(MAX_COLSPAN, columns - column))
      );
      const down = spanOf(cell.attrs.rowspan, table.childCount - rowIndex);
      covered += across * down - 1;
      if (covered > left.covered) return undefined;
      places.push({ cell, covered: false });
      while (places.length < column + across) places.push({ cell, covered: true });
      for (const below of coveredFromAbove.slice(rowIndex + 1, rowIndex + down)) {
        for (let offset = 0; offset < across; offset++) below.set(column + offset, cell);
      }
    }
    if ((places.length - width) * table.childCount > left.added) return undefined;
    grid.push(places);
  }
  if (covered === 0) return undefined;
  left.covered -= covered;
  left.added -= (widestOf(grid) - width) * table.childCount;
  return grid;
}

function withCoveredCellsWritten(table: ProseMirrorNode, left: CellsLeft): ProseMirrorNode {
  const grid = coveredGrid(table, left);
  if (grid === undefined) return table;
  const [heading, ...body] = grid;
  const width = widestOf(grid);
  for (let column = heading.length; column < width; column++) {
    const under = body.find((places) => places.length > column)?.[column];
    heading.push({ cell: under?.cell, covered: true });
  }
  const written = table.children.map((row, index) => {
    const cells = grid[index].map(({ cell, covered }) =>
      cell === undefined || covered ? emptyLike(row, cell) : cell
    );
    return row.copy(Fragment.from(cells));
  });
  return table.copy(Fragment.from(written));
}

export function coveredCellsWritten(spec: NodeSchema): NodeSchema {
  return {
    ...spec,
    toMarkdown: {
      ...spec.toMarkdown,
      runner: (state, node) =>
        spec.toMarkdown.runner(state, withCoveredCellsWritten(node, cellsLeft(state))),
    },
  };
}
