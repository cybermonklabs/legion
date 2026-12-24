import { expect, setSystemTime, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yUndoPluginKey, yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import type * as Y from "yjs";
import type { CodeHighlighter, CodeToken } from "../src/code-highlighting";
import { BLOCK_ID_ATTR } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import { serverBlockSchema } from "./block-schema-fixture";
import { clipboardOfCells, pressKey, typeText, withMarksEditor } from "./marks-editor";
import {
  type Clipboard,
  DOM_GLOBALS,
  endOfText,
  pasteHtml,
  pastePlainText,
  placeCaret,
  tableRows,
  withDomGlobals,
} from "./paste";
import { LOCAL_UNDO, SHARED_UNDO, withTwoEditors } from "./two-editors";

interface TableFixture {
  name: string;
  markdown: string;
  loaded: number[];
  repaired: string[][];
}

const header = (...texts: string[]) => texts.map((text) => `table_header:${text}`);
const row = (...texts: string[]) => texts.map((text) => `table_cell:${text}`);

const ONE_MISSING_CELL: TableFixture = {
  loaded: [2, 2, 1, 2],
  markdown: "| h1 | h2 |\n| --- | --- |\n| a | b |\n| x |\n| c | d |\n",
  name: "a row missing one cell",
  repaired: [header("h1", "h2"), row("a", "b"), row("x", ""), row("c", "d")],
};

const TWO_ADJACENT_MISSING_CELLS: TableFixture = {
  loaded: [3, 3, 1, 3],
  markdown: "| h1 | h2 | h3 |\n| --- | --- | --- |\n| a | b | c |\n| x |\n| d | e | f |\n",
  name: "a row missing two adjacent cells",
  repaired: [header("h1", "h2", "h3"), row("a", "b", "c"), row("x", "", ""), row("d", "e", "f")],
};

const TWO_SHORT_ROWS: TableFixture = {
  loaded: [2, 2, 1, 1, 2],
  markdown: "| h1 | h2 |\n| --- | --- |\n| a | b |\n| x |\n| y |\n| c | d |\n",
  name: "two short rows one after the other",
  repaired: [header("h1", "h2"), row("a", "b"), row("x", ""), row("y", ""), row("c", "d")],
};

const TABLES: TableFixture[] = [ONE_MISSING_CELL, TWO_ADJACENT_MISSING_CELLS, TWO_SHORT_ROWS];

const SECOND_TABLE = "| p | q |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n| 5 | 6 |\n";
const SECOND_TABLE_ROWS = [header("p", "q"), row("1", "2"), row("3", "4"), row("5", "6")];

const PARAGRAPH = "After the tables.";

interface Target {
  name: string;
  inTheShortTable: boolean;
  text: string;
}

const TARGETS: Target[] = [
  { inTheShortTable: true, name: "with the caret in a full row of the table", text: "a" },
  { inTheShortTable: true, name: "with the caret in the short row", text: "x" },
  { inTheShortTable: false, name: "with the caret in the second table", text: "1" },
  { inTheShortTable: false, name: "with the caret after the tables", text: PARAGRAPH },
];

const EDITING = { access: "edit", blockSchema: serverBlockSchema } as const;

type NodeJson = {
  type: string;
  attrs?: Record<string, unknown>;
  content?: NodeJson[];
  marks?: unknown[];
  text?: string;
};

function withoutBlockIds(node: NodeJson): NodeJson {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
  return { ...node, attrs, content: node.content?.map(withoutBlockIds) };
}

function textOf(node: NodeJson): string {
  return node.text ?? (node.content ?? []).map(textOf).join("");
}

interface Blocks {
  editor: NodeJson[];
  yjsDocument: NodeJson[];
}

function blocksHeld(view: EditorView, ydoc: Y.Doc): Blocks {
  const blocksOf = (doc: ProseMirrorNode) =>
    withoutBlockIds(doc.toJSON() as NodeJson).content ?? [];
  const tree = yXmlFragmentToProseMirrorRootNode(
    ydoc.getXmlFragment("prosemirror"),
    view.state.schema
  );
  return { editor: blocksOf(view.state.doc), yjsDocument: blocksOf(tree) };
}

function cellsAndText({ editor, yjsDocument }: Blocks) {
  const read = (blocks: NodeJson[]) =>
    blocks.map((block) =>
      block.type === "table"
        ? (block.content ?? []).map((tableRow) =>
            (tableRow.content ?? []).map((cell) => `${cell.type}:${textOf(cell)}`)
          )
        : `${block.type}:${textOf(block)}`
    );
  return { editor: read(editor), yjsDocument: read(yjsDocument) };
}

function firstTable(doc: ProseMirrorNode): string[][] {
  const table = doc.firstChild;
  if (table?.type.spec.tableRole !== "table") throw new Error("the document opens with no table");
  return tableRows(table);
}

function tablesOf(doc: ProseMirrorNode): string[][][] {
  const tables: string[][][] = [];
  doc.forEach((block) => {
    if (block.type.spec.tableRole === "table") tables.push(tableRows(block));
  });
  return tables;
}

let copied: Required<Clipboard> | undefined;
async function theClipboard(): Promise<Required<Clipboard>> {
  copied ??= await clipboardOfCells(SECOND_TABLE, "1", "6");
  return copied;
}

function editTheTable(view: EditorView): void {
  const table = view.state.doc.firstChild;
  if (table === null) throw new Error("the document is empty");
  view.dispatch(view.state.tr.setNodeMarkup(0, undefined, table.attrs));
}

interface Run {
  beforeThePaste: Blocks;
  afterThePaste: Blocks;
}

async function paste(
  table: TableFixture,
  target: Target,
  clipboard: Required<Clipboard>,
  repaired: boolean
): Promise<Run> {
  let run: Run | undefined;
  await withMarksEditor(
    "",
    ({ handle, view, ydoc }) => {
      handle.setMarkdown(`${table.markdown}\n${SECOND_TABLE}\n${PARAGRAPH}\n`);
      expect(
        firstTable(view.state.doc).map((cells) => cells.length),
        "the load did not leave the table's short rows as written"
      ).toEqual(table.loaded);
      if (repaired) {
        editTheTable(view);
        expect(firstTable(view.state.doc), "the repair of the table").toEqual(table.repaired);
      }
      placeCaret(view, endOfText(view.state.doc, target.text));
      const beforeThePaste = blocksHeld(view, ydoc);
      withDomGlobals(DOM_GLOBALS, () => pasteHtml(view, clipboard.html, clipboard.text));
      run = { afterThePaste: blocksHeld(view, ydoc), beforeThePaste };
    },
    EDITING
  );
  if (run === undefined) throw new Error("the editor never ran the paste");
  return run;
}

for (const table of TABLES) {
  test(`${table.name}: the editor's repair puts each missing cell at the end of its row`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(`${table.markdown}\n${PARAGRAPH}\n`);
        expect(
          firstTable(view.state.doc).map((cells) => cells.length),
          "the load did not leave the table's short rows as written"
        ).toEqual(table.loaded);
        editTheTable(view);
        expect(firstTable(view.state.doc)).toEqual(table.repaired);
      },
      EDITING
    );
  });

  for (const target of TARGETS) {
    test(`${table.name}: a paste ${target.name} writes what the same paste writes into the repaired table`, async () => {
      const clipboard = await theClipboard();
      const unrepaired = await paste(table, target, clipboard, false);
      const repaired = await paste(table, target, clipboard, true);
      const written = ({ afterThePaste }: Run): Blocks =>
        target.inTheShortTable
          ? afterThePaste
          : {
              editor: afterThePaste.editor.slice(1),
              yjsDocument: afterThePaste.yjsDocument.slice(1),
            };
      const otherwise =
        "the paste into the table held with its short rows wrote otherwise than the same paste into the table repaired, in the editor or in the Yjs document";
      expect(cellsAndText(written(unrepaired)), otherwise).toEqual(cellsAndText(written(repaired)));
      expect(written(unrepaired), otherwise).toEqual(written(repaired));
      if (target.inTheShortTable) {
        expect(
          unrepaired.afterThePaste.editor.filter((block) => block.type === "table"),
          "the paste left another number of tables in the document"
        ).toHaveLength(2);
      } else {
        const { afterThePaste: after, beforeThePaste: before } = unrepaired;
        expect(
          { editor: after.editor[0], yjsDocument: after.yjsDocument[0] },
          "a paste outside the short-row table changed it"
        ).toEqual({ editor: before.editor[0], yjsDocument: before.yjsDocument[0] });
      }
    });
  }
}

