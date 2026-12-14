import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { documentFromJSON } from "../src/document-json";
import { createHeadlessProof } from "../src/lib-headless";
import { serverBlockSchema as blockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";
import {
  type Clipboard,
  type ColumnAlignment,
  cellPositions,
  columnAlignmentOf,
  copySelection,
  DOM_GLOBALS,
  delimiterAlignments,
  isDelimiterRow,
  pasteClipboard,
  placeCaret,
  rowCells,
  selectCells,
  TABLE_ROW,
  withDomGlobals,
  withoutDelimiterPadding,
} from "./paste";
import { type PasteCase, type PasteTarget, pasteCases } from "./paste-matrix-cases";

/**
 * The clipboard matrix of paste-matrix-cases.ts, pasted in the editor Dispatch runs. Each case
 * seeds the editor with its `spec`, puts the caret or the cell selection where its `target` says,
 * and pastes its `clipboard`, or the clipboard the editor's own copy of its `copyCells` writes.
 * It compares the Markdown the editor writes with the case's expected `stored` through
 * `withoutWriterStyle`, and each column's alignment with the one the delimiter rows of `stored`
 * name (`columnAlignments` against `delimiterAlignments`). "none" and `null` both mean no
 * alignment. No server runs here.
 *
 * The editor is the one Dispatch runs, with the document service's own block schema, so a pasted
 * `:::ask` or a seeded `:::callout` is the typed block it is there.
 */

/** happy-dom's window, which `withDomWindow` has put on `globalThis` for the editor. */
function domWindow(): Record<string, unknown> {
  return (globalThis as unknown as { window: Record<string, unknown> }).window;
}

/**
 * Runs `paste` with `CSSStyleSheet.rules` readable. A browser's `rules` is the legacy alias of
 * `cssRules`, which happy-dom alone implements, and prosemirror-view's `readHTML` reads `rules`
 * on every sheet of the document it parses the clipboard in - the spreadsheet cases' clipboards
 * carry a `<style>` block, so without the alias the paste throws `style.rules is undefined`.
 */
function withStyleSheetRules<T>(run: () => T): T {
  const sheets = domWindow().CSSStyleSheet as { prototype: object } | undefined;
  if (sheets === undefined || "rules" in sheets.prototype) return run();
  Object.defineProperty(sheets.prototype, "rules", {
    configurable: true,
    get(this: { cssRules: unknown }) {
      return this.cssRules;
    },
  });
  try {
    return run();
  } finally {
    Reflect.deleteProperty(sheets.prototype, "rules");
  }
}

function findText(view: EditorView, quote: string): { from: number; to: number } {
  let found: { from: number; to: number } | undefined;
  view.state.doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    const index = node.isText ? (node.text ?? "").indexOf(quote) : -1;
    if (index >= 0) found = { from: pos + index, to: pos + index + quote.length };
    return found === undefined;
  });
  if (found === undefined) throw new Error(`the document holds no ${JSON.stringify(quote)}`);
  return found;
}

function cellAt(view: EditorView, text: string): number {
  const cell = cellPositions(view).find((candidate) => candidate.text === text);
  if (cell === undefined)
    throw new Error(`the table holds no cell reading ${JSON.stringify(text)}`);
  return cell.pos;
}

function selectTarget(view: EditorView, target: PasteTarget): void {
  if ("caretAfter" in target) {
    placeCaret(view, findText(view, target.caretAfter).to);
    return;
  }
  if ("selectText" in target) {
    const { from, to } = findText(view, target.selectText);
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
    return;
  }
  if ("cells" in target) {
    selectCells(view, cellAt(view, target.cells[0]), cellAt(view, target.cells[1]));
  }
}

/** Copies the cells of the rectangle between the cells reading `cells` (`copySelection`). */
function copyOfCells(view: EditorView, cells: readonly [string, string]): Clipboard {
  selectCells(view, cellAt(view, cells[0]), cellAt(view, cells[1]));
  return copySelection(view);
}

function drawnRows(view: EditorView): string[][] {
  const rows: string[][] = [];
  view.state.doc.descendants((node) => {
    if (!node.type.name.endsWith("_row")) return true;
    rows.push(node.children.map((cell) => cell.textContent));
    return false;
  });
  return rows;
}

/** The hard breaks in the document: `hardbreak` is Milkdown's name for ProseMirror's
 *  `hard_break`. */
