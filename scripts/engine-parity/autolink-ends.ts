// autolink-ends.ts - the two paragraph ends after an autolink that no writer and reader pair at
// main keeps (the four web-address trees of dispatch://LINUX-3461/artifact/url4-json, unresolved by
// plan v88: dispatch://LINUX-3461/comment/fdec7df5-2c17-47da-ba26-f59ab5c5fb2b).
//
// - autolink-hard-break-paragraph-end: a paragraph whose last inline is a hard break written right
//   after an autolink, `<…>\` or a bare address then `\` at the paragraph's end. No reader draws a
//   hard break at a paragraph's end, so a parser's tree holds the autolink and then a backslash as
//   text, or a bare address that took the backslash in; the Markdown holds a line that ends with
//   that address and the backslash, which tells the written hard break from an escaped backslash
//   (`<…>\\`), whose tree is the same.
// - quote-autolink-marker-line-end: a quote paragraph that ends after an autolink, with the next
//   line holding only the quote marker. The tree holds no trace of that line, so the Markdown is
//   read for it: a quote line that ends with the autolink's address, `<…>` or bare, then a line of
//   quote markers alone.
//
// Each class is recognized from a parser's tree first, which names the autolink's address, and
// the Markdown is then read only for that address at a line's end.
import type { JSONNode } from "./engine.ts";

export const AUTOLINK_BREAK_CLASS = "autolink-hard-break-paragraph-end";
export const QUOTE_MARKER_LINE_CLASS = "quote-autolink-marker-line-end";

/** The address of a text node under a link whose text is its address (an autolink: a URI, a
 *  `www.` address or a mail address), or undefined. */
function autolink(node: JSONNode | undefined): string | undefined {
  if (node?.type !== "text" || !node.text) return undefined;
  const href = node.marks?.find((mark) => mark.type === "link")?.attrs?.href;
  if (typeof href !== "string") return undefined;
  if (href === node.text && /^[a-z][a-z0-9+.-]{1,31}:/i.test(href)) return node.text;
  if (href === `http://${node.text}` || href === `mailto:${node.text}`) return node.text;
  return undefined;
}

/** Every paragraph of `node`, with whether a quote holds it at any depth. */
function* paragraphs(node: JSONNode, quoted = false): Generator<[JSONNode, boolean]> {
  if (node.type === "paragraph") {
    yield [node, quoted];
    return;
  }
  for (const child of node.content ?? []) {
    yield* paragraphs(child, quoted || node.type === "blockquote");
  }
}

/** Whether `line` ends with `address`, written `<address>` or bare after a space or a marker. */
function endsWithAddress(line: string, address: string): boolean {
  if (line.endsWith(`<${address}>`)) return true;
  if (!line.endsWith(address)) return false;
  const before = line.slice(0, line.length - address.length);
  return before === "" || /[\s>]$/u.test(before);
}

const BACKSLASH_TEXT = /^[ \t\n]*\\$/;
const QUOTE_LINE = /^[ \t]*(?:(?:[-+*]|\d{1,9}[.)])[ \t]+)*>/;
const MARKER_LINE = /^[ \t]*(?:>[ \t]*)+$/;

/** Whether one stored text is in each autolink class as one parser read it. */
export interface AutolinkEnds {
  hardBreak: boolean;
  markerLine: boolean;
}

/** Whether one stored text is in each class as one parser read it: `tree` is that parser's tree
 *  of `markdown`. */
export function autolinkEnds(markdown: string, tree: JSONNode | undefined): AutolinkEnds {
  const breakAddresses = new Set<string>();
  const quoteAddresses = new Set<string>();
  for (const [paragraph, quoted] of tree ? paragraphs(tree) : []) {
    const inlines = paragraph.content ?? [];
    const last = inlines[inlines.length - 1];
    const lastAddress = autolink(last);
    const beforeAddress = autolink(inlines[inlines.length - 2]);
    if (last?.type === "text" && BACKSLASH_TEXT.test(last.text ?? "") && beforeAddress) {
      // `<…>\`, or a bare address and a backslash on the next line.
      breakAddresses.add(beforeAddress.replace(/\\$/, ""));
    } else if (lastAddress?.endsWith("\\")) {
      // A bare address that took the backslash in.
      breakAddresses.add(lastAddress.slice(0, -1));
    }
    if (quoted && lastAddress) quoteAddresses.add(lastAddress);
  }
  const lines = markdown.split(/\r\n|\r|\n/).map((line) => line.trimEnd());
  const hardBreak = lines.some(
    (line) =>
      line.endsWith("\\") &&
      [...breakAddresses].some((address) => endsWithAddress(line.slice(0, -1), address))
  );
  const markerLine = lines.some(
    (line, index) =>
      QUOTE_LINE.test(line) &&
      MARKER_LINE.test(lines[index + 1] ?? "") &&
      [...quoteAddresses].some((address) => endsWithAddress(line, address))
  );
  return { hardBreak, markerLine };
}
