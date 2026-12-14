// crlf-positions.ts - the line-ending classes of kind (c), one for each position: a value in which
// the base keeps the carriage return of a CR LF or a lone CR, where the candidate reads the value
// as its LF form reads. CommonMark takes a CR LF, a lone CR and a line feed for one line ending.
// main's Go reader keeps the CR of a CR LF in a code span, a code block (with a stray CR after its
// last line), inline HTML and a link's or picture's title, and so in a picture's alt text that
// holds such a code span or HTML; main's browser engine also keeps a CR in a paragraph's words.
// Each class is recognized on two trees alone. A seventh class is a source fact's: a lone CR that
// main's code reader and an upload's measure do not take for a line ending, where the head does.
import { stableJSON } from "./canonical.ts";
import type { JSONMark, JSONNode } from "./engine.ts";

export const CRLF_CLASS = "carriage-return-line-ending";
/** The positions. `inline code` is CommonMark's code span, named by the editor's mark: a
 *  counts-only report prints no `span`, the word of the HTML tags its tests hold apart. */
export const CRLF_POSITIONS = [
  "paragraph",
  "inline code",
  "code block",
  "inline HTML",
  "alt",
  "title",
] as const;
export type CrlfPosition = (typeof CRLF_POSITIONS)[number];

/** What each position is, as its class names it. A paragraph's words are those of any textblock
 *  but a code block: a heading's, a table cell's, a mark's and a link's words included. */
const HELD: Record<CrlfPosition, string> = {
  paragraph: "a paragraph's words",
  "inline code": "inline code",
  "code block": "a code block",
  "inline HTML": "inline HTML",
  alt: "a picture's alt text",
  title: "a link's or picture's title",
};

/** The class compare.ts gives a field whose two trees differ at such places alone, named by the
 *  first of them. */
export function crlfClass(position: CrlfPosition): string {
  return `line ending: the base keeps a CR the candidate reads as its LF form, in ${HELD[position]}`;
}

/** The printed name of crlfClass(position) in a counts-only report (closed.ts). */
export function crlfLabel(position: CrlfPosition): string {
  return `line ending in ${HELD[position]}, its LF form at the candidate, a CR kept at the base`;
}

const SYNTAX = /[\\^$.*+?()[\]{}|]/g;

/** Whether `candidate` is `base`, which holds a CR, read as its LF form reads. In a value that
 *  keeps its line feeds each CR LF and lone CR is a line feed, and a code block also loses the
 *  stray CR main's reader keeps after its last line. In a paragraph's words a soft break reads as
 *  a space or as a line: a CR LF before a line is that line, and a CR before the space its line
 *  feed became, or a lone CR, is the space or the line. */
function readsAsLineFeeds(base: string, candidate: string, position: CrlfPosition): boolean {
  if (base === candidate || !base.includes("\r")) return false;
  const held = position === "code block" && base.endsWith("\r") ? base.slice(0, -1) : base;
  const escaped = held.replace(SYNTAX, "\\$&");
  const pattern =
    position === "paragraph"
      ? escaped.replace(/\r\n/g, "\n").replace(/\r ?/g, "[\\n ]")
      : escaped.replace(/\r\n?/g, "\n");
  return new RegExp(`^${pattern}$`, "u").test(candidate);
}

/** The position of the attribute `key` of a node or mark of type `type`, where a class reads it. */
function attributePosition(type: string, key: string): CrlfPosition | undefined {
  if (type === "image" && key === "alt") return "alt";
  if ((type === "image" || type === "link") && key === "title") return "title";
  if (type === "html" && key === "value") return "inline HTML";
  return undefined;
}

function sameAttributes(
  type: string,
  base: Record<string, unknown> | undefined,
  candidate: Record<string, unknown> | undefined,
  places: CrlfPosition[]
): boolean {
  for (const key of new Set([...Object.keys(base ?? {}), ...Object.keys(candidate ?? {})])) {
    const left = base?.[key];
    const right = candidate?.[key];
    if (stableJSON(left) === stableJSON(right)) continue;
    const position = attributePosition(type, key);
    if (
      position === undefined ||
      typeof left !== "string" ||
      typeof right !== "string" ||
      !readsAsLineFeeds(left, right, position)
    ) {
      return false;
    }
    places.push(position);
  }
  return true;
}

