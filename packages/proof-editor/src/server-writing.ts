import { defaultHandlers, type Handle } from "mdast-util-to-markdown";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import type { BlockTrace } from "./written-blocks.js";

const DELIMITERS: Readonly<Record<string, string>> = {
  left: ":---",
  center: ":---:",
  right: "---:",
};

interface TableNode {
  readonly children?: readonly { readonly children?: readonly unknown[] }[];
  readonly align?: readonly (string | null)[];
}

const writeTable: Handle = (node: TableNode, _parent, state, info) => {
  const leaveTable = state.enter("table" as never);
  const rows = (node.children ?? []).map((row) => {
    const leaveRow = state.enter("tableRow" as never);
    const cells = (row.children ?? []).map((cell) => state.handle(cell, row as never, state, info));
    leaveRow();
    return cells;
  });
  leaveTable();
  const width = Math.max(...rows.map((cells) => cells.length));
  const columns = Array.from({ length: width }, (_, column) => column);
  const line = (cells: readonly string[]) =>
    `| ${columns.map((column) => cells[column] ?? "").join(" | ")} |`;
  const delimiters = columns.map((column) => DELIMITERS[node.align?.[column] ?? ""] ?? "---");
  return [line(rows[0] ?? []), line(delimiters), ...rows.slice(1).map(line)].join("\n");
};

export function serverWriting(
  trace: BlockTrace
): (editor: RemarkStringifyOptions) => RemarkStringifyOptions {
  return (editor) => ({
    ...editor,
    bullet: "-",
    handlers: {
      ...editor.handlers,
      root: trace.root(editor.handlers?.root ?? defaultHandlers.root),
      table: writeTable,
    },
  });
}
