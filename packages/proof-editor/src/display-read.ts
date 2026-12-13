import { readAskBlocks } from "./ask-block-reader.js";
import type { BlockSchema } from "./block-schema.js";
import { countElements } from "./element-budget.js";
import type { BlockSpan, EngineAnswer, ReadPolicy, SyntaxNode } from "./engine-host.js";
import type { MisplacedDisplayBlock } from "./typed-block-drawing.js";

type MdastNode = {
  readonly type: string;
  readonly position?: {
    readonly start: { readonly offset?: number };
    readonly end: { readonly offset?: number };
  };
  readonly children?: readonly MdastNode[];
};
/** How many UTF-16 code units of `text` the parse drops before it counts the offsets its tree and
 *  its tokens name: the one U+FEFF, a byte order mark, `text` may start with (micromark's
 *  preprocess drops it), and none where `text` starts otherwise. A second mark is text. */
export function leadingMark(text: string): number {
  return text.charCodeAt(0) === 0xfeff ? 1 : 0;
}

/** The UTF-8 byte offsets of UTF-16 offsets into `text`: a table of every 64th offset's, and a
 *  scan of at most 63 code units past one. A surrogate pair takes its four bytes at its high
 *  half, and a half standing alone the three of U+FFFD, as an encoder writes it. */
export function utf8Offsets(text: string): (index: number) => number {
  const stride = 64;
  const marks = new Uint32Array(Math.floor(text.length / stride) + 1);
  let bytes = 0;
  for (let index = 0; index < text.length; index += 1) {
    if (index % stride === 0) marks[index / stride] = bytes;
    bytes += utf8Width(text, index);
  }
  if (text.length % stride === 0) marks[text.length / stride] = bytes;
  return (index) => {
    if (!(index >= 0 && index <= text.length)) {
      throw new RangeError(`offset ${index} is outside a text of ${text.length} code units`);
    }
    const mark = Math.floor(index / stride);
    let at = marks[mark] ?? 0;
    for (let unit = mark * stride; unit < index; unit += 1) at += utf8Width(text, unit);
    return at;
  };
}

export function utf8Width(text: string, index: number): number {
  const unit = text.charCodeAt(index);
  if (unit < 0x80) return 1;
  if (unit < 0x800) return 2;
  if (unit >= 0xd800 && unit <= 0xdbff) {
    const low = text.charCodeAt(index + 1);
    return low >= 0xdc00 && low <= 0xdfff ? 4 : 3;
  }
  if (unit >= 0xdc00 && unit <= 0xdfff) {
    const high = text.charCodeAt(index - 1);
    return high >= 0xd800 && high <= 0xdbff ? 0 : 3;
  }
  return 3;
}
interface DisplayPart {
  readonly from: number;
  readonly to: number;
  readonly front?: boolean;
}

function displayParts(nodes: readonly MdastNode[], markdown: string): DisplayPart[] {
  const mark = leadingMark(markdown);
  let body = mark;
  const parts: DisplayPart[] = [];
  const first = nodes[0];
  if (first?.type === "yaml") {
    body = (first.position?.end.offset ?? 0) + mark;
    while (body < markdown.length && markdown[body] !== "\n") body++;
    if (markdown[body] === "\n") body++;
    parts.push({ from: 0, to: body, front: true });
  }
  const starts: number[] = [];
  const startOf = (node: MdastNode): number | undefined =>
    node.position?.start.offset ??
    (node.children?.[0] === undefined ? undefined : startOf(node.children[0]));
  const append = (node: MdastNode): void => {
    const start = startOf(node);
    if (start === undefined) return;
    const at = start + mark;
    if (at >= body && (starts.length === 0 || at > (starts.at(-1) ?? body))) {
      starts.push(at);
    }
  };
  for (const node of nodes) {
    if (node.type !== "yaml") append(node);
  }
  if (starts.length === 0) starts.push(body);
  starts[0] = body;
  for (const [index, from] of starts.entries()) {
    parts.push({ from, to: starts[index + 1] ?? markdown.length });
  }
  return parts;
}

