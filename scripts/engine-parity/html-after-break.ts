// html-after-break.ts - inline HTML after a hard break whose value holds a later line that opens,
// past its indentation, with a list or block marker, read from a parser's tree.
//
// The class (dispatch://LINUX-3461/comment/00675ccd-8969-4790-9f60-240944fea7a8) is recognized on
// the trees the parsers give, never on the Markdown: an `html` node of a paragraph or heading, after
// a `hardbreak` of the same textblock, whose value has a line after its first that, past its spaces
// and tabs, opens with one of the markers of MARKER. Goldmark (pmdoc at main) reads such a value
// with the later line's indentation removed. The engine removes at most three columns of it: with
// four or more it keeps the columns past the third in the value, and with fewer the marker opens a
// block and ends the paragraph.
import type { JSONNode } from "./engine.ts";
import { textblocks } from "./nel-boundary.ts";

/** The class's name in a counts-only report. */
export const HTML_AFTER_BREAK_CLASS = "html-after-hard-break-marker-line";

/** The markers that open a block where a paragraph runs, in CommonMark and in Proof: a bullet or
 *  ordered list item, a block quote, an ATX heading, a code fence, a thematic break, a setext
 *  underline and a directive fence. */
const MARKER =
  /^(?:[-+*](?:[ \t]|$)|\d{1,9}[.)](?:[ \t]|$)|>|#{1,6}(?:[ \t]|$)|`{3,}|~{3,}|(?:\*[ \t]*){3,}$|(?:_[ \t]*){3,}$|(?:=+|-+)[ \t]*$|:{3,})/;
const INDENTATION = /^[ \t]*/;
const LINE_ENDING = /\r\n|\r|\n/;

/** Whether a line of `value` after its first opens, past its indentation, with a marker. */
export function opensABlock(value: string): boolean {
  return value
    .split(LINE_ENDING)
    .slice(1)
    .some((line) => MARKER.test(line.replace(INDENTATION, "")));
}

/** `value` with the indentation of each line after its first removed, as goldmark reads it. */
function withoutIndentation(value: string): string {
  const [first, ...later] = value.split(LINE_ENDING);
  return [first, ...later.map((line) => line.replace(INDENTATION, ""))].join("\n");
}

/** The value of every `html` node of `tree`'s paragraphs and headings, and of those the values in
 *  the class. */
function htmlValues(tree: JSONNode): { all: string[]; held: string[] } {
  const all: string[] = [];
  const held: string[] = [];
  for (const block of textblocks(tree)) {
    let afterBreak = false;
    for (const child of block.content ?? []) {
      if (child.type === "hardbreak") afterBreak = true;
      if (child.type !== "html" || typeof child.attrs?.value !== "string") continue;
      all.push(child.attrs.value);
      if (afterBreak && opensABlock(child.attrs.value)) held.push(child.attrs.value);
    }
  }
  return { all, held };
}

/** Whether each of `values` is among `among`, as many times as it occurs. */
function heldAmong(values: string[], among: string[]): boolean {
  const left = new Map<string, number>();
  for (const value of among) left.set(value, (left.get(value) ?? 0) + 1);
  for (const value of values) {
    const count = left.get(value) ?? 0;
    if (count === 0) return false;
    left.set(value, count - 1);
  }
  return true;
}

export interface HtmlAfterBreak {
  /** The tree pmdoc read holds a value in the class. */
  pmdoc: boolean;
  /** The tree the engine read holds a value in the class. */
  engine: boolean;
  /** A value in the class in one tree is not a value of an `html` node of the other. */
  differs: boolean;
  /** It differs, and with each later line's indentation removed on both sides it would not. */
  indentationAlone: boolean;
}

/** How one stored text stands in the class, or undefined where neither tree holds a value in it. */
export function htmlAfterBreak(pmdocTree?: JSONNode, engineTree?: JSONNode) {
  const pmdoc = pmdocTree ? htmlValues(pmdocTree) : { all: [], held: [] };
  const engine = engineTree ? htmlValues(engineTree) : { all: [], held: [] };
  if (pmdoc.held.length === 0 && engine.held.length === 0) return undefined;
  const same = (strip: (value: string) => string) =>
    heldAmong(pmdoc.held.map(strip), engine.all.map(strip)) &&
    heldAmong(engine.held.map(strip), pmdoc.all.map(strip));
  const differs = !same((value) => value);
  const reading: HtmlAfterBreak = {
    pmdoc: pmdoc.held.length > 0,
    engine: engine.held.length > 0,
    differs,
    indentationAlone: differs && same(withoutIndentation),
  };
  return reading;
}
