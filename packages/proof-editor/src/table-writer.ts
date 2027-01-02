import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { NodeSchema } from "@milkdown/transformer";
import { gfmTableToMarkdown } from "mdast-util-gfm-table";
import type { Handle, Info, State } from "mdast-util-to-markdown";
import { changesParagraph } from "./hard-break-before-html.js";

type Parent = NonNullable<Parameters<Handle>[1]>;
type Table = Extract<Parent["children"][number], { type: "table" }>;

const MAX_COVERED_CELLS = 10_000;

function spanOf(count: unknown, most: number): number {
  return Math.min(Number.isInteger(count) ? Math.max(Number(count), 1) : 1, most);
}

function coveredCells(table: ProseMirrorNode): number {
  let covered = 0;
  table.forEach((row, _offset, rowIndex) => {
    row.forEach(({ attrs }) => {
      const down = spanOf(attrs.rowspan, table.childCount - rowIndex);
      covered += spanOf(attrs.colspan, MAX_COVERED_CELLS + 1) * down - 1;
    });
  });
  return covered;
}

function withCoveredCellsWritten(table: ProseMirrorNode): ProseMirrorNode {
  const covered = coveredCells(table);
  if (covered === 0 || covered >= MAX_COVERED_CELLS) return table;
  const { table_cell, table_header, paragraph } = table.type.schema.nodes;
  const emptyLike = (row: ProseMirrorNode, like: ProseMirrorNode | undefined) =>
    (row.type.name === "table_header_row" ? table_header : table_cell).create(
      { alignment: like?.attrs.alignment },
      paragraph.create()
    );
  const coveredFromAbove = table.children.map(() => new Map<number, ProseMirrorNode>());
  const grid = table.children.map((row, rowIndex) => {
    const fromAbove = coveredFromAbove[rowIndex];
    const cells: ProseMirrorNode[] = [];
    row.forEach((cell) => {
      while (fromAbove.has(cells.length)) {
        cells.push(emptyLike(row, fromAbove.get(cells.length)));
      }
      const column = cells.length;
      const across = spanOf(cell.attrs.colspan, MAX_COVERED_CELLS);
      const down = spanOf(cell.attrs.rowspan, table.childCount - rowIndex);
      cells.push(cell);
      while (cells.length < column + across) cells.push(emptyLike(row, cell));
      for (const below of coveredFromAbove.slice(rowIndex + 1, rowIndex + down)) {
        for (let offset = 0; offset < across; offset++) below.set(column + offset, cell);
      }
    });
    const last = Math.max(-1, ...fromAbove.keys());
    while (cells.length <= last) cells.push(emptyLike(row, fromAbove.get(cells.length)));
    return cells;
  });
  const [heading, ...body] = grid;
  const width = Math.max(...grid.map((cells) => cells.length));
  while (heading.length < width) {
    const under = body.find((cells) => cells.length > heading.length)?.[heading.length];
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

const DASHED_ROW = /^[\t :|-]+$/;

const { table: writeTable } = gfmTableToMarkdown().handlers as { readonly table: Handle };

function lineAbove(
  node: Table,
  parent: Parent | undefined,
  state: State,
  info: Info
): string | undefined {
  if (parent?.type !== "listItem" || parent.spread) return undefined;
  const before = parent.children[parent.children.indexOf(node) - 1];
  if (before?.type !== "paragraph") return undefined;
  return state
    .handle(before, parent, state, info)
    .split(/[\n\r]/)
    .at(-1);
}

export function tableHandler(write: Handle): Handle {
  return (node: Table, parent, state, info) => {
    const written = write(node, parent, state, info);
    const [heading = ""] = written.split("\n", 1);
    if (!DASHED_ROW.test(heading)) return written;
    const above = lineAbove(node, parent, state, info);
    return above !== undefined && changesParagraph(heading, above, false)
      ? written.replace("-", "\\-")
      : written;
  };
}

export const tableHandlers = { table: tableHandler(writeTable) };