const PASTE_HERE = "Paste the table here.";

test(`${TWO_SHORT_ROWS.name}, pasted as Markdown text above a full table: the repair puts each missing cell at the end of its row`, async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(`${PASTE_HERE}\n\n${SECOND_TABLE}`);
      placeCaret(view, endOfText(view.state.doc, PASTE_HERE));
      withDomGlobals(DOM_GLOBALS, () => pastePlainText(view, TWO_SHORT_ROWS.markdown));
      expect(tablesOf(view.state.doc)).toEqual([TWO_SHORT_ROWS.repaired, SECOND_TABLE_ROWS]);
    },
    EDITING
  );
});

test("two short rows that one transaction inserts above a full table's body rows: the repair puts each missing cell at the end of its row", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(`${SECOND_TABLE}\n${PARAGRAPH}\n`);
      const { schema } = view.state;
      const { paragraph, table_cell, table_row } = schema.nodes;
      const shortRow = (text: string) =>
        table_row.create(null, table_cell.create(null, paragraph.create(null, schema.text(text))));
      const headerRow = view.state.doc.firstChild?.firstChild;
      if (!headerRow) throw new Error("the document opens with no table");
      view.dispatch(view.state.tr.insert(1 + headerRow.nodeSize, [shortRow("x"), shortRow("y")]));
      expect(firstTable(view.state.doc)).toEqual([
        header("p", "q"),
        row("x", ""),
        row("y", ""),
        ...SECOND_TABLE_ROWS.slice(1),
      ]);
    },
    EDITING
  );
});

