import { defaultHandlers, type Handle } from "mdast-util-to-markdown";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import { barestWords, bareWords } from "./bare-words.js";
import { nonInterruptingSublistJoin } from "./empty-list-paragraph.js";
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

const ENDS_IN_A_LONE_BACKSLASH = /(?:^|[^\\])(?:\\\\)*\\$/;

const coded = (blank: string) => `&#${blank.charCodeAt(0)};`;

function withItsEdges(cell: string): string {
  const closed = cell.replace(/[\t ]$/, (blank, at: number) =>
    ENDS_IN_A_LONE_BACKSLASH.test(cell.slice(0, at)) ? `\\${coded(blank)}` : coded(blank)
  );
  return closed.replace(/^[\t ]/, coded);
}

const writeCell: Handle = (node, _parent, state, info) => {
  const leaveCell = state.enter("tableCell" as never);
  const leaveWords = state.enter("phrasing");
  const words = state.containerPhrasing(node, { ...info, before: " ", after: " " });
  leaveWords();
  leaveCell();
  return words;
};

const writeTable: Handle = (node: TableNode, _parent, state, info) => {
  const leaveTable = state.enter("table" as never);
  const rows = (node.children ?? []).map((row) => {
    const leaveRow = state.enter("tableRow" as never);
    const cells = (row.children ?? []).map((cell) =>
      withItsEdges(state.handle(cell, row as never, state, info))
    );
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

type Child = NonNullable<Parameters<Handle>[1]>["children"][number];
type Addressed = Extract<Child, { type: "link" | "image" }>;

function withBracketsInAngles(write: Handle & { peek?: Handle }): Handle {
  const handle: Handle = (node: Addressed, parent, state, info) => {
    const written: string = write(node, parent, state, info);
    const opening = node.type === "image" ? "![" : "[";
    const needsAngles = /[()]/.test(node.url) && !/[\0- \u007f]/.test(node.url);
    if (!needsAngles || !written.startsWith(opening)) return written;
    const behindTheWords = (given: { url: string; title?: string | null }): string =>
      write({ ...node, children: [], alt: "", ...given }, parent, state, info).slice(
        opening.length
      );
    const own = behindTheWords({ url: node.url });
    if (!written.endsWith(own)) return written;
    const address = behindTheWords({ url: `${node.url} `, title: null }).slice(0, -" >)".length);
    const title = behindTheWords({ url: "x" }).slice("](x".length);
    return `${written.slice(0, -own.length)}${address}>${title}`;
  };
  return Object.assign(handle, { peek: write.peek });
}

interface WordsNode {
  readonly type: string;
  readonly value?: string;
  readonly checked?: boolean | null;
  readonly children?: readonly WordsNode[];
}

type Join = NonNullable<RemarkStringifyOptions["join"]>[number];
type Item = Extract<Parameters<Join>[1], { type: "listItem" }>;
type List = Extract<Parameters<Join>[1], { type: "list" }>;
type Quote = Extract<Parameters<Join>[1], { type: "blockquote" }>;
type Heading = Extract<Parameters<Join>[1], { type: "heading" }>;

function opensEmpty({ checked, children: [first] }: Item): boolean {
  if (typeof checked === "boolean") return false;
  return first === undefined || (first.type === "paragraph" && !first.children?.length);
}

function isEmptyItem(item: Item): boolean {
  return opensEmpty(item) && item.children.length < 2;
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

const HOLDS_WORDS = new Set(["paragraph", "heading", "table"]);

const HOLD_BLOCKS = new Set(["blockquote", "footnoteDefinition", "list", "listItem"]);

const isEmptyParagraph = ({ type, children = [] }: WordsNode) =>
  type === "paragraph" && children.length === 0;

function opensItsItem(block: WordsNode | undefined): boolean {
  if (block === undefined) return false;
  if (block.type !== "list") return true;
  const { ordered, start, children } = block as List;
  return (!ordered || (start ?? 1) === 1) && !opensEmpty(children[0]);
}

function withWrittenParagraphs<Node extends WordsNode>(node: Node): Node {
  const given = HOLDS_WORDS.has(node.type) ? undefined : node.children;
  if (given === undefined) return node;
  const children = given.map(withWrittenParagraphs);
  const written = children.filter((child) => !isEmptyParagraph(child));
  const isItem = node.type === "listItem" && given.length > 1;
  const isEmptied = isItem && isEmptyParagraph(given[0]);
  if (isEmptied && !opensItsItem(written[0])) written.unshift(given[0]);
  const kept = isItem ? written : children;
  const isAsGiven = kept.length === given.length && kept.every((child, at) => child === given[at]);
  if (isEmptied) return { ...node, checked: null, children: kept };
  return isAsGiven ? node : { ...node, children: kept };
}

const noBlankLineBehindTheMarker: Join = (left, _right, parent) =>
  parent.type === "listItem" && left === parent.children[0] && isEmptyParagraph(left as WordsNode)
    ? 0
    : undefined;

function endsInAnEmptyItem(node: WordsNode): boolean {
  const last = node.children?.at(-1);
  if (node.type === "list") return last !== undefined && endsInAnEmptyItem(last);
  if (node.type !== "listItem") return false;
  return last?.type === "list" ? endsInAnEmptyItem(last) : isEmptyItem(node as Item);
}

const noBlankLineBehindAnEmptyItem: Join = (left, _right, _parent, state) =>
  state.stack.includes("listItem") && endsInAnEmptyItem(left as WordsNode) ? 0 : undefined;

function endsInWords({ type, children = [] }: WordsNode): boolean {
  if (type === "paragraph") return children.length > 0;
  const last = HOLD_BLOCKS.has(type) ? children.at(-1) : undefined;
  return last !== undefined && endsInWords(last);
}

function holds(node: WordsNode, isIt: (node: WordsNode) => boolean): boolean {
  return isIt(node) || (node.children ?? []).some((child) => holds(child, isIt));
}

const breaksItsLine = ({ type, value }: WordsNode) =>
  type === "break" || (type === "html" && value?.includes("\n") === true);

const isCodeOfLines = ({ type, value }: WordsNode) =>
  type === "inlineCode" && value?.includes("\n") === true;

const blankLineBehindWords: Join = (left, right, parent) => {
  if (parent.type !== "listItem" || parent.spread || left.type === "paragraph") return;
  if (left.type === "blockquote" && right.type === "blockquote") return 1;
  if (!endsInWords(left as WordsNode)) return;
  const runsOn =
    right.type === "paragraph" ||
    right.type === "table" ||
    (right.type === "heading" && right.depth < 3 && holds(right as WordsNode, breaksItsLine));
  return runsOn ? 1 : undefined;
};

function onOneLineAroundCode(write: Handle): Handle {
  return (node: Heading, parent, state, info) => {
    const { depth } = node;
    const words = node as WordsNode;
    if (depth > 2 || !holds(words, isCodeOfLines) || holds(words, breaksItsLine)) {
      return write(node, parent, state, info);
    }
    node.depth = 3;
    try {
      return write(node, parent, state, info).replace(/^###/, "#".repeat(depth));
    } finally {
      node.depth = depth;
    }
  };
}

function blockBefore(node: Child, parent: Parameters<Handle>[1]): Child | undefined {
  const siblings: readonly Child[] = parent?.children ?? [];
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

function quoteUnderWords(write: Handle): Handle {
  return (node: Quote, parent, state, info) => {
    const before = blockBefore(node, parent);
    let opening: Child | undefined = node;
    while (opening?.type === "blockquote") opening = opening.children[0];
    const isTight = parent?.type === "listItem" && !parent.spread;
    if (!isTight || before === undefined || opening === undefined) {
      return write(node, parent, state, info);
    }
    if (nonInterruptingSublistJoin(before, opening, parent, state) === undefined) {
      return write(node, parent, state, info);
    }
    const { line, column } = info.now;
    return `>\n${write(node, parent, state, { ...info, now: { line: line + 1, column } })}`;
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

function bytesOfWords({ value, children = [] }: WordsNode): number {
  const own = value === undefined ? 0 : utf8Length(value);
  return children.reduce((bytes, child) => bytes + bytesOfWords(child), own);
}

function mostBytesWithEveryEscape(text: string): number {
  const countOf = (pattern: RegExp) => text.match(pattern)?.length ?? 0;
  return utf8Length(text) + countOf(SIGN) + CODED_LETTER_BYTES * countOf(SIGN_OF_A_MARK);
}

export type Escapes = "every" | "fewest" | "each tried";

const LONE_RETURN = /\r(?!\n)/g;

function withLineFeeds(write: Handle): Handle {
  const literal: Handle = (node, parent, state, info) => {
    const value = node.value?.replace(LONE_RETURN, "\n");
    return write(value === node.value ? node : { ...node, value }, parent, state, info);
  };
  return Object.assign(literal, write);
}

const writeFrontmatter: Handle = ({ value }) => (value ? `---\n${value}\n---` : "---\n---");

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
      join: [
        ...editor.join,
        blankLineUnderTable,
        blankLineBehindWords,
        noBlankLineBehindTheMarker,
        noBlankLineBehindAnEmptyItem,
      ],
      handlers: {
        ...editor.handlers,
        root: this.trace.root((node, parent, state, info) =>
          root(withWrittenParagraphs(node), parent, state, info)
        ),
        blockquote: quoteUnderWords(defaultHandlers.blockquote),
        paragraph: words(everyEscapeHandlers.paragraph, paragraph),
        heading: onOneLineAroundCode(words(everyEscapeHandlers.heading, heading)),
        list: listUnderTable(defaultHandlers.list),
        table: tableHandler(writeTable),
        tableCell: writeCell,
        link: withBracketsInAngles(editor.handlers.link),
        image: withBracketsInAngles(defaultHandlers.image),
        thematicBreak: writeRule,
        code: withLineFeeds(defaultHandlers.code),
        html: withLineFeeds(editor.handlers.html),
        inlineCode: withLineFeeds(editor.handlers.inlineCode),
        yaml: withLineFeeds(writeFrontmatter),
      },
    };
  }
}
