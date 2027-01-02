import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { Transform } from "@milkdown/prose/transform";
import type { Range } from "./matches.js";
import type { Cause } from "./messages.js";
import { paddingRefusal } from "./reader-refusals.js";
import type { Run } from "./run.js";

interface HeldTable {
  readonly node: ProseMirrorNode;
  readonly pos: number;
}

function holderAt(doc: ProseMirrorNode, pos: number, type: string): number | undefined {
  const $pos = doc.resolve(pos);
  for (let depth = $pos.depth; depth > 0; depth--) {
    if ($pos.node(depth).type.name === type) return $pos.before(depth);
  }
  return undefined;
}

export function joinsTwo(doc: ProseMirrorNode, { from, to }: Range, type: string): boolean {
  const [one, other] = [holderAt(doc, from, type), holderAt(doc, to, type)];
  return one !== undefined && other !== undefined && one !== other;
}

function tablesIn(doc: ProseMirrorNode, first: number, last: number): readonly HeldTable[] {
  const $start = doc.resolve(0);
  const [from, to] = [first, last + 1].map((index) => Math.min(index, doc.childCount));
  const tables: HeldTable[] = [];
  doc.nodesBetween($start.posAtIndex(from), $start.posAtIndex(to), (node, pos) => {
    if (node.type.name === "table") tables.push({ node, pos });
    return node.type.name !== "table" && !node.isTextblock;
  });
  return tables;
}

function pad(
  tr: Transform,
  { node: table, pos }: HeldTable,
  shortened: ReadonlySet<ProseMirrorNode>
): void {
  const { paragraph, table_cell, table_header } = table.type.schema.nodes;
  const width = Math.max(...table.children.map((row) => row.childCount));
  const widest = table.children.find((row) => row.childCount === width) as ProseMirrorNode;
  const cut = table.children.flatMap((row, index) =>
    row.childCount < width && shortened.has(row) ? [index] : []
  );
  table.forEach((row, offset, index) => {
    if (row.childCount === width) return;
    const atStart = (index === 0 || cut[0] === index - 1) && cut.at(-1) === index;
    const column = atStart ? 0 : row.childCount;
    const type = row.type.name === "table_header_row" ? table_header : table_cell;
    const cells = widest.children
      .slice(column, column + width - row.childCount)
      .map(({ attrs: { alignment } }) => type.create({ alignment }, paragraph.create()));
    const start = pos + offset + 2;
    tr.insert(tr.mapping.map(atStart ? start : start + row.content.size), cells);
  });
}

export function padTables(
  run: Run,
  doc: ProseMirrorNode,
  [first, last]: readonly [number, number],
  shortened: ReadonlySet<ProseMirrorNode>
): Transform | Cause {
  const tr = new Transform(doc);
  for (const table of tablesIn(doc, first, last)) {
    const widths = table.node.children.map((row) => row.childCount);
    const written = widths.reduce((cells, width) => cells + width, 0);
    const implied = Math.max(...widths) * widths.length;
    const refusal = paddingRefusal(run.request.limits.cells, run.spent, { written, implied });
    if (refusal !== undefined) return refusal;
    pad(tr, table, shortened);
  }
  return tr;
}