function hardBreakCount(view: EditorView): number {
  let breaks = 0;
  view.state.doc.descendants((node) => {
    if (node.type.name === "hardbreak") breaks += 1;
    return true;
  });
  return breaks;
}

/** The writer's escaped space, compared with `&#32;` in stored expectations. */
const EDITOR_ESCAPED_SPACE = /&#x20;/gi;

/**
 * The editor's Markdown is compared with the cases' stored spellings. The normaliser collapses
 * only the differences that those expected strings still hold:
 *
 * - table cells and delimiter cells may have different padding;
 * - an empty cell may be `<br />` rather than empty;
 * - an escaped space may be `&#x20;` rather than `&#32;`;
 * - a paragraph after a table may have a blank line before it.
 *
 * A delimiter cell keeps its colons, so a column's alignment is compared rather than collapsed.
 * `runCase` compares each
 * column's alignment against the case's own delimiter row as well (`columnAlignments` against
 * `delimiterAlignments`), which names the column a markdown diff only shows.
 *
 * It never touches a cell's own text, the number of cells in a row, the number of rows, or any
 * text outside a table: a wrong cell, a lost cell or a lost row still reports.
 */
function withoutWriterStyle(markdown: string): string {
  const lines = markdown.split("\n");
  const read: string[] = [];
  for (const [index, line] of lines.entries()) {
    const row = TABLE_ROW.exec(line);
    if (row === null) {
      if (line.trim() === "") {
        const afterTable = TABLE_ROW.test(lines[index - 1] ?? "") && lines[index + 1] !== undefined;
        if (afterTable) continue;
      }
      read.push(line.replaceAll(EDITOR_ESCAPED_SPACE, "&#32;"));
      continue;
    }
    const [, indent, body] = row;
    const cells = rowCells(body ?? "").slice(0, -1);
    const written = isDelimiterRow(lines, index, cells)
      ? cells.map(withoutDelimiterPadding)
      : cells.map((cell) => (cell.trim() === "<br />" ? "" : cell.trim()));
    read.push(`${indent}| ${written.join(" | ")} |`);
  }
  return read.join("\n");
}

/** Each table's header alignments as the editor holds them. "none" reads as `null` here, so a
 *  column aligned nowhere compares with the expected delimiter row's `---`. */
function columnAlignments(view: EditorView): ColumnAlignment[][] {
  const tables: ColumnAlignment[][] = [];
  view.state.doc.descendants((node) => {
    if (node.type.name !== "table_header_row") return true;
    tables.push(node.children.map((cell) => columnAlignmentOf(cell.attrs.alignment)));
    return false;
  });
  return tables;
}

test("the writer normaliser collapses the padding of a row and of a delimiter row", () => {
  expect(
    withoutWriterStyle(
      "| alpha one   | beta two               |\n| :---------- | :--------------------- |\n| gamma three | deltaFirst Second four |\n"
    )
  ).toBe(
    withoutWriterStyle(
      "| alpha one | beta two |\n| :--- | :--- |\n| gamma three | deltaFirst Second four |\n"
    )
  );
  expect(withoutWriterStyle("| a | <br /> |\n")).toBe(withoutWriterStyle("| a |  |\n"));
});

test("the writer normaliser reports a column the two writers align differently", () => {
  expect(withoutWriterStyle("| a | b |\n| :---------- | --- |\n| c | d |\n")).not.toBe(
    withoutWriterStyle("| a | b |\n| --- | --- |\n| c | d |\n")
  );
  expect(withoutWriterStyle("| a |\n| ---: |\n| c |\n")).not.toBe(
    withoutWriterStyle("| a |\n| :---: |\n| c |\n")
  );
});

test("a delimiter row reads as the alignment the document service gives each column", () => {
  expect(
    delimiterAlignments("| a | b | c | d |\n| --- | :--- | ---: | :---: |\n| 1 | 2 | 3 | 4 |\n")
  ).toEqual([[null, "left", "right", "center"]]);
  expect(delimiterAlignments("| a |\n| --- |\n| --- |\n")).toEqual([[null]]);
  expect(delimiterAlignments("Intro end.\n")).toEqual([]);
});

test("the writer normaliser collapses escaped spaces and table gaps", () => {
  expect(withoutWriterStyle("&#x20;end\n")).toBe(withoutWriterStyle("&#32;end\n"));
  expect(withoutWriterStyle("| a |\n| --- |\n| b |\n\nTail\n")).toBe(
    withoutWriterStyle("| a |\n| --- |\n| b |\nTail\n")
  );
});

