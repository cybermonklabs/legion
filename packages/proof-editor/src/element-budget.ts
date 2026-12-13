/**
 * The document service's element budget for one write, counted on the syntax tree a read's remark
 * plugins left, before the ProseMirror document is built from it, so that markdown making more
 * elements than a write may is refused without building that document.
 *
 * Each node weighs what it makes, in units of an inline node, with the weights of pmdoc's
 * elements.go (packages/envoy/internal/dispatch/pmdoc): a block three, and
 * three more for each block the tree makes of it that the syntax tree holds no node for (the empty
 * paragraph of a container holding nothing or of a list item opening with another block, and the
 * empty row of a table with no body row); a table cell four; a hard break three; raw HTML two; an
 * image three; a footnote reference two; inline code two; a record mark two spans of raw HTML; and
 * any other inline node one. A text weighs one, and one more for each line it runs onto, each
 * backslash escape and character reference it holds, and each run of delimiter characters and
 * each bracket, `<` and backtick it holds as text, all of which its rendering writes again. Front
 * matter weighs nothing, and so does a node in the bytes the server wrote ahead of the caller's
 * markdown. Short table rows' padding cells are weighed on the service's own table-padding budget.
 */

interface ElementNode<Node> {
  readonly type: string;
  readonly children?: readonly Node[];
}

interface ElementPlace {
  readonly from: number;
  readonly to: number;
}

/** One read's share of its write's budget: how many elements it may make, how many bytes the
 *  markdown opens with that the server wrote (which make none), the write's whole element limit,
 *  how many nodes the write's earlier parses already counted against the guard, and how many
 *  empty cells the write's tables may still add to their short rows. */
export interface ElementBudget {
  readonly remaining: number;
  readonly server: number;
  readonly limit: number;
  readonly nodes: number;
  readonly padding: number;
}

const INLINE = 1;
export const BLOCK = 3;
const IMPLIED_BLOCK = BLOCK;
export const TABLE_CELL = 4;
export const HARD_BREAK = 3;
const RAW_HTML = 2;
const IMAGE = 3;
const FOOTNOTE_REFERENCE = 2;
const ESCAPE = 1;

const BLOCKS: Record<string, true> = {
  paragraph: true,
  heading: true,
  blockquote: true,
  list: true,
  listItem: true,
  code: true,
  thematicBreak: true,
  table: true,
  tableRow: true,
  footnoteDefinition: true,
  containerDirective: true,
  math: true,
};

/** How many blocks the tree makes of `node` that the syntax tree holds no node for. */
function impliedBlocks(node: ElementNode<{ readonly type: string }>): number {
  const children = node.children ?? [];
  switch (node.type) {
    case "listItem":
      return children.length === 0 || children[0]?.type !== "paragraph" ? 1 : 0;
    case "blockquote":
    case "footnoteDefinition":
    case "containerDirective":
      return children.length === 0 ? 1 : 0;
    case "table":
      return children.length === 1 ? 1 : 0;
  }
  return 0;
}

function isASCIILetter(byte: number): boolean {
  return (byte >= 0x41 && byte <= 0x5a) || (byte >= 0x61 && byte <= 0x7a);
}

function isDigit(byte: number, hex: boolean): boolean {
  if (byte >= 0x30 && byte <= 0x39) return true;
  return hex && ((byte >= 0x41 && byte <= 0x46) || (byte >= 0x61 && byte <= 0x66));
}

/** How many bytes the character reference the `&` at `at` opens takes, or 0 where it opens none:
 *  `&name;`, `&#` and one to seven decimal digits then `;`, or `&#x` and one to six hexadecimal
 *  digits then `;` (`characterReferenceLength` in packages/envoy/internal/dispatch/pmdoc). */
function referenceLength(bytes: Uint8Array, at: number, to: number): number {
  let end = at + 1;
  if (end >= to) return 0;
  if (bytes[end] === 0x23) {
    end++;
    let hex = false;
    if (end < to && (bytes[end] === 0x78 || bytes[end] === 0x58)) {
      end++;
      hex = true;
    }
    const start = end;
    const limit = hex ? 6 : 7;
    while (end < to && end - start < limit && isDigit(bytes[end] ?? 0, hex)) end++;
    if (end === start) return 0;
  } else {
    if (!isASCIILetter(bytes[end] ?? 0)) return 0;
    while (end < to && (isASCIILetter(bytes[end] ?? 0) || isDigit(bytes[end] ?? 0, false))) end++;
  }
  if (end >= to || bytes[end] !== 0x3b) return 0;
  return end + 1 - at;
}