const CUT_TABLES: TableFixture[] = [
  {
    loaded: [2, 2],
    markdown: "Intro QQ\n\n| ZZNext | b |\n| --- | --- |\n| c | d |\n",
    name: "a deletion from the paragraph before a table into its first header cell: the repair puts the header row's missing cell at its start",
    repaired: [header("", "b"), row("c", "d")],
  },
  {
    loaded: [2, 2, 1],
    markdown: "Intro QQ\n\n| ZZNext | b |\n| --- | --- |\n| c | d |\n| e |\n",
    name: "the same deletion above a row the table held short: the repair puts the header row's missing cell at its start and the short row's at its end",
    repaired: [header("", "b"), row("c", "d"), row("e", "")],
  },
];

for (const cut of CUT_TABLES) {
  test(cut.name, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(cut.markdown);
        expect(
          tablesOf(view.state.doc).map((rows) => rows.map((cells) => cells.length)),
          "the load did not leave the table's rows as written"
        ).toEqual([cut.loaded]);
        const { doc } = view.state;
        const from = endOfText(doc, "Intro QQ") - "QQ".length;
        const to = endOfText(doc, "ZZNext") - "Next".length;
        view.dispatch(view.state.tr.setSelection(TextSelection.create(doc, from, to)));
        view.dispatch(view.state.tr.deleteSelection());
        expect(tablesOf(view.state.doc)).toEqual([cut.repaired]);
      },
      EDITING
    );
  });
}

test("a deletion from before the table into a body cell keeps D in its original column", async () => {
  await withMarksEditor(
    "Intro QQ\n\n| H1 | H2 |\n| --- | --- |\n| ZZC | D |\n| E | F |\n",
    ({ view }) => {
      const { doc } = view.state;
      const from = endOfText(doc, "Intro QQ") - "QQ".length;
      const to = endOfText(doc, "ZZC") - "C".length;
      view.dispatch(view.state.tr.delete(from, to));
      expect(tablesOf(view.state.doc)).toEqual([[header("", ""), row("", "D"), row("E", "F")]]);
    },
    EDITING
  );
});

test("the same deletion above a row the table held short: the cut body row keeps D in its column and the short row's missing cell goes at its end", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown("Intro QQ\n\n| H1 | H2 |\n| --- | --- |\n| ZZC | D |\n| E | F |\n| G |\n");
      expect(
        tablesOf(view.state.doc).map((rows) => rows.map((cells) => cells.length)),
        "the load did not leave the table's rows as written"
      ).toEqual([[2, 2, 2, 1]]);
      const { doc } = view.state;
      const from = endOfText(doc, "Intro QQ") - "QQ".length;
      const to = endOfText(doc, "ZZC") - "C".length;
      view.dispatch(view.state.tr.delete(from, to));
      expect(tablesOf(view.state.doc)).toEqual([
        [header("", ""), row("", "D"), row("E", "F"), row("G", "")],
      ]);
    },
    EDITING
  );
});

