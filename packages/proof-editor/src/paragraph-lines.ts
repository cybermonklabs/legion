import { type LineFeedText, lineFeedText, lineNumber } from "./line-feeds.js";

interface MarkdownNode {
  readonly type: string;
  readonly children?: readonly MarkdownNode[];
  readonly checked?: boolean | null;
  readonly position?: {
    readonly start?: { readonly line?: number; readonly offset?: number };
    readonly end?: { readonly offset?: number };
  };
}

interface Cursor {
  readonly offset: number;
  readonly column: number;
}

type Container =
  | { readonly type: "quote" }
  | {
      readonly type: "indent";
      readonly line: number;
      readonly width: number;
      readonly content: Cursor | undefined;
    }
  | { readonly type: "cappedIndent"; readonly width: number };

function nextColumn(char: string, column: number): number {
  return char === "\t" ? column + 4 - (column % 4) : column + 1;
}

function pastIndent(text: string, from: Cursor): Cursor {
  let { offset, column } = from;
  while (offset < text.length && (text[offset] === " " || text[offset] === "\t")) {
    column = nextColumn(text[offset], column);
    offset++;
  }
  return { offset, column };
}

function takeIndent(text: string, from: Cursor, width: number): Cursor {
  let { offset, column } = from;
  const target = column + width;
  while (column < target) {
    const next = nextColumn(text[offset], column);
    if (next > target) return { offset, column: target };
    column = next;
    offset++;
  }
  return { offset, column };
}

function atOffset(text: string, from: Cursor, target: number): Cursor {
  let { offset, column } = from;
  while (offset < target) {
    column = nextColumn(text[offset], column);
    offset++;
  }
  return { offset, column };
}

function pastContainers(text: string, line: number, containers: readonly Container[]): Cursor {
  let cursor: Cursor = { offset: line, column: 0 };
  for (const container of containers) {
    const indent = pastIndent(text, cursor);
    const width = indent.column - cursor.column;
    switch (container.type) {
      case "quote":
        if (width > 3 || text[indent.offset] !== ">") return cursor;
        cursor = { offset: indent.offset + 1, column: indent.column + 1 };
        if (text[cursor.offset] === " " || text[cursor.offset] === "\t") {
          cursor = takeIndent(text, cursor, 1);
        }
        break;
      case "indent":
        if (container.line === line && container.content) {
          cursor = container.content;
        } else {
          if (width < container.width) return cursor;
          cursor = takeIndent(text, cursor, container.width);
        }
        break;
      case "cappedIndent":
        cursor = takeIndent(text, cursor, Math.min(width, container.width));
        break;
    }
  }
  return cursor;
}

function lineStart(text: string, offset: number): number {
  while (offset > 0 && text[offset - 1] !== "\n") offset--;
  return offset;
}

function lineEnd(text: string, offset: number): number {
  while (offset < text.length && text[offset] !== "\n") offset++;
  return offset;
}

function paragraphLineEnd(
  text: string,
  from: number,
  lineFeed: number,
  paragraphEnd: number
): number {
  if (paragraphEnd > lineFeed) return lineFeed;
  let end = paragraphEnd;
  while (end > from && (text[end - 1] === " " || text[end - 1] === "\t")) end--;
  return end;
}

function listContent(text: string, marker: Cursor): Cursor {
  let offset = marker.offset + 1;
  if (/[0-9]/.test(text[marker.offset])) {
    while (offset < text.length && /[0-9]/.test(text[offset])) offset++;
    offset++;
  }
  const afterMarker = { offset, column: marker.column + offset - marker.offset };
  const indent = pastIndent(text, afterMarker);
  const width = indent.column - afterMarker.column;
  const blank = indent.offset === text.length || text[indent.offset] === "\n";
  if (blank || width > 4) {
    return takeIndent(text, afterMarker, 1);
  }
  return indent;
}