export function literalDisplay(
  markdown: string,
  policy: ReadPolicy,
  syntax: boolean
): EngineAnswer {
  let start = 0;
  let end = markdown.length;
  while (start < end && markdown[start] === "\n") start++;
  while (end > start && markdown[end - 1] === "\n") end--;
  const text = markdown.slice(start, end);
  const content: unknown[] = [];
  const children: SyntaxNode[] = [];
  const bytes = utf8Offsets(markdown);
  if (text.replace(/^[ \t\n]+/, "") !== "") {
    let from = start;
    for (const line of text.split("\n")) {
      if (from > start) {
        content.push({ type: "hardbreak", attrs: { isInline: false } });
        children.push({ type: "break", from: bytes(from - 1), to: bytes(from) });
      }
      if (line !== "") {
        content.push({ type: "text", text: line });
        children.push({
          type: "text",
          value: line,
          from: bytes(from),
          to: bytes(from + line.length),
        });
      }
      from += line.length + 1;
    }
  }
  const root: SyntaxNode = {
    type: "root",
    from: 0,
    to: bytes(markdown.length),
    children:
      content.length === 0
        ? []
        : [{ type: "paragraph", from: bytes(start), to: bytes(end), children }],
  };
  const budget = policy.elements;
  const count =
    budget === undefined
      ? undefined
      : countElements(root, new TextEncoder().encode(markdown), budget, (node) => node);
  if (count !== undefined && count.passedAt >= 0) {
    return { refusal: { kind: "elements", message: JSON.stringify({ at: count.passedAt }) } };
  }
  return {
    doc: {
      type: "doc",
      content: content.length === 0 ? [] : [{ type: "paragraph", content }],
    },
    blocks: content.length === 0 ? [] : [{ path: [0], from: bytes(start), to: bytes(end) }],
    ...(syntax ? { syntax: root } : {}),
    ...(count === undefined ? {} : { elements: count.weight }),
  };
}
/** A failed whole display loses cross-span reference context just as a block read on its own
 *  does. Each reread uses the caller's same assembly and the operation's remaining budget. */
export function readDisplaySpans(
  markdown: string,
  policy: ReadPolicy,
  syntax: boolean,
  misplaced: MisplacedDisplayBlock,
  read: (
    markdown: string,
    policy: ReadPolicy,
    syntax: boolean,
    count?: boolean,
    whole?: boolean
  ) => EngineAnswer,
  currentSchema: BlockSchema,
  shiftDisplaySyntax?: (node: SyntaxNode, offset: (index: number) => number) => void
): EngineAnswer {
  const parts = displayParts(misplaced.blocks as readonly MdastNode[], markdown);
  const bytes = utf8Offsets(markdown);
  const content: unknown[] = [];
  const blocks: BlockSpan[] = [];
  const trees: SyntaxNode[] = [];
  let elements = 0;
  for (const part of parts) {
    const source = markdown.slice(part.from, part.to);
    // Only the document's own first span may open front matter. A leading LF uses the same
    // parser without giving a body span document-start syntax or dropping its leading BOM.
    const prefix = part.front ? "" : "\n";
    const from = bytes(part.from);
    const to = bytes(part.to);
    const shift = from - prefix.length;
    const budget = policy.elements;
    const piecePolicy: ReadPolicy = {
      ...policy,
      elements:
        budget === undefined
          ? undefined
          : {
              ...budget,
              remaining: budget.remaining - elements,
              server: Math.max(budget.server - from, 0) + prefix.length,
            },
    };
    let answer = read(prefix + source, piecePolicy, syntax, false, false);
    if (!("doc" in answer)) {
      if ("refusal" in answer && answer.refusal.kind === "elements") {
        const refusal = JSON.parse(answer.refusal.message) as { at: number };
        return {
          refusal: {
            ...answer.refusal,
            message: JSON.stringify({ ...refusal, at: Math.max(refusal.at + shift, 0) }),
          },
        };
      }
      answer = literalDisplay(prefix + source, piecePolicy, syntax);
    }
    if (!("doc" in answer)) return answer;
    const doc = answer.doc as { content?: readonly unknown[] };
    const base = content.length;
    content.push(...(doc.content ?? []));
    for (const block of answer.blocks) {
      blocks.push({
        path: [base + (block.path[0] ?? 0), ...block.path.slice(1)],
        from: block.from + shift,
        to: block.to + shift,
      });
    }
    elements += answer.elements ?? 0;
    if (answer.syntax !== undefined) {
      shiftDisplaySyntax?.(answer.syntax, (offset) => offset + shift);
      answer.syntax.from = from;
      answer.syntax.to = to;
      if (part.front) trees.push(...(answer.syntax.children ?? []));
      else trees.push(answer.syntax);
    }
  }
  if (content.length === 0) content.push({ type: "paragraph" });
  const answered = {
    doc: { type: "doc", content },
    blocks,
    ...(policy.elements === undefined ? {} : { elements }),
  };
  if (!syntax) return answered;
  const root: SyntaxNode = {
    type: "root",
    from: 0,
    to: bytes(markdown.length),
    children: trees,
  };
  return { ...answered, syntax: root, askBlocks: readAskBlocks(root, currentSchema) };
}