test("the writer normaliser still reports a wrong cell", () => {
  expect(withoutWriterStyle("| a  | b |\n| --- | --- |\n| c | d |\n")).not.toBe(
    withoutWriterStyle("| a | b |\n| --- | --- |\n| c | e |\n")
  );
  expect(withoutWriterStyle("| a b | c |\n")).not.toBe(withoutWriterStyle("| ab | c |\n"));
  expect(withoutWriterStyle("| x <br /> y |\n")).not.toBe(withoutWriterStyle("| x y |\n"));
});

test("the writer normaliser still reports a lost cell, a lost row and lost text", () => {
  expect(withoutWriterStyle("| a | b |  |\n")).not.toBe(withoutWriterStyle("| a | b |\n"));
  expect(withoutWriterStyle("| a |\n| --- |\n| b |\n| c |\n")).not.toBe(
    withoutWriterStyle("| a |\n| --- |\n| b |\n")
  );
  expect(withoutWriterStyle("Intro  end.\n")).toBe("Intro  end.\n");
  expect(withoutWriterStyle("Intro end.\n")).not.toBe(withoutWriterStyle("Introend.\n"));
});

test("the writer normaliser leaves a body cell reading --- and a cell's escaped pipe alone", () => {
  expect(withoutWriterStyle("| h |\n| --- |\n| --- |\n")).toBe("| h |\n| --- |\n| --- |\n");
  expect(withoutWriterStyle("| a \\| b  | c |\n")).toBe("| a \\| b | c |\n");
  expect(withoutWriterStyle("| a \\| b | c |\n")).not.toBe(withoutWriterStyle("| a | b | c |\n"));
});

const [firstCase] = pasteCases;

test("a seeded column carries the alignment its spec spells", async () => {
  if (firstCase === undefined) throw new Error("the matrix holds no cases");
  const { spec } = firstCase;
  expect(delimiterAlignments(spec)).toEqual([[null, null]]);
  await withMarksEditor(
    spec,
    ({ handle, view }) => {
      // The seed reaches the editor through the Y.Doc (`prosemirrorToYXmlFragment`), which stores
      // no `null` attribute, and the editor reads a cell that stores no alignment as aligned
      // nowhere, as the spec and the document service's parser do.
      expect(columnAlignments(view)).toEqual([[null, null]]);
      expect(withoutWriterStyle(handle.getMarkdown())).toBe(withoutWriterStyle(spec));
    },
    { blockSchema }
  );
});

async function runCase({
  clipboard,
  copyCells,
  hardBreaks,
  reading,
  rows,
  spec,
  stored,
  target,
}: PasteCase) {
  const engine =
    reading === undefined ? undefined : await createHeadlessProof({ blockSchema, blockId: null });
  return withMarksEditor(
    spec,
    ({ handle, view }) => {
      withDomGlobals(DOM_GLOBALS, () => {
        const pasted = copyCells === undefined ? clipboard : copyOfCells(view, copyCells);
        selectTarget(view, target);
        if (pasted !== undefined) withStyleSheetRules(() => pasteClipboard(view, pasted));
      });

      // What the stored markdown's delimiter row spells, column by column: a paste that lost or
      // reset a column's alignment names the column here, before the markdown comparison reads
      // the same loss as a changed delimiter row.
      expect(columnAlignments(view)).toEqual(delimiterAlignments(stored));
      const before = view.state.doc.toJSON();
      const written = handle.getMarkdown();
      expect(view.state.doc.toJSON()).toEqual(before);
      if (reading === undefined || engine === undefined) {
        expect(withoutWriterStyle(written)).toBe(withoutWriterStyle(stored));
      } else {
        const back = engine.parseMarkdown(written, "space", "refuse", false);
        expect(back.eq(documentFromJSON(engine.schema, reading))).toBe(true);
        expect(engine.serializeMarkdown(back)).toBe(written);
      }
      if (hardBreaks !== undefined) expect(hardBreakCount(view)).toBe(hardBreaks);
      if (rows !== undefined) expect(drawnRows(view)).toEqual(rows as string[][]);
    },
    { blockSchema }
  );
}

for (const pasteCase of pasteCases) {
  test(pasteCase.name, () => runCase(pasteCase));
}

test("the matrix moved out of the browser runs whole", () => {
  expect(pasteCases.length).toBe(114);
});
