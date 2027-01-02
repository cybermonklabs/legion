import { defaultHandlers, type Handle } from "mdast-util-to-markdown";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import { bareWords } from "./bare-words.js";
import { everyEscapeHandlers, type markdownWriterSettings } from "./markdown-writer.js";
import { forgetWrittenHtml } from "./hard-break-before-html.js";
import { tableHandler } from "./table-writer.js";
import { utf8Offsets } from "./utf8-offsets.js";
import { BlockTrace } from "./written-blocks.js";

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

type Join = NonNullable<RemarkStringifyOptions["join"]>[number];
type Item = Extract<Parameters<Join>[1], { type: "listItem" }>;
type List = Extract<Parameters<Join>[1], { type: "list" }>;

function opensEmpty({ checked, children: [first] }: Item): boolean {
  if (typeof checked === "boolean") return false;
  return first === undefined || (first.type === "paragraph" && !first.children?.length);
}

function opensWithItsSecondBlock(item: Item): boolean {
  return opensEmpty(item) && item.children.length > 1 && item.children[1].type !== "paragraph";
}

const blankLineUnderTable: Join = (left, right) => {
  if (left.type !== "table") return;
  if (right.type === "paragraph") return 1;
  if (right.type !== "list") return;
  if (right.ordered && (right.start ?? 1) !== 1) return 1;
  const [first] = right.children;
  if (opensEmpty(first) && !opensWithItsSecondBlock(first)) return 1;
};

type Sibling = NonNullable<Parameters<Handle>[1]>["children"][number];

function blockBefore(node: Sibling, parent: Parameters<Handle>[1]): Sibling | undefined {
  const siblings: readonly Sibling[] = parent?.children ?? [];
  return siblings[siblings.indexOf(node) - 1];
}

function listUnderTable(write: Handle): Handle {
  return (node: List, parent, state, info) => {
    const before = blockBefore(node, parent);
    const [first] = node.children;
    const isTight = parent?.type === "listItem" && !parent.spread;
    if (!isTight || before?.type !== "table" || !opensWithItsSecondBlock(first)) {
      return write(node, parent, state, info);
    }
    const { children } = first;
    first.children = children.slice(1);
    try {
      return write(node, parent, state, info);
    } finally {
      first.children = children;
    }
  };
}

const writeRule: Handle = (node, parent) => {
  const before = blockBefore(node, parent);
  const opensItem = parent?.type === "listItem" && before === undefined;
  const isTight = parent !== undefined && "spread" in parent && parent.spread === false;
  return opensItem || (isTight && before?.type === "paragraph") ? "***" : "---";
};

const LARGE = 4096;

function lettersIn(node: { value?: string; children?: readonly object[] }): number {
  const inside = node.children?.reduce((sum, child) => sum + lettersIn(child), 0);
  return (inside ?? 0) + (node.value?.length ?? 0);
}

export class ServerWriting {
  readonly trace = new BlockTrace();
  #everyEscape = false;

  withEveryEscape<Result>(write: () => Result): Result {
    this.#everyEscape = true;
    try {
      return write();
    } finally {
      this.#everyEscape = false;
    }
  }

  settings(editor: typeof markdownWriterSettings): RemarkStringifyOptions {
    const { root, paragraph, heading } = editor.handlers;
    const escaped = (every: Handle, own: Handle): Handle => {
      return (...args) => {
        if (this.#everyEscape) return every(...args);
        if (lettersIn(args[0]) > LARGE / 4) {
          const written = every(...args);
          if (utf8Offsets(written)(written.length) >= LARGE) return written;
          forgetWrittenHtml(args[2]);
        }
        return own(...args);
      };
    };
    return {
      ...editor,
      bullet: "-",
      join: [...editor.join, blankLineUnderTable],
      handlers: {
        ...editor.handlers,
        root: this.trace.root(root),
        paragraph: escaped(everyEscapeHandlers.paragraph, bareWords(paragraph)),
        heading: escaped(everyEscapeHandlers.heading, bareWords(heading)),
        list: listUnderTable(defaultHandlers.list),
        table: tableHandler(writeTable),
        thematicBreak: writeRule,
      },
    };
  }
}
