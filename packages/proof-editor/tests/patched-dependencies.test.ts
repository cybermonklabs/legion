/**
 * The dependency patches the root `package.json` names (`patchedDependencies`). Each one Bun
 * applies only to the version its key names, so a key whose version the lockfile no longer
 * resolves is a patch that applies to nothing, silently. And each patch of the editor or of its
 * markdown parsers changes behaviour this package relies on, so `docs/upstream.md` lists it with
 * the test file whose rows fail without it: a patch no row holds can be lost at the next upgrade
 * and nothing reports it. The table rows exercise the two table patches:
 * `@milkdown/preset-gfm`'s cell alignment and pasted-table width, and `prosemirror-tables`' cell
 * selection across a missing slot and repair of an empty row. `tests/copy-selected-cells.test.ts`
 * holds `prosemirror-tables`' copy of a missing slot as an empty cell.
 */

import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { baseKeymap } from "@milkdown/kit/prose/commands";
import {
  closeHistory,
  history,
  isHistoryTransaction,
  redo,
  undo,
} from "@milkdown/kit/prose/history";
import { keymap } from "@milkdown/kit/prose/keymap";
import { DOMParser, DOMSerializer, Schema } from "@milkdown/kit/prose/model";
import { EditorState, Plugin, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import { CellSelection, fixTables } from "@milkdown/kit/prose/tables";
import { EditorView } from "@milkdown/kit/prose/view";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";
import { withMarksEditor } from "./marks-editor";
import { cellAlignments, pasteHtml, placeCaret, tableRows, withHTMLElementGlobal } from "./paste";

// Resolved from this file, never from `process.cwd()`: the suite runs from the package root, and
// CI may run it from anywhere else.
const packageDir = join(import.meta.dir, "..");
const repoRoot = join(packageDir, "..", "..");

/** The packages whose patches change neither the editor nor its parsers. */
const NON_EDITOR_PACKAGES = ["nats", "playwright", "@assistant-ui/react", "@biomejs/biome"];

function patchKeys(): string[] {
  const manifest = JSON.parse(readFileSync(join(repoRoot, "package.json"), "utf8")) as {
    patchedDependencies?: Record<string, string>;
  };
  const keys = Object.keys(manifest.patchedDependencies ?? {}).sort();
  if (keys.length === 0) {
    throw new Error("UNKNOWN: the root package.json names no patchedDependencies, so none is held");
  }
  return keys;
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/**
 * The table rows and bullets of a Markdown page, each as one string: a line starting with `|`,
 * or a list item with the indented lines that continue it.
 */
function rowsAndBullets(markdown: string): string[] {
  const units: string[] = [];
  let bullet: string[] | undefined;
  for (const line of markdown.split("\n")) {
    if (/^\s*([-*+]|\d+\.)\s/.test(line)) {
      bullet = [line];
      units.push("");
    } else if (bullet !== undefined && /^\s+\S/.test(line)) {
      bullet.push(line);
    } else {
      bullet = undefined;
      if (line.startsWith("|")) units.push(line);
      continue;
    }
    units[units.length - 1] = bullet.join("\n");
  }
  return units;
}

test("every patchedDependencies key in root package.json resolves in bun.lock packages", () => {
  const keys = patchKeys();
  const lock = Bun.JSONC.parse(readFileSync(join(repoRoot, "bun.lock"), "utf8")) as {
    packages: Record<string, unknown[]>;
  };
  const resolved = new Set(Object.values(lock.packages).map((entry) => entry[0]));
  const missing = keys.filter((key) => !resolved.has(key));
  expect(
    missing,
    `bun.lock's packages resolve no version these patchedDependencies keys name, so Bun applies their patches to nothing`
  ).toEqual([]);
});

test("every editor and parser patch in root package.json is listed in docs/upstream.md with named test rows", () => {
  // A key is `name@version`; the name of a scoped package holds an `@` of its own.
  const keys = patchKeys().filter(
    (key) => !NON_EDITOR_PACKAGES.includes(key.slice(0, key.lastIndexOf("@")))
  );
  const units = rowsAndBullets(readFileSync(join(packageDir, "docs", "upstream.md"), "utf8"));
  const problems: string[] = [];
  for (const key of keys) {
    const named = new RegExp(`(?<![\\w@/.-])${escapeRegExp(key)}(?![\\w-]|\\.\\d)`);
    const listing = units.filter((unit) => named.test(unit));
    if (listing.length === 0) {
      problems.push(`${key}: no table row or bullet of docs/upstream.md names it`);
      continue;
    }
    const paths = [
      ...new Set(
        listing.flatMap((unit) =>
          [...unit.matchAll(/(?<![\w./-])((?:src\/)?tests\/[\w./-]+?\.test\.ts)/g)].map(
            (match) => match[1]
          )
        )
      ),
    ];
    if (paths.length === 0) {
      problems.push(`${key}: the docs/upstream.md row naming it names no tests/….test.ts file`);
    }
    for (const path of paths.filter((path) => !existsSync(join(packageDir, path)))) {
      problems.push(`${key}: docs/upstream.md names ${path}, which does not exist`);
    }
  }
  expect(
    problems,
    `docs/upstream.md does not name the rows that hold ${problems.length} editor and parser patches`
  ).toEqual([]);
});

test("@milkdown/preset-gfm alignment uses data-proof-text-align without inline style and round-trips through DOMParser", async () => {
  const { parseMarkdown, schema } = await createHeadlessProof();
  const doc = parseMarkdown("| a | b | c |\n| ---: | --- | :--- |\n| d | e | f |\n");
  await withDomWindow((window) =>
    withHTMLElementGlobal(() => {
      const document = window.document as unknown as Document;
      const drawn = document.createElement("div");
      drawn.appendChild(
        DOMSerializer.fromSchema(schema).serializeFragment(doc.content, { document })
      );
      // An inline style is what a strict style-src policy refuses, so the alignment is a data
      // attribute the stylesheet reads. A column that aligns nowhere (`---`) holds `null`, as the
      // preset's own Markdown parser reads it, and is drawn with neither.
      const headers = [...drawn.querySelectorAll("th")].map((header) => ({
        align: header.getAttribute("data-proof-text-align"),
        style: header.getAttribute("style"),
      }));
      expect(headers).toEqual([
        { align: "right", style: null },
        { align: null, style: null },
        { align: "left", style: null },
      ]);

      // Read back by the editor's parser, a header cell drawn with neither holds "none", the
      // schema's default for a cell that aligns nowhere.
      const parser = DOMParser.fromSchema(schema);
      expect(cellAlignments(parser.parse(drawn))[0]?.[0]).toEqual(["right", "none", "left"]);

      // Another page's `text-align` is read as the cell's alignment where it is one the editor
      // draws, and any other value, of the style or of the data attribute, as "none".
      const foreign = document.createElement("div");
      foreign.innerHTML =
        '<table><tr><th style="text-align: center">a</th><th style="text-align: justify">b</th>' +
        '<th style="text-align: start">c</th><th data-proof-text-align="-webkit-center">d</th>' +
        '<th data-proof-text-align="none">e</th></tr><tr><td>f</td></tr></table>';
      expect(cellAlignments(parser.parse(foreign))[0]?.[0]).toEqual([
        "center",
        "none",
        "none",
        "none",
        "none",
      ]);
    })
  );
});

test("@milkdown/preset-gfm tablePasteRule preserves a pasted table whose last row is empty", async () => {
  await withMarksEditor("Intro end.\n", ({ view }) => {
    placeCaret(view, 1 + "Intro".length);
    withHTMLElementGlobal(() =>
      pasteHtml(view, "<table><tr><th>a</th><th>b</th></tr><tr></tr></table>", "a\tb")
    );

    // Counted in the last row, the empty one, the table has no columns, and the paste rule puts an
    // empty paragraph in its place.
    expect(tableRows(view.state.doc)[0]).toEqual(["table_header:a", "table_header:b"]);
  });
});

test("prosemirror-tables fixTables fills an empty table_header_row with table_header nodes in one pass", async () => {
  const { schema } = await createHeadlessProof();
  const { paragraph, table, table_cell, table_header_row, table_row } = schema.nodes;
  const cell = (text: string) => table_cell.create(null, paragraph.create(null, schema.text(text)));
  const state = EditorState.create({
    schema,
    doc: schema.topNodeType.create(
      null,
      table.create(null, [
        table_header_row.create(),
        table_row.create(null, [cell("a"), cell("b")]),
      ])
    ),
  });

  // One call, never the plugin's appendTransaction: without the patch, the body cells it puts in
  // the header row are fitted into a row of their own, the header row stays empty, and the plugin
  // calls it again, forever (tests/paste-matrix-cases.ts).
  let fixed: Transaction | undefined;
  expect(() => {
    fixed = fixTables(state);
  }).not.toThrow();
  expect(tableRows((fixed ? state.apply(fixed) : state).doc)).toEqual([
    ["table_header:", "table_header:"],
    ["table_cell:a", "table_cell:b"],
  ]);
});

test("prosemirror-tables cellsInRect skips a slot no cell fills, so a cell selection across a short row holds no row as a cell", async () => {
  // The headless engine reads the short row `| x |` as its one cell, so the grid's slot after `x`,
  // between `h2` and `b`, is no cell's, and the table's map holds it as 0.
  const { parseMarkdown } = await createHeadlessProof();
  const doc = parseMarkdown("| h1 | h2 |\n| --- | --- |\n| x |\n| a | b |\n");
  const cellBefore = (text: string) => {
    let at: number | undefined;
    doc.descendants((node, pos) => {
      const isCell = node.type.name === "table_cell" || node.type.name === "table_header";
      if (at === undefined && isCell && node.textContent === text) at = pos;
      return at === undefined;
    });
    if (at === undefined) throw new Error(`the table holds no cell ${text}`);
    return doc.resolve(at);
  };

  // The cell selection a drag from `h2` to `b` makes: the rectangle of the second column.
  const selection = new CellSelection(cellBefore("h2"), cellBefore("b"));
  const cells: string[] = [];
  selection.forEachCell((cell) => {
    cells.push(`${cell.type.name}:${cell.textContent}`);
  });
  // Without the patch the 0 reads as the cell at offset 0, which is the header row: `h1h2`.
  expect(cells).toEqual(["table_header:h2", "table_cell:b"]);
});

test("prosemirror-view editHandlers.keydown reads a caret move the page has not reported before Backspace at a paragraph's start", async () => {
  const { schema } = await createHeadlessProof();
  const abcdef = () => schema.node("paragraph", null, schema.text("abcdef"));
  // Paragraph 1 spans 8 positions, its six characters and its two ends.
  const secondStart = 9;
  await withDomWindow((window) => {
    const mount = window.document.body.appendChild(window.document.createElement("div"));
    const view = new EditorView(mount as unknown as HTMLElement, {
      state: EditorState.create({
        doc: schema.node("doc", null, [abcdef(), abcdef()]),
        plugins: [keymap(baseKeymap)],
      }),
    });
    try {
      view.focus();
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, secondStart)));
      // The browser moves the caret before paragraph 2's `f`, as five ArrowRight do, and reports
      // the move later: a capturing listener holds its `selectionchange` back from ProseMirror's.
      window.addEventListener("selectionchange", (event) => event.stopImmediatePropagation(), true);
      const { node, offset } = view.domAtPos(secondStart + 5);
      view.dom.ownerDocument.getSelection()?.collapse(node, offset);
      view.dom.dispatchEvent(
        new window.KeyboardEvent("keydown", {
          bubbles: true,
          cancelable: true,
          key: "Backspace",
          keyCode: 8,
        }) as unknown as Event
      );

      // Without the patch ProseMirror's caret stays at paragraph 2's start, where the base
      // keymap's Backspace joins the two paragraphs.
      expect(view.state.doc.childCount, "Backspace joined the two paragraphs").toBe(2);
      expect(view.state.selection.head, "ProseMirror's caret is not the page's").toBe(
        secondStart + 5
      );
    } finally {
      view.destroy();
    }
  });
});