function isASCIIPunctuation(byte: number): boolean {
  return (
    (byte >= 0x21 && byte <= 0x2f) ||
    (byte >= 0x3a && byte <= 0x40) ||
    (byte >= 0x5b && byte <= 0x60) ||
    (byte >= 0x7b && byte <= 0x7e)
  );
}

/** A node's own weight, and where a text's weight first passes what the budget had left: the
 *  byte of the syntax that passed it, or for a line ending the start of the line it opens, which
 *  is the line it weighs for; -1 for any other node and for a text that stays within. */
interface Weight {
  readonly weight: number;
  readonly at: number;
}

/** What a text's Markdown, the bytes from `from` to `to`, weighs past the text itself. */
function textWeight(bytes: Uint8Array, from: number, to: number, left: number): Weight {
  let weight = 0;
  let at = -1;
  const add = (amount: number, place: number): void => {
    weight += amount;
    if (at < 0 && weight > left) at = place;
  };
  for (let index = from; index < to && at < 0; index++) {
    const byte = bytes[index] ?? 0;
    switch (byte) {
      case 0x5c: // backslash
        if (index + 1 < to && isASCIIPunctuation(bytes[index + 1] ?? 0)) {
          add(ESCAPE, index);
          index++;
        }
        break;
      case 0x26: {
        // ampersand
        const length = referenceLength(bytes, index, to);
        if (length > 0) {
          add(ESCAPE, index);
          index += length - 1;
        }
        break;
      }
      case 0x2a: // *
      case 0x5f: // _
      case 0x7e: // ~
        add(INLINE, index);
        while (at < 0 && index + 1 < to && bytes[index + 1] === byte) index++;
        break;
      case 0x5b: // [
      case 0x5d: // ]
      case 0x3c: // <
      case 0x60: // backtick
        add(INLINE, index);
        break;
      case 0x0a: // line feed
        add(INLINE, index + 1);
        break;
      case 0x0d: // carriage return
        if (index + 1 >= to || bytes[index + 1] !== 0x0a) add(INLINE, index + 1);
        break;
    }
  }
  return { weight, at };
}

/** What `node` weighs on its own, not counting its children, with `left` of the budget left. */
function nodeWeight(
  node: ElementNode<{ readonly type: string }>,
  bytes: Uint8Array,
  left: number,
  from: number,
  to: number
): Weight {
  const alone = (weight: number): Weight => ({ weight, at: -1 });
  if (node.type === "root" || node.type === "yaml") return alone(0);
  if (node.type === "tableCell") return alone(TABLE_CELL);
  if (BLOCKS[node.type] === true) return alone(BLOCK + IMPLIED_BLOCK * impliedBlocks(node));
  switch (node.type) {
    case "text": {
      if (from < 0) return alone(INLINE);
      const text = textWeight(bytes, from, to, left - INLINE);
      return { weight: INLINE + text.weight, at: text.at };
    }
    case "break":
      return alone(HARD_BREAK);
    case "html":
      return alone(RAW_HTML);
    case "image":
    case "imageReference":
      return alone(IMAGE);
    case "footnoteReference":
      return alone(FOOTNOTE_REFERENCE);
    case "inlineCode":
      return alone(2 * INLINE);
    case "proofMark":
    case "dispatchMark":
      return alone(2 * RAW_HTML);
  }
  return alone(INLINE);
}

/** What weighing a tree found: its weight up to where it stopped, and the byte offset that took
 *  it past the budget, or -1 where it stayed within. */
export interface ElementCount {
  readonly weight: number;
  readonly passedAt: number;
}

/**
 * Weighs the parsed tree before a syntax copy is needed. `place` converts only the visited nodes'
 * positions to UTF-8, so a refusal copies neither the tree nor its unvisited source facts.
 */
export function countElements<Node extends ElementNode<Node>>(
  root: Node,
  bytes: Uint8Array,
  budget: ElementBudget,
  place: (node: Node) => ElementPlace
): ElementCount {
  let weight = 0;
  let passedAt = -1;
  const visit = (node: Node): void => {
    if (passedAt >= 0 || node.type === "yaml") return;
    const { from, to } = place(node);
    if (from < 0 || from >= budget.server) {
      const own = nodeWeight(node, bytes, budget.remaining - weight, from, to);
      weight += own.weight;
      if (weight > budget.remaining) {
        passedAt = own.at >= 0 ? own.at : Math.max(from, 0);
        return;
      }
    }
    for (const child of node.children ?? []) {
      visit(child);
      if (passedAt >= 0) return;
    }
  };
  visit(root);
  return { weight, passedAt };
}