test("a short header row inserted whole keeps its first cell in column one", async () => {
  await withMarksEditor(
    "| H1 | H2 |\n| --- | --- |\n| A | B |\n",
    ({ view }) => {
      const oldHeader = view.state.doc.child(0).child(0);
      const replacement = oldHeader.copy(oldHeader.content.cut(0, oldHeader.child(0).nodeSize));
      view.dispatch(view.state.tr.replaceWith(1, 1 + oldHeader.nodeSize, replacement));
      expect(tablesOf(view.state.doc)).toEqual([[header("H1", ""), row("A", "B")]]);
    },
    EDITING
  );
});

interface PastedFixture {
  name: string;
  markdown: string;
  loaded: number[];
  caret: string;
  pasted: string[][];
  undone: string[][];
}

const PASTED_TABLES: PastedFixture[] = [
  {
    caret: "y",
    loaded: [3, 3, 1, 2, 3],
    markdown:
      "| h1 | h2 | h3 |\n| --- | --- | --- |\n| a | b | c |\n| x |\n| y | z |\n| d | e | f |\n",
    name: "a row missing two cells above a row missing one, pasted into with the caret in the second",
    pasted: [
      header("h1", "h2", "h3"),
      row("a", "b", "c"),
      row("x", "", ""),
      row("1", "2", ""),
      row("3", "4", "f"),
      row("5", "6", ""),
    ],
    undone: [
      header("h1", "h2", "h3"),
      row("a", "b", "c"),
      row("x", "", ""),
      row("y", "z", ""),
      row("d", "e", "f"),
    ],
  },
  {
    caret: "x",
    loaded: [2, 1, 1],
    markdown: "| h1 | h2 |\n| --- | --- |\n| x |\n| y |\n",
    name: "two rows missing one cell each, pasted into with the caret in the first",
    pasted: [header("h1", "h2"), row("1", "2"), row("3", "4"), row("5", "6")],
    undone: [header("h1", "h2"), row("x", ""), row("y", "")],
  },
];

const UNDO_MODES = [
  { name: "local Undo", options: LOCAL_UNDO, pause: false },
  {
    name: "local Undo and a pause between the Undo and the Redo",
    options: LOCAL_UNDO,
    pause: true,
  },
  { name: "shared Undo", options: SHARED_UNDO, pause: false },
  {
    name: "shared Undo and a pause between the Undo and the Redo",
    options: SHARED_UNDO,
    pause: true,
  },
] as const;

for (const table of PASTED_TABLES) {
  for (const mode of UNDO_MODES) {
    test(`${table.name}, with ${mode.name}: one Undo gives each cell back the column it held before the paste, and one Redo gives back the table the paste wrote`, async () => {
      const clipboard = await theClipboard();
      await withTwoEditors(
        "",
        async ({ alice, bob, bobHandle, sync }) => {
          bobHandle.setMarkdown(table.markdown);
          sync();
          expect(
            firstTable(alice.state.doc).map((cells) => cells.length),
            "the load did not leave the table's short rows as written"
          ).toEqual(table.loaded);
          alice.dom.focus();
          placeCaret(alice, endOfText(alice.state.doc, table.caret));
          withDomGlobals(DOM_GLOBALS, () => pasteHtml(alice, clipboard.html, clipboard.text));
          sync();
          expect(firstTable(alice.state.doc), "the paste").toEqual(table.pasted);
          expect(pressKey(alice, "Mod-z").defaultPrevented, "the Undo was not taken").toBe(true);
          sync();
          if (mode.pause) {
            await Promise.resolve();
            await endOfTask();
            sync();
            expect(
              firstTable(bob.state.doc),
              "the table the other editor reads from the Yjs document after the pause"
            ).toEqual(table.undone);
          }
          expect(firstTable(alice.state.doc), "one Undo of the paste").toEqual(table.undone);
          expect(pressKey(alice, "Mod-Shift-z").defaultPrevented, "the Redo was not taken").toBe(
            true
          );
          sync();
          expect(firstTable(alice.state.doc), "one Redo after the Undo").toEqual(table.pasted);
        },
        { ...mode.options, blockSchema: serverBlockSchema }
      );
    });
  }
}

interface Above {
  markdown: string;
  text: string;
  typed: string;
  type: string;
  language?: string;
}

const HEADING: Above = {
  markdown: "## Pasted below",
  text: "Pasted below",
  type: "heading",
  typed: " today",
};

const CODE: Above = {
  language: "js",
  markdown: "```js\nlet a = 1\n```",
  text: "let a = 1",
  type: "code_block",
  typed: "abc",
};