function containerOf(
  source: LineFeedText,
  node: MarkdownNode,
  outer: readonly Container[]
): Container | null {
  const nodeStart = node.position?.start;
  if (nodeStart?.offset === undefined) return null;
  const { text } = source;
  const offset = source.at(nodeStart.offset);
  switch (node.type) {
    case "blockquote":
      return { type: "quote" };
    case "footnoteDefinition": {
      const line = lineStart(text, offset);
      const childStart = node.children?.[0]?.position?.start;
      const content =
        childStart?.offset !== undefined &&
        childStart.line !== undefined &&
        childStart.line === nodeStart.line
          ? atOffset(text, { offset: line, column: 0 }, source.at(childStart.offset))
          : undefined;
      return { type: "indent", line, width: 4, content };
    }
    case "listItem":
    case "containerDirective": {
      const line = lineStart(text, offset);
      const parent = pastContainers(text, line, outer);
      const marker = atOffset(text, parent, offset);
      if (node.type === "containerDirective") {
        return { type: "cappedIndent", width: marker.column - parent.column };
      }
      const content = listContent(text, marker);
      return { type: "indent", line, width: content.column - parent.column, content };
    }
    default:
      return null;
  }
}

function containersOf(
  source: LineFeedText,
  built: Map<MarkdownNode, Container | null>,
  ancestors: readonly MarkdownNode[]
): Container[] {
  const containers: Container[] = [];
  for (const node of ancestors) {
    let container = built.get(node);
    if (container === undefined) {
      container = containerOf(source, node, containers);
      built.set(node, container);
    }
    if (container !== null) containers.push(container);
  }
  return containers;
}

export class ContainerLines {
  readonly #source: LineFeedText;
  readonly #built = new Map<MarkdownNode, Container | null>();

  constructor(markdown: string) {
    this.#source = lineFeedText(markdown);
  }

