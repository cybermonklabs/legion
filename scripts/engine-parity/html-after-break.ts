// Raw HTML classes are recognized on both parsers' trees, never on Markdown. Goldmark removes a
// later HTML line's indentation; the engine removes at most three columns, so a marker within
// that indentation opens a block while one indented further remains part of the HTML value.
import type { JSONNode } from "./engine.ts";
import { textblocks } from "./nel-boundary.ts";

export const HTML_AFTER_BREAK_CLASS = "html-after-hard-break-marker-line";
export const HTML_BLOCK_LINE_CLASS = "html-value-block-line";
/** Markers that can interrupt a paragraph in CommonMark or Proof. */

const MARKER =
  /^(?:[-+*](?:[ \t]|$)|\d{1,9}[.)](?:[ \t]|$)|>|#{1,6}(?:[ \t]|$)|`{3,}|~{3,}|(?:\*[ \t]*){3,}$|(?:_[ \t]*){3,}$|(?:=+|-+)[ \t]*$|:{3,})/;
const INDENTATION = /^[ \t]*/;
const LINE_ENDING = /\r\n|\r|\n/;

export function opensABlock(value: string): boolean {
  return value
    .split(LINE_ENDING)
    .slice(1)
    .some((line) => MARKER.test(line.replace(INDENTATION, "")));
}

function opensABlockWithinThreeColumns(value: string): boolean {
  return value
    .split(LINE_ENDING)
    .slice(1)
    .some((line) => {
      const indentation = INDENTATION.exec(line)?.[0] ?? "";
      let columns = 0;
      for (const character of indentation) columns += character === "\t" ? 4 - (columns % 4) : 1;
      return columns <= 3 && MARKER.test(line.slice(indentation.length));
    });
}

function withoutIndentation(value: string): string {
  const [first, ...later] = value.split(LINE_ENDING);
  return [first, ...later.map((line) => line.replace(INDENTATION, ""))].join("\n");
}

function htmlValues(
  tree: JSONNode,
  held: (value: string, afterBreak: boolean) => boolean
): { all: string[]; held: string[] } {
  const all: string[] = [];
  const values: string[] = [];
  for (const block of textblocks(tree)) {
    let afterBreak = false;
    for (const child of block.content ?? []) {
      if (child.type === "hardbreak") afterBreak = true;
      if (child.type !== "html" || typeof child.attrs?.value !== "string") continue;
      all.push(child.attrs.value);
      if (held(child.attrs.value, afterBreak)) values.push(child.attrs.value);
    }
  }
  return { all, held: values };
}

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

function classify(
  pmdocTree: JSONNode | undefined,
  engineTree: JSONNode | undefined,
  held: (value: string, afterBreak: boolean) => boolean
): HtmlAfterBreak | undefined {
  const pmdoc = pmdocTree ? htmlValues(pmdocTree, held) : { all: [], held: [] };
  const engine = engineTree ? htmlValues(engineTree, held) : { all: [], held: [] };
  if (pmdoc.held.length === 0 && engine.held.length === 0) return undefined;
  const same = (strip: (value: string) => string) =>
    heldAmong(pmdoc.held.map(strip), engine.all.map(strip)) &&
    heldAmong(engine.held.map(strip), pmdoc.all.map(strip));
  const differs = !same((value) => value);
  return {
    pmdoc: pmdoc.held.length > 0,
    engine: engine.held.length > 0,
    differs,
    indentationAlone: differs && same(withoutIndentation),
  };
}

export function htmlAfterBreak(pmdocTree?: JSONNode, engineTree?: JSONNode) {
  return classify(pmdocTree, engineTree, (value, afterBreak) => afterBreak && opensABlock(value));
}

export function htmlBlockLine(pmdocTree?: JSONNode, engineTree?: JSONNode) {
  return classify(pmdocTree, engineTree, opensABlockWithinThreeColumns);
}