function firstLetterRed(text: string): CodeToken[] {
  return [{ from: 0, to: Math.min(1, text.length), style: "color: red" }];
}

const synchronousHighlighter: CodeHighlighter = (text, _language, draw) => {
  draw(firstLetterRed(text));
  return () => {};
};

function cachingHighlighter(): CodeHighlighter {
  const cache = new Map<string, readonly CodeToken[]>();
  return (text, language, draw) => {
    const key = `${language}\n${text}`;
    const hit = cache.get(key);
    if (hit !== undefined) {
      draw(hit);
      return () => {};
    }
    const timer = setTimeout(() => {
      const tokens = firstLetterRed(text);
      cache.set(key, tokens);
      draw(tokens);
    }, 0);
    return () => clearTimeout(timer);
  };
}

async function typeAboveTheTableAndPaste(
  above: Above,
  options: { highlightCode?: CodeHighlighter; waitForTheLoad?: boolean } = {}
): Promise<void> {
  const [table] = PASTED_TABLES;
  const clipboard = await theClipboard();
  await withTwoEditors(
    "",
    async ({ alice, aliceDoc, bob, bobDoc, bobHandle, sync }) => {
      const blocks = (view: EditorView, ydoc: Y.Doc) => cellsAndText(blocksHeld(view, ydoc)).editor;
      bobHandle.setMarkdown(`${above.markdown}\n\n${table.markdown}`);
      sync();
      expect(
        tablesOf(alice.state.doc).map((rows) => rows.map((cells) => cells.length)),
        "the load did not leave the table's short rows as written"
      ).toEqual([table.loaded]);
      const first = alice.state.doc.firstChild;
      expect(
        { language: first?.attrs.language, type: first?.type.name },
        "the document's first block"
      ).toEqual({ language: above.language, type: above.type });
      if (options.waitForTheLoad) {
        await Promise.resolve();
        await endOfTask();
        sync();
      }
      alice.dom.focus();
      placeCaret(alice, endOfText(alice.state.doc, above.text));
      setSystemTime(Date.now());
      try {
        typeText(alice, above.typed);
        placeCaret(alice, endOfText(alice.state.doc, table.caret));
        withDomGlobals(DOM_GLOBALS, () => pasteHtml(alice, clipboard.html, clipboard.text));
      } finally {
        setSystemTime();
      }
      sync();
      expect(
        yUndoPluginKey.getState(alice.state)?.undoManager.undoStack,
        "the typing and the paste in one Undo step"
      ).toHaveLength(1);
      const written = [`${above.type}:${above.text}${above.typed}`, table.pasted];
      expect(blocks(alice, aliceDoc), "the typing and the paste").toEqual(written);
      expect(pressKey(alice, "Mod-z").defaultPrevented, "the Undo was not taken").toBe(true);
      sync();
      const undone = [`${above.type}:${above.text}`, table.undone];
      expect(blocks(alice, aliceDoc), "one Undo of the typing and the paste").toEqual(undone);
      await Promise.resolve();
      await endOfTask();
      sync();
      expect(
        blocks(bob, bobDoc),
        "what the other editor reads from the Yjs document after the pause"
      ).toEqual(undone);
      expect(pressKey(alice, "Mod-Shift-z").defaultPrevented, "the Redo was not taken").toBe(true);
      sync();
      expect(blocks(alice, aliceDoc), "one Redo after the Undo").toEqual(written);
    },
    { ...SHARED_UNDO, blockSchema: serverBlockSchema, highlightCode: options.highlightCode }
  );
}

test("a table with short rows under a heading, typed into and then pasted into in one shared Undo step, with a pause between the Undo and the Redo: one Undo takes out the words and the paste, and one Redo gives back both", async () => {
  await typeAboveTheTableAndPaste(HEADING);
});

test("a table with short rows under a code block whose highlighter answers synchronously, typed into and then pasted into in one shared Undo step, with a pause between the Undo and the Redo: one Undo takes out the letters and the paste, and one Redo gives back both", async () => {
  await typeAboveTheTableAndPaste(CODE, { highlightCode: synchronousHighlighter });
});

test("a table with short rows under a code block whose highlighter answers a text it has drawn before synchronously and any other a timer later, typed into and then pasted into in one shared Undo step, with a pause between the Undo and the Redo: one Undo takes out the letters and the paste, and one Redo gives back both", async () => {
  await typeAboveTheTableAndPaste(CODE, {
    highlightCode: cachingHighlighter(),
    waitForTheLoad: true,
  });
});