function sameMarks(
  base: JSONMark[] | undefined,
  candidate: JSONMark[] | undefined,
  places: CrlfPosition[]
): boolean {
  const left = base ?? [];
  const right = candidate ?? [];
  return (
    left.length === right.length &&
    left.every((mark, index) => {
      const other = right[index] as JSONMark;
      return mark.type === other.type && sameAttributes(mark.type, mark.attrs, other.attrs, places);
    })
  );
}

/** A node's content as runs: adjacent text under equal marks, each hard break a line feed in it
 *  (its attributes in `breaks`), so a lone CR the candidate reads as a line lines up with the
 *  hard break that line is; and each other child alone. */
type Run = { text: string; marks?: JSONMark[]; breaks: string[] } | { node: JSONNode };

function runs(node: JSONNode): Run[] {
  const out: Run[] = [];
  for (const child of node.content ?? []) {
    if (child.type !== "text" && child.type !== "hardbreak") {
      out.push({ node: child });
      continue;
    }
    const last = out.at(-1);
    const run =
      last !== undefined && "text" in last && stableJSON(last.marks) === stableJSON(child.marks)
        ? last
        : { text: "", marks: child.marks, breaks: [] };
    if (run !== last) out.push(run);
    if (child.type === "text") {
      run.text += child.text ?? "";
    } else {
      run.text += "\n";
      run.breaks.push(stableJSON(child.attrs ?? {}));
    }
  }
  return out;
}

function sameRun(base: Run, candidate: Run, places: CrlfPosition[], inCode: boolean): boolean {
  if ("node" in base || "node" in candidate) {
    return "node" in base && "node" in candidate && sameNode(base.node, candidate.node, places);
  }
  if (!sameMarks(base.marks, candidate.marks, places)) return false;
  if (
    base.breaks.length === candidate.breaks.length &&
    stableJSON(base.breaks) !== stableJSON(candidate.breaks)
  ) {
    return false;
  }
  if (base.text === candidate.text) return true;
  const position = inCode
    ? "code block"
    : base.marks?.some((mark) => mark.type === "inlineCode")
      ? "inline code"
      : "paragraph";
  if (!readsAsLineFeeds(base.text, candidate.text, position)) return false;
  places.push(position);
  return true;
}

function sameNode(base: JSONNode, candidate: JSONNode, places: CrlfPosition[]): boolean {
  if (base.type !== candidate.type) return false;
  if (!sameMarks(base.marks, candidate.marks, places)) return false;
  if (!sameAttributes(base.type, base.attrs, candidate.attrs, places)) return false;
  const left = runs(base);
  const right = runs(candidate);
  return (
    left.length === right.length &&
    left.every((run, index) =>
      sameRun(run, right[index] as Run, places, base.type === "code_block")
    )
  );
}

/** The position of each place, in document order, where `base` keeps a CR that `candidate` reads
 *  as its LF form, where the two canonical trees differ at such places alone; undefined where
 *  they differ anywhere else, or nowhere. */
export function crlfPlaces(base: JSONNode, candidate: JSONNode): CrlfPosition[] | undefined {
  const places: CrlfPosition[] = [];
  return sameNode(base, candidate, places) && places.length > 0 ? places : undefined;
}

/** Each value of `tree` a class reads, with its position: a code block's text, inline code's, an
 *  inline HTML node's value, a picture's alt text and title, a link's title, and each other
 *  textblock's words, a hard break a line feed and each run of inline code or other inline node
 *  one U+FFFC, so a CR in inline code is no CR of its paragraph's words. */
