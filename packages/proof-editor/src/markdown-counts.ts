import type { MdastNode } from "./typed-block-drawing.js";

export interface Counts {
  readonly elements: number;
  readonly nodes: number;
  readonly cells: number;
}

const ESCAPED = /\\[!-/:-@[-`{-~]|&(?:#[0-9]{1,7}|#[xX][0-9a-fA-F]{1,6}|[A-Za-z][A-Za-z0-9]*);/g;

const WEIGHTS: Readonly<Record<string, number>> = {
  blockquote: 3,
  break: 3,
  code: 3,
  containerDirective: 3,
  definition: 3,
  footnoteDefinition: 3,
  footnoteReference: 2,
  heading: 3,
  image: 3,
  imageReference: 3,
  list: 3,
  listItem: 3,
  paragraph: 3,
  root: 0,
  table: 3,
  tableRow: 3,
  text: 0,
  thematicBreak: 3,
  yaml: 0,
};

const CELL = 4;

const EMPTY_BLOCK = 3;

const HOLD_A_BLOCK = new Set(["blockquote", "footnoteDefinition", "containerDirective"]);

const HOLD_WORDS = new Set(["paragraph", "heading", "tableCell"]);

const DELIMITERS = /(?:\\[!-/:-@[-`{-~])|([*_~]+|\[)/g;

const SPLITS_A_LINE = /^.(?:[^\\]|\\.)*?[ *_~(`[\]!<]/s;

function textNodesIn(run: string, endsItsLine: boolean): number {
  let count = 0;
  const lines = run.split("\n");
  for (const [index, line] of lines.entries()) {
    let from = 0;
    for (const found of line.matchAll(DELIMITERS)) {
      if (found[1] === undefined) continue;
      if (from === 0 || found.index > from) count++;
      from = found.index + found[0].length;
    }
    const rest = line.slice(from);
    if (rest === "" && from > 0) continue;
    count++;
    if ((index + 1 < lines.length || endsItsLine) && SPLITS_A_LINE.test(rest)) count++;
  }
  return count;
}

function altNodesIn(alt: string | null | undefined): number {
  return alt ? textNodesIn(alt, false) : 0;
}

function linesIn(text: string): number {
  let count = 1;
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) count++;
  return count;
}

export class MarkdownCount implements Counts {
  elements = 0;
  nodes = 0;
  cells = 0;
  readonly #source: string;

  constructor(source: string) {
    this.#source = source;
  }

  add(node: MdastNode, inWords = false, endsItsLine = true): void {
    this.nodes++;
    this.elements += this.#weightOf(node, inWords, endsItsLine);
    const children = node.children ?? [];
    if (node.type === "table") this.#addRows(children);
    const within = inWords || HOLD_WORDS.has(node.type);
    for (const [index, child] of children.entries()) {
      const next = children[index + 1]?.type;
      if (child.type === "break" && children[index - 1]?.type !== "text") this.elements++;
      this.add(child, within, next === "break" || (next === undefined && !inWords));
    }
  }

  #addRows(rows: readonly MdastNode[]): void {
    const width = rows[0]?.children?.length ?? 0;
    this.elements += rows.length * width * CELL;
    for (const { children = [] } of rows) this.cells += Math.max(0, width - children.length);
  }

  #weightOf(node: MdastNode, inWords: boolean, endsItsLine: boolean): number {
    const { type, value = "", children = [] } = node;
    switch (type) {
      case "text": {
        const { start, end } = node.position ?? {};
        const written = this.#source.slice(start?.offset, end?.offset);
        const shown = node.position === undefined ? value : written;
        return textNodesIn(shown, endsItsLine) + (shown.match(ESCAPED)?.length ?? 0);
      }
      case "inlineCode":
        return 1 + linesIn(value);
      case "html":
        return inWords ? 2 : 3;
      case "tableCell":
        return 0;
      case "table":
        return 3 + (children.length === 1 ? EMPTY_BLOCK : 0);
      case "image":
      case "imageReference":
        return 3 + altNodesIn((node as { alt?: string | null }).alt);
      case "listItem": {
        const checkbox = typeof (node as { checked?: boolean | null }).checked === "boolean";
        return 3 + (checkbox ? 1 : 0) + (children[0]?.type === "paragraph" ? 0 : EMPTY_BLOCK);
      }
    }
    const own = WEIGHTS[type] ?? 1;
    return own + (HOLD_A_BLOCK.has(type) && children.length === 0 ? EMPTY_BLOCK : 0);
  }
}