  contentOf(
    line: number,
    ancestors: readonly MarkdownNode[]
  ): { readonly offset: number; readonly indent: number } {
    const { text } = this.#source;
    const containers = containersOf(this.#source, this.#built, ancestors);
    const cursor = pastContainers(text, line, containers);
    const indent = pastIndent(text, cursor);
    return { offset: indent.offset, indent: indent.column - cursor.column };
  }
}

export const TYPED_OPENING = /^:::[A-Za-z0-9_-]+\{[^\u2028\u2029]*\}$/;

const TYPED_OPENING_THEN_BLANKS = new RegExp(`^(${TYPED_OPENING.source.slice(1, -1)})[ \\t]+$`);

export const TYPED_BLOCK_OPENING = /^:{3,}[A-Za-z0-9_-]+\{[^\n\r]*\}[ \t]*$/;

function typedOpeningReason(text: string, from: number, end: number): string | undefined {
  if (!text.startsWith(":::", from)) return undefined;
  const written = text.slice(from, end).replace(TYPED_OPENING_THEN_BLANKS, "$1");
  if (!TYPED_OPENING.test(written)) return undefined;
  return `${JSON.stringify(written)} continues a paragraph, so it is the paragraph's text rather than a typed block: a typed block opens on a line of its own, indented less than four columns past the lines around it; put it in code to write it as text`;
}

interface LineJudges {
  readonly blockParser: (line: string) => string | undefined;
  readonly browser: (line: string) => string | undefined;
}

function firstLineReason(
  text: string,
  offset: number,
  paragraphEnd: number,
  judges: LineJudges
): string | undefined {
  const lineFeed = lineEnd(text, offset);
  return (
    judges.blockParser(text.slice(offset, lineFeed)) ??
    judges.browser(
      text.slice(offset, paragraphLineEnd(text, offset, lineFeed, paragraphEnd)).trimStart()
    )
  );
}

function laterLineJudge(
  text: string,
  containers: readonly Container[],
  paragraphEnd: number,
  judges: LineJudges
): (line: number) => string | undefined {
  return (line) => {
    const lineFeed = lineEnd(text, line);
    const cursor = pastContainers(text, line, containers);
    const indent = pastIndent(text, cursor);
    if (indent.column - cursor.column < 4) {
      const reason = judges.blockParser(text.slice(indent.offset, lineFeed));
      if (reason !== undefined) return reason;
    }
    const end = paragraphLineEnd(text, indent.offset, lineFeed, paragraphEnd);
    return (
      typedOpeningReason(text, indent.offset, end) ??
      judges.browser(text.slice(line, end).trimStart())
    );
  };
}

interface ParagraphLines {
  readonly start: number;
  readonly end: number;
  readonly ancestors: readonly MarkdownNode[];
  readonly opensWithCheckbox: boolean;
  readonly directives: number;
}

export interface LineRefusal {
  readonly offset: number;
  readonly reason: string;
}

export function paragraphLineReader(
  source: LineFeedText,
  lineReason: (line: string, directives: number) => string | undefined,
  counts: (reason: string) => boolean = () => true
): (paragraph: ParagraphLines) => LineRefusal | undefined {
  const { text } = source;
  const built = new Map<MarkdownNode, Container | null>();
  return (paragraph) => {
    const { ancestors, opensWithCheckbox, directives } = paragraph;
    const start = source.at(paragraph.start);
    const paragraphEnd = source.at(paragraph.end);
    const judges: LineJudges = {
      blockParser: (line) =>
        lineReason(
          line.startsWith(":::") ? line.replace(TYPED_OPENING_THEN_BLANKS, "$1") : line,
          directives
        ),
      browser: (line) => lineReason(line, 0),
    };
    const underCheckbox = opensWithCheckbox && text[start - 1] === "\n";
    let laterLine: ((line: number) => string | undefined) | undefined;
    let lineOffset = start;
    for (const [index, line] of text.slice(start, paragraphEnd).split("\n").entries()) {
      const offset = lineOffset;
      lineOffset += line.length + 1;
      let reason: string | undefined;
      if (index > 0 || underCheckbox) {
        laterLine ??= laterLineJudge(
          text,
          containersOf(source, built, ancestors),
          paragraphEnd,
          judges
        );
        reason = laterLine(offset);
      } else if (!opensWithCheckbox) {
        reason = firstLineReason(text, offset, paragraphEnd, judges);
      }
      if (reason !== undefined && counts(reason)) return { offset, reason };
    }
    return undefined;
  };
}

export function firstRefusedParagraphLine(
  tree: MarkdownNode,
  markdown: string,
  lineReason: (line: string, directives: number) => string | undefined,
  counts: (reason: string) => boolean = () => true
): string | undefined {
  const source = lineFeedText(markdown);
  const refusalOf = paragraphLineReader(source, lineReason, counts);
  const ancestors: MarkdownNode[] = [];
  const visit = (
    node: MarkdownNode,
    directives: number,
    opensWithCheckbox: boolean
  ): string | undefined => {
    const start = node.position?.start?.offset;
    const end = node.position?.end?.offset;
    if (node.type === "paragraph" && start !== undefined && end !== undefined) {
      const refusal = refusalOf({ start, end, ancestors, opensWithCheckbox, directives });
      if (refusal !== undefined) {
        return `line ${lineNumber(source.text, refusal.offset)}: ${refusal.reason}`;
      }
    }
    const inner = node.type === "containerDirective" ? directives + 1 : directives;
    const checkboxParagraph =
      typeof node.checked === "boolean"
        ? node.children?.find((child) => child.type === "paragraph")
        : undefined;
    ancestors.push(node);
    for (const child of node.children ?? []) {
      const refusal = visit(child, inner, child === checkboxParagraph);
      if (refusal !== undefined) return refusal;
    }
    ancestors.pop();
    return undefined;
  };
  return visit(tree, 0, false);
}
