import { Transform } from "@milkdown/prose/transform";
import { promotedHeader } from "../promoted-header.js";
import type { AgentChange } from "./messages.js";
import { quoted } from "./quoted.js";
import { EditRefused, type HeldBlock, invalidOp, type Rule, type Run } from "./run.js";

type Axis = "row" | "column";

const MAX_INDEX = 2n ** 63n - 1n;

function plural(count: number, noun: string): string {
  return `${count} ${noun}${count === 1 ? "" : "s"}`;
}

function tableNamed(run: Run, id: string): HeldBlock {
  const held = run.block(id);
  if (held === undefined) {
    const message = `target not found: block ${quoted(id)}`;
    throw new EditRefused({ kind: "error", wraps: "target not found", message });
  }
  const { name } = held.node.type;
  if (name !== "table") {
    throw invalidOp("block", `outside Proof schema: block ${quoted(id)} is ${name}, not a table`);
  }
  return held;
}

function indexRefusal(run: Run, { node, pos }: HeldBlock, problem: string): Error {
  if (run.seatsAt(pos) !== undefined) return run.lacksBlockAt(pos);
  const [width, ...others] = node.children.map((row) => row.childCount);
  const widths = others.every((other) => other === width)
    ? ` and ${plural(width, "column")}`
    : ` with row widths [${[width, ...others].join(" ")}]`;
  return invalidOp("index", `${problem}; table has ${node.childCount} rows${widths}`);
}

function indexOf(run: Run, table: HeldBlock, written: string | undefined): number {
  const supplied = (written ?? "").trim();
  if (supplied === "") throw indexRefusal(run, table, "index is required");
  if (!/^(?:0|[1-9][0-9]*)$/.test(supplied) || BigInt(supplied) > MAX_INDEX) {
    throw indexRefusal(run, table, `index ${supplied} must be a non-negative integer`);
  }
  return Number(supplied);
}

function named(run: Run, change: AgentChange): { readonly table: HeldBlock; readonly at: number } {
  if (!change.block) throw invalidOp("block");
  const table = tableNamed(run, change.block);
  return { table, at: indexOf(run, table, change.index) };
}

function problemAt(axis: Axis, change: AgentChange, problem: string): string {
  return `${axis} index ${change.index?.trim()} ${problem}`;
}

export const deleteRow: Rule<AgentChange> = (run, change) => {
  const { table, at } = named(run, change);
  const { node, pos } = table;
  const seats = run.seatsAt(pos);
  const count = seats === undefined ? node.childCount : seats.count;
  if (count === undefined) throw run.lacksBlockAt(pos);
  if (at >= count) throw indexRefusal(run, table, problemAt("row", change, "is out of range"));
  if (count === 2) {
    const problem = "would remove the last remaining body row";
    throw indexRefusal(run, table, problemAt("row", change, problem));
  }
  const rowAt = (index: number): HeldBlock => {
    const local = seats === undefined ? index : seats.at.indexOf(index);
    if (local === -1) throw run.lacksBlockAt(pos);
    const before = node.children.slice(0, local).reduce((size, row) => size + row.nodeSize, 0);
    return { node: node.child(local), pos: pos + 1 + before };
  };
  const row = rowAt(at);
  const tr = new Transform(run.doc);
  if (at === 0) {
    const next = rowAt(1);
    tr.replaceWith(row.pos, next.pos + next.node.nodeSize, promotedHeader(next.node));
  } else {
    tr.delete(row.pos, row.pos + row.node.nodeSize);
  }
  return run.step(tr.doc);
};

export const deleteColumn: Rule<AgentChange> = (run, change) => {
  const { table, at } = named(run, change);
  const { node, pos } = table;
  if (run.seatsAt(pos) !== undefined) throw run.lacksBlockAt(pos);
  for (const [index, { childCount }] of node.children.entries()) {
    const problem =
      at >= childCount
        ? `is out of range for row ${index}`
        : childCount === 1 && `would remove the last remaining column from row ${index}`;
    if (problem) throw indexRefusal(run, table, problemAt("column", change, problem));
  }
  const rows = node.children.map((row) => {
    const before = row.children.slice(0, at).reduce((size, cell) => size + cell.nodeSize, 0);
    return row.copy(
      row.content.cut(0, before).append(row.content.cut(before + row.child(at).nodeSize))
    );
  });
  return run.step(
    new Transform(run.doc).replaceWith(pos + 1, pos + 1 + node.content.size, rows).doc
  );
};
