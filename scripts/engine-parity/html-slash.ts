// html-slash.ts - the html-unquoted-slash class: a raw HTML opening tag whose unquoted attribute
// value holds a slash after its first character, such as `<img src=img/a.png>` (not
// `<img src=/logo.png>` or a quoted value). The tag is found only where the head's own parser
// placed raw HTML (the `html_ranges` fact, api/html_ranges_test.go and engine-dump.ts), so code,
// escaped text and a tag the parser reads otherwise are never scanned; its position is read from
// the source lines around that place. A type-6 tag (CommonMark's block tag names, such as `div`)
// behind only `[]()` guards, or at a line's start, is also counted apart: a writer that drops the
// guard puts it where a reader opens an HTML block.

export const HTML_SLASH_CLASS = "html-unquoted-slash";
export const SLASH_POSITIONS = [
  "mid-line",
  "first line",
  "block-path line",
  "type-6 guarded",
  "type-6 line start",
] as const;
export type SlashPosition = (typeof SLASH_POSITIONS)[number];

/** A raw HTML node's place in the Markdown, in UTF-8 byte offsets. */
export interface HTMLRange {
  from: number;
  to: number;
}

interface SyntaxNode {
  type: string;
  from: number;
  to: number;
  children?: SyntaxNode[];
}

/** Every raw HTML node of a syntax tree, in document order. */
export function htmlRanges(root: SyntaxNode): HTMLRange[] {
  const ranges: HTMLRange[] = [];
  const walk = (node: SyntaxNode) => {
    if (node.type === "html" && node.from >= 0 && node.to > node.from) {
      ranges.push({ from: node.from, to: node.to });
    }
    for (const child of node.children ?? []) walk(child);
  };
  walk(root);
  return ranges;
}

// CommonMark 0.31.2's open tag (section 6.6), whitespace including at most one line ending.
const SPACE = String.raw`(?:[ \t]+(?:\r?\n[ \t]*)?|\r?\n[ \t]*)`;
const TAG_NAME = /^[ \t]*<([A-Za-z][A-Za-z0-9-]*)/;
const ATTRIBUTE = new RegExp(
  `${SPACE}[A-Za-z_:][A-Za-z0-9_.:-]*(?:${SPACE}?=${SPACE}?("[^"]*"|'[^']*'|[^ \\t\\r\\n"'=<>\`]+))?`,
  "y"
);
const TAG_END = new RegExp(`${SPACE}?/?>`, "y");
// CommonMark 0.31.2's HTML block start condition 6 (section 4.6).
const TYPE_6 = new Set(
  (
    "address article aside base basefont blockquote body caption center col colgroup dd details " +
    "dialog dir div dl dt fieldset figcaption figure footer form frame frameset h1 h2 h3 h4 h5 " +
    "h6 head header hr html iframe legend li link main menu menuitem nav noframes ol optgroup " +
    "option p param search section summary table tbody td tfoot th thead title tr track ul"
  ).split(" ")
);

/** The lower-case tag name where `value` starts with an open tag holding an unquoted value with
 *  a later slash. */
function laterSlashTag(value: string): string | undefined {
  const name = TAG_NAME.exec(value);
  if (!name?.[1]) return undefined;
  let at = name[0].length;
  let laterSlash = false;
  for (;;) {
    ATTRIBUTE.lastIndex = at;
    const attribute = ATTRIBUTE.exec(value);
    if (!attribute) break;
    const unquoted = attribute[1] !== undefined && !/^["']/.test(attribute[1]);
    if (unquoted && attribute[1]?.indexOf("/", 1) !== -1) laterSlash = true;
    at = ATTRIBUTE.lastIndex;
  }
  TAG_END.lastIndex = at;
  return laterSlash && TAG_END.test(value) ? name[1].toLowerCase() : undefined;
}

const LINE_FEED = 0x0a;
/** Only quote markers, list markers and spaces: the tag starts its line's content. */
const CONTAINER_PREFIX = /^(?:[ \t]*(?:>|[-+*](?=[ \t])|\d{1,9}[.)](?=[ \t])))*[ \t]*/;
const LIST_MARKER = /(?:^|[ \t>])(?:[-+*]|\d{1,9}[.)])[ \t]/;
const BLANK = /^[ \t>]*\r?$/;
const GUARDS = /^(?:\[\]\(\))+$/;

function positionsOf(bytes: Buffer, from: number, type6: boolean): SlashPosition[] {
  const lineStart = from === 0 ? 0 : bytes.lastIndexOf(LINE_FEED, from - 1) + 1;
  const prefix = bytes.toString("utf8", lineStart, from);
  const container = CONTAINER_PREFIX.exec(prefix)?.[0] ?? "";
  const inline = prefix.slice(container.length);
  if (inline !== "") {
    return type6 && GUARDS.test(inline) ? ["mid-line", "type-6 guarded"] : ["mid-line"];
  }
  const lineEnd = bytes.indexOf(LINE_FEED, from);
  const nextEnd = lineEnd < 0 ? -1 : bytes.indexOf(LINE_FEED, lineEnd + 1);
  const next =
    lineEnd < 0 ? "" : bytes.toString("utf8", lineEnd + 1, nextEnd < 0 ? undefined : nextEnd);
  const previousStart = lineStart < 2 ? 0 : bytes.lastIndexOf(LINE_FEED, lineStart - 2) + 1;
  const previous = lineStart === 0 ? "" : bytes.toString("utf8", previousStart, lineStart - 1);
  // A list marker opens a new item, which no earlier line continues.
  const continues = !LIST_MARKER.test(container) && !BLANK.test(previous);
  const line = continues || !BLANK.test(next) ? "block-path line" : "first line";
  return type6 ? [line, "type-6 line start"] : [line];
}

/** The positions of the class's tags in `markdown`, each once and in SLASH_POSITIONS order;
 *  undefined where the head gave no ranges. */
export function htmlSlashPositions(markdown: string, ranges: unknown): SlashPosition[] | undefined {
  if (!Array.isArray(ranges)) return undefined;
  const bytes = Buffer.from(markdown, "utf8");
  const found = new Set<SlashPosition>();
  for (const range of ranges as Partial<HTMLRange>[]) {
    const { from, to } = range ?? {};
    if (typeof from !== "number" || typeof to !== "number") continue;
    if (from < 0 || to > bytes.length || from >= to) continue;
    const tag = laterSlashTag(bytes.toString("utf8", from, to));
    if (tag === undefined) continue;
    for (const position of positionsOf(bytes, from, TYPE_6.has(tag))) found.add(position);
  }
  return SLASH_POSITIONS.filter((position) => found.has(position));
}