for (const historyPreserveItems of [false, true]) {
  for (const direction of ["undo", "redo"] as const) {
    test(`prosemirror-history maps appended ${direction} corrections for remaining events (preserve=${historyPreserveItems})`, () => {
      const schema = new Schema({
        nodes: {
          doc: { content: "paragraph+" },
          paragraph: { content: "text*" },
          text: {},
        },
      });
      const doc = schema.node("doc", null, [schema.node("paragraph", null, schema.text("Base"))]);
      let normalize = direction === "undo";
      const normalizer = new Plugin({
        historyPreserveItems,
        appendTransaction(transactions, _before, after) {
          if (
            normalize &&
            transactions.some(isHistoryTransaction) &&
            after.doc.textContent.startsWith("Base")
          ) {
            return after.tr.delete(1, 3);
          }
          return undefined;
        },
      });
      let state = EditorState.create({
        schema,
        doc,
        selection: TextSelection.create(doc, 5),
        plugins: [history(), normalizer],
      });
      const dispatch = (transaction: Transaction) => {
        state = state.applyTransaction(transaction).state;
      };
      dispatch(state.tr.insertText("F"));
      dispatch(closeHistory(state.tr));
      dispatch(state.tr.insertText("E"));
      if (direction === "redo") {
        expect(undo(state, dispatch)).toBe(true);
        expect(undo(state, dispatch)).toBe(true);
        expect(state.doc.textContent).toBe("Base");
        normalize = true;
      }
      const commands =
        direction === "undo"
          ? ([
              [undo, "seF"],
              [undo, "se"],
              [redo, "seF"],
              [redo, "seFE"],
            ] as const)
          : ([
              [redo, "seF"],
              [redo, "seFE"],
            ] as const);
      for (const [command, text] of commands) {
        expect(command(state, dispatch)).toBe(true);
        expect(state.doc.textContent).toBe(text);
        expect(state.selection.toJSON()).toEqual({
          type: "text",
          anchor: text.length + 1,
          head: text.length + 1,
        });
      }
    });
  }
}
