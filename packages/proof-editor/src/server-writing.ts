import { defaultHandlers, type Handle } from "mdast-util-to-markdown";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import { barestWords, bareWords } from "./bare-words.js";
import { forgetWrittenHtml } from "./hard-break-before-html.js";
import { everyEscapeHandlers, type markdownWriterSettings } from "./markdown-writer.js";
import { tableHandler } from "./table-writer.js";
import { utf8Length } from "./utf8-offsets.js";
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

function isList(block: Item["children"][number]): block is List {
  return block.type === "list";
}

function holdsBlockBesideItsMarker({ ordered, start, children: [first] }: List): boolean {
  return (!ordered || (start ?? 1) === 1) && !opensEmpty(first);
}

interface Parent {
  readonly type: string;
  children?: Parent[];
}

/** Takes the empty paragraph out of each item whose next block can stand on the line of the marker. */
function withBlocksBesideMarkers<Written extends Parent>(node: Written): Written {
  for (const child of node.children ?? []) withBlocksBesideMarkers(child);
  if (node.type !== "listItem") return node;
  const item = node as unknown as Item;
  const second = item.children[1];
  if (!opensWithItsSecondBlock(item) || second.type === "footnoteDefinition") return node;
  if (!isList(second) || holdsBlockBesideItsMarker(second)) item.children.shift();
  return node;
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

export const EVERY_ESCAPE_BYTES = 4096;

const SIGN = /[!-/:-@[-`{-~]/g;
const SIGN_OF_A_MARK = /[*_~]/g;
const CODED_LETTER_BYTES = 8;

interface WordsNode {
  readonly value?: unknown;
  readonly children?: readonly WordsNode[];
}

function bytesOfWords({ value, children = [] }: WordsNode): number {
  const own = typeof value === "string" ? utf8Length(value) : 0;
  return children.reduce((bytes, child) => bytes + bytesOfWords(child), own);
}

function mostBytesWithEveryEscape(text: string): number {
  const countOf = (pattern: RegExp) => text.match(pattern)?.length ?? 0;
  return utf8Length(text) + countOf(SIGN) + CODED_LETTER_BYTES * countOf(SIGN_OF_A_MARK);
}

export type Escapes = "every" | "fewest" | "each tried";

export class ServerWriting {
  readonly trace = new BlockTrace();
  #escapes: Escapes = "each tried";

  withEscapes<Result>(escapes: Escapes, write: () => Result): Result {
    this.#escapes = escapes;
    try {
      return write();
    } finally {
      this.#escapes = "each tried";
    }
  }

  withFewestEscapes<
    Written extends { readonly markdown: string },
    Checked extends { readonly same: boolean },
  >(write: () => Written, check: (written: Written) => Checked): Written & Checked {
    const first = this.withEscapes("fewest", write);
    const answer = { ...first, ...check(first) };
    if (answer.same) return answer;
    const tried = this.withEscapes("each tried", write);
    return tried.markdown === first.markdown ? answer : { ...tried, ...check(tried) };
  }

  settings(editor: typeof markdownWriterSettings): RemarkStringifyOptions {
    const { root, paragraph, heading } = editor.handlers;
    const words = (everyEscape: Handle, editors: Handle): Handle => {
      const fewest = barestWords(everyEscape);
      const tried = bareWords(editors);
      return (node, parent, state, info) => {
        const every = () => everyEscape(node, parent, state, info);
        if (this.#escapes === "every" || bytesOfWords(node) >= EVERY_ESCAPE_BYTES) return every();
        const own = (this.#escapes === "fewest" ? fewest : tried)(node, parent, state, info);
        if (mostBytesWithEveryEscape(own) < EVERY_ESCAPE_BYTES) return own;
        forgetWrittenHtml(state);
        const text = every();
        return utf8Length(text) < EVERY_ESCAPE_BYTES ? own : text;
      };
    };
    return {
      ...editor,
      bullet: "-",
      join: [...editor.join, blankLineUnderTable],
      handlers: {
        ...editor.handlers,
        root: this.trace.root((node, ...rest) => root(withBlocksBesideMarkers(node), ...rest)),
        paragraph: words(everyEscapeHandlers.paragraph, paragraph),
        heading: words(everyEscapeHandlers.heading, heading),
        list: listUnderTable(defaultHandlers.list),
        table: tableHandler(writeTable),
        thematicBreak: writeRule,
      },
    };
  }
}
