// table-row-line.ts - a case of "a paragraph read as code, a table, a list, a quote or a heading":
// a line right after a table's last row that goldmark, pmdoc's reader at N, takes as one more body
// row and the editor's parser reads as another block: indented code (four columns or a tab), an
// ordered list item not numbered 1, or an empty list item. For example
//
//   | Key | Value |
//   | --- | --- |
//   | A10 | old |
//       | A11 | new |
//
// The line is found on the Markdown: a top-level table (a header line, a delimiter row, its body
// lines up to a blank line, outside fenced code) whose body holds a line of one of those shapes.
// Each parser's tree then says where the line went: a table under the same header with more body
// rows than the rows before the line took it as a row; one with exactly those rows and then a
// code block or a list read it as another block.
import type { JSONNode } from "./engine.ts";

export const TABLE_ROW_LINE_CLASS = "table-last-row-next-line";

/** How the two parsers read the first such line of a text: pmdoc as a row and the engine as a
 *  block (the class's case), the other way, both as rows, both as blocks, or another reading. */
export type TableRowLine = "pmdocRow" | "engineRow" | "rows" | "blocks" | "other";

const DELIMITER = /^ {0,3}\|?[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*$/;
const FENCE = /^ {0,3}(`{3,}|~{3,})/;
const INDENTED = /^(?: {0,3}\t| {4})/;
const ORDERED = /^ {0,3}(\d{1,9})[.)](?:[ \t]|$)/;
const EMPTY_ITEM = /^ {0,3}(?:[-+*]|\d{1,9}[.)])[ \t]*$/;
const BLOCKS = new Set(["code_block", "ordered_list", "bullet_list"]);

/** Whether `line` would open indented code, an ordered item not numbered 1 or an empty item. */
function blockShaped(line: string): boolean {
  if (INDENTED.test(line) || EMPTY_ITEM.test(line)) return true;
  const ordered = ORDERED.exec(line);
  return ordered !== null && Number(ordered[1]) !== 1;
}

/** A cell's words, without the characters inline marks are written with, so a header written
 *  `**Key**` matches its tree's `Key`. */
const plain = (cell: string) =>
  cell
    .replace(/[*_`~\\]/g, "")
    .replace(/\s+/g, " ")
    .trim();

/** A row's cells, their outer pipes dropped; an escaped pipe stays in its cell. */
function cells(line: string): string[] {
  const inner = line
    .trim()
    .replace(/^\|/, "")
    .replace(/(?<!\\)\|$/, "");
  return inner.split(/(?<!\\)\|/).map((cell) => plain(cell.replace(/\\\|/g, "|")));
}

/** Each table of `markdown` with a block-shaped body line: its header's cells and the body rows
 *  before the first such line. */
function candidates(markdown: string): { header: string[]; rows: number }[] {
  const lines = markdown.split(/\r?\n/);
  const found: { header: string[]; rows: number }[] = [];
  let fence: string | undefined;
  for (let index = 0; index + 1 < lines.length; index++) {
    const line = lines[index] as string;
    const opening = FENCE.exec(line);
    if (fence !== undefined) {
      if (
        opening &&
        (opening[1] as string)[0] === fence[0] &&
        (opening[1] as string).length >= fence.length
      ) {
        fence = undefined;
      }
      continue;
    }
    if (opening) {
      fence = opening[1];
      continue;
    }
    const delimiter = lines[index + 1] as string;
    if (
      INDENTED.test(line) ||
      !line.includes("|") ||
      !delimiter.includes("|") ||
      !DELIMITER.test(delimiter)
    ) {
      continue;
    }
    let rows = 0;
    let body = index + 2;
    for (; body < lines.length && (lines[body] as string).trim() !== ""; body++) {
      if (blockShaped(lines[body] as string)) {
        found.push({ header: cells(line), rows });
        break;
      }
      rows++;
    }
    index = body;
  }
  return found;
}

/** All the text under `node`, joined. */
function textOf(node: JSONNode): string {
  if (node.type === "text") return node.text ?? "";
  return (node.content ?? []).map(textOf).join("");
}

/** Where `tree` put the line after `rows` body rows of the table under `header`. */
function placeOf(
  tree: JSONNode | undefined,
  header: string[],
  rows: number
): "row" | "block" | "other" {
  const walk = (node: JSONNode): "row" | "block" | "other" | undefined => {
    const children = node.content ?? [];
    for (const [index, child] of children.entries()) {
      if (child.type === "table") {
        const [first, ...body] = child.content ?? [];
        const heading = (first?.content ?? []).map((cell) => plain(textOf(cell)));
        if (heading.length === header.length && heading.every((cell, i) => cell === header[i])) {
          if (body.length > rows) return "row";
          if (body.length === rows && BLOCKS.has(children[index + 1]?.type ?? "")) return "block";
          return "other";
        }
      }
      const inner = walk(child);
      if (inner) return inner;
    }
    return undefined;
  };
  return (tree && walk(tree)) ?? "other";
}

/** Where `markdown` holds such a line, how the parsers read the first one; undefined otherwise. */
export function tableRowLine(
  markdown: string,
  pmdocTree: JSONNode | undefined,
  engineTree: JSONNode | undefined
): TableRowLine | undefined {
  const [first] = candidates(markdown);
  if (!first) return undefined;
  const pmdoc = placeOf(pmdocTree, first.header, first.rows);
  const engine = placeOf(engineTree, first.header, first.rows);
  if (pmdoc === "row" && engine === "block") return "pmdocRow";
  if (pmdoc === "block" && engine === "row") return "engineRow";
  if (pmdoc === "row" && engine === "row") return "rows";
  if (pmdoc === "block" && engine === "block") return "blocks";
  return "other";
}
