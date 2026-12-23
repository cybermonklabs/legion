import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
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

function domWindow(): Record<string, unknown> {
  return (globalThis as unknown as { window: Record<string, unknown> }).window;
}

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

function hardBreakCount(view: EditorView): number {
  let breaks = 0;
  view.state.doc.descendants((node) => {
    if (node.type.name === "hardbreak") breaks += 1;
    return true;
  });
  return breaks;
}

const EDITOR_ESCAPED_SPACE = /&#x20;/gi;

const EDITOR_BULLET = /^(\s*)\* /;

const DIRECTIVE_LINE = /^:::.*$/;

const BARE_ATTRIBUTE = /(?<=[\s{])([A-Za-z_][\w-]*)(?=[\s}])/g;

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
      read.push(
        line
          .replaceAll(EDITOR_ESCAPED_SPACE, "&#32;")
          .replace(EDITOR_BULLET, "$1- ")
          .replace(DIRECTIVE_LINE, (directive) => directive.replaceAll(BARE_ATTRIBUTE, '$1=""'))
      );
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

function columnAlignments(view: EditorView): ColumnAlignment[][] {
  const tables: ColumnAlignment[][] = [];
  view.state.doc.descendants((node) => {
    if (node.type.name !== "table_header_row") return true;
    tables.push(node.children.map((cell) => columnAlignmentOf(cell.attrs.alignment)));
    return false;
  });
  return tables;
}

test("the writer normaliser reports a column the two writers align differently", () => {
  expect(withoutWriterStyle("| a | b |\n| :---------- | --- |\n| c | d |\n")).not.toBe(
    withoutWriterStyle("| a | b |\n| --- | --- |\n| c | d |\n")
  );
  expect(withoutWriterStyle("| a |\n| ---: |\n| c |\n")).not.toBe(
    withoutWriterStyle("| a |\n| :---: |\n| c |\n")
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
      expect(columnAlignments(view)).toEqual([[null, null]]);
      expect(withoutWriterStyle(handle.getMarkdown())).toBe(withoutWriterStyle(spec));
    },
    { blockSchema }
  );
});

function runCase({ clipboard, copyCells, hardBreaks, rows, spec, stored, target }: PasteCase) {
  return withMarksEditor(
    spec,
    ({ handle, view }) => {
      withDomGlobals(DOM_GLOBALS, () => {
        const pasted = copyCells === undefined ? clipboard : copyOfCells(view, copyCells);
        selectTarget(view, target);
        if (pasted !== undefined) withStyleSheetRules(() => pasteClipboard(view, pasted));
      });

      expect(columnAlignments(view)).toEqual(delimiterAlignments(stored));
      expect(withoutWriterStyle(handle.getMarkdown())).toBe(withoutWriterStyle(stored));
      if (hardBreaks !== undefined) expect(hardBreakCount(view)).toBe(hardBreaks);
      if (rows !== undefined) expect(drawnRows(view)).toEqual(rows as string[][]);
    },
    { blockSchema }
  );
}

for (const pasteCase of pasteCases) {
  test(pasteCase.name, () => runCase(pasteCase));
}