function values(tree: JSONNode): [CrlfPosition, string][] {
  const out: [CrlfPosition, string][] = [];
  const attributes = (type: string, attrs: Record<string, unknown> | undefined) => {
    for (const [key, value] of Object.entries(attrs ?? {})) {
      const position = attributePosition(type, key);
      if (position !== undefined && typeof value === "string") out.push([position, value]);
    }
  };
  const walk = (node: JSONNode) => {
    attributes(node.type, node.attrs);
    for (const mark of node.marks ?? []) attributes(mark.type, mark.attrs);
    let words: string | undefined;
    let span: string | undefined;
    const endSpan = () => {
      if (span !== undefined) out.push(["inline code", span]);
      span = undefined;
    };
    for (const child of node.content ?? []) {
      if (child.type !== "text" && child.type !== "hardbreak") {
        endSpan();
        walk(child);
        if (words !== undefined) words += "\uFFFC";
        continue;
      }
      for (const mark of child.marks ?? []) attributes(mark.type, mark.attrs);
      const text = child.type === "text" ? (child.text ?? "") : "\n";
      if (node.type !== "code_block" && child.marks?.some((mark) => mark.type === "inlineCode")) {
        if (span === undefined) words = `${words ?? ""}\uFFFC`;
        span = (span ?? "") + text;
        continue;
      }
      endSpan();
      words = (words ?? "") + text;
    }
    endSpan();
    if (words !== undefined)
      out.push([node.type === "code_block" ? "code block" : "paragraph", words]);
  };
  walk(tree);
  return out;
}

/** A value's key for finding the candidate's values that may be its LF form, which
 *  readsAsLineFeeds then decides: the value with its line endings, and in a paragraph's words
 *  its spaces too, taken for one, and a code block's last line feed dropped. */
function lookupKey(position: CrlfPosition, value: string): string {
  if (position === "paragraph") return value.replace(/[\r\n ]+/g, " ");
  const lines = value.replace(/\r\n?/g, "\n");
  return position === "code block" ? lines.replace(/\n$/, "") : lines;
}

/** Each position, in CRLF_POSITIONS order, where `base` holds a value with a CR that `candidate`
 *  holds, anywhere in a value of the same position, read as its LF form, whatever else the two
 *  canonical trees differ in: the census of crlfPlaces's classes. */
export function crlfPresence(base: JSONNode, candidate: JSONNode): CrlfPosition[] {
  const held = values(base).filter(([, value]) => value.includes("\r"));
  if (held.length === 0) return [];
  const read = new Map<string, string[]>();
  for (const [position, value] of values(candidate)) {
    const key = `${position}\0${lookupKey(position, value)}`;
    const found = read.get(key);
    if (found) found.push(value);
    else read.set(key, [value]);
  }
  const found = new Set<CrlfPosition>();
  for (const [position, value] of held) {
    if (found.has(position)) continue;
    const others = read.get(`${position}\0${lookupKey(position, value)}`) ?? [];
    if (others.some((other) => readsAsLineFeeds(value, other, position))) found.add(position);
  }
  return CRLF_POSITIONS.filter((position) => found.has(position));
}

/** The facts of the lone-CR class: main's code reader (`text.CodeRanges`, `fact:code_ranges`) and
 *  an upload's measure (`MeasureDocument`, `fact:measure`). */
export const LONE_CR_FACTS = ["code_ranges", "measure"] as const;
export type LoneCrFact = (typeof LONE_CR_FACTS)[number];

export const LONE_CR_CLASS =
  "line ending: a lone CR main's code reader and measure do not take for a line ending, the LF form answered alike";
/** The printed name of LONE_CR_CLASS in a counts-only report (closed.ts). */
export const LONE_CR_LABEL =
  "lone CR that main's code reader and measure do not take for a line ending";

/** Whether `markdown` holds a carriage return no line feed follows. */
export function holdsLoneCR(markdown: string): boolean {
  return /\r(?!\n)/.test(markdown);
}

/** Whether the fact `name`, whose two answers for `markdown` differ, is in the lone-CR class: the
 *  text holds a lone CR, and the fact of its LF form (each side's class fact `lone_cr_lf_form`,
 *  api/lone_cr_lf_form_test.go) answers the same at both, so the lone CR alone makes the
 *  difference. */
export function loneCrFact(
  markdown: string | undefined,
  name: string,
  reference: unknown,
  candidate: unknown
): boolean {
  if (markdown === undefined || !holdsLoneCR(markdown)) return false;
  if (!(LONE_CR_FACTS as readonly string[]).includes(name)) return false;
  const left = (reference as Record<string, unknown> | null | undefined)?.[name];
  const right = (candidate as Record<string, unknown> | null | undefined)?.[name];
  return left !== undefined && right !== undefined && stableJSON(left) === stableJSON(right);
}
