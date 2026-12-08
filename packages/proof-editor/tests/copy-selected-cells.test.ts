/**
 * A copy of a cell selection in a table that the editor holds with a short row carries the cells
 * it selects alone, as the same copy from the same table repaired does, and each paste of it
 * writes what the repaired table's paste writes (dispatch://LINUX-2763, R10, check
 * `c-copy-selected`, step 1).
 *
 * prosemirror-tables' `TableMap` holds a slot of the grid that no cell fills as `0`, the offset of
 * the table's first row, and `CellSelection.content()` read that `0` as the cell at offset 0: the
 * whole header row, copied in the missing cell's place. A paste then wrote `h1` and `h2` into
 * cells nobody selected. The repository's patch of prosemirror-tables reads such a slot as an
 * empty cell of its row's type, as `fixTables` fills it (`patches/prosemirror-tables@1.8.5.patch`
 * at the root, docs/upstream.md).
 *
 * Each row runs the real editor stack twice, each time with the document loaded by `setMarkdown`,
 * which keeps a short row as written, as a priority's description editor loads its text: once
 * holding the table unrepaired, and once after `fixTables` has repaired it. In each, it makes the
 * cell selection a drag makes, copies it through a real `copy` event, and pastes the clipboard
 * through the editor's own paste handling, with the caret in `a` of the same table, in `1` of a
 * second table, or at the end of the paragraph after both tables.
 */

import { expect, spyOn, test } from "bun:test";
import type { Node as ProseMirrorNode, ResolvedPos, Slice } from "@milkdown/kit/prose/model";
import { CellSelection, cellAround, fixTables, tableEditingKey } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import type * as Y from "yjs";
import { BLOCK_ID_ATTR } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";
import { type Clipboard, pasteHtml, placeCaret, withDomGlobals } from "./paste";

/** A table whose short row the editor holds unrepaired once `setMarkdown` has loaded it. */
interface ShortRowTable {
  name: string;
  markdown: string;
  /** The cells each row holds as loaded, and once `fixTables` has repaired it. */
  drawn: { unrepaired: number[]; repaired: number[] };
}

// Go's parse pads a short row, so no stored document holds either table below; a priority's
// description editor loads its text with `setMarkdown`, which keeps the row as written, unrepaired
// until a first edit of the table (`draw`, in
// `packages/dispatch/web/src/features/priorities/PriorityDescription.tsx`).

/** T2: the short row `| x |` stands right under the header row, so its missing slot is the one
 *  under `h2`: a drag down that column selects `h2` and spans the slot, so an `h1` in its copy is
 *  a cell it did not select, and a drag from `x` to `b` spans the slot selecting no header cell. */
const T2: ShortRowTable = {
  drawn: { repaired: [2, 2, 2], unrepaired: [2, 1, 2] },
  markdown: "| h1 | h2 |\n| --- | --- |\n| x |\n| a | b |\n",
  name: "T2",
};

/** T3: the short row `| x |` stands between two full body rows, so a drag from a body cell above
 *  it to one below it spans its missing slot while selecting no header cell at all: any `h1` or
 *  `h2` in the copy is a cell the drag did not select. */
const T3: ShortRowTable = {
  drawn: { repaired: [2, 2, 2, 2], unrepaired: [2, 2, 1, 2] },
  markdown: "| h1 | h2 |\n| --- | --- |\n| a | b |\n| x |\n| c | d |\n",
  name: "T3",
};

/** The second table of the document, whose cell `1` one paste lands in. */
const SECOND_TABLE = "| p | q |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n| 5 | 6 |\n";

/** The paragraph after both tables, at whose end one paste lands. */
const PARAGRAPH = "After the tables.";

/** A drag from the cell holding `from` to the cell holding `to`, and the cells its copy carries:
 *  each row of the repaired table's rectangle, each cell as its type and its text. */
interface Drag {
  table: ShortRowTable;
  from: string;
  to: string;
  copies: string[][];
}

const DRAGS: Drag[] = [
  {
    copies: [["table_header:h2"], ["table_cell:"], ["table_cell:b"]],
    from: "h2",
    table: T2,
    to: "b",
  },
  {
    copies: [
      ["table_cell:x", "table_cell:"],
      ["table_cell:a", "table_cell:b"],
    ],
    from: "x",
    table: T2,
    to: "b",
  },
  {
    copies: [["table_cell:b"], ["table_cell:"], ["table_cell:d"]],
    from: "b",
    table: T3,
    to: "d",
  },
  {
    copies: [
      ["table_cell:a", "table_cell:b"],
      ["table_cell:x", "table_cell:"],
      ["table_cell:c", "table_cell:d"],
    ],
    from: "a",
    table: T3,
    to: "d",
  },
];

/** Where a paste puts the caret, and whether that is in the table the copy came from. */
interface Target {
  name: string;
  inTheCopiedTable: boolean;
  caret(doc: ProseMirrorNode): number;
}

const TARGETS: Target[] = [
  {
    caret: (doc) => endOfText(doc, "a"),
    inTheCopiedTable: true,
    name: "with the caret in a of the same table",
  },
  {
    caret: (doc) => endOfText(doc, "1"),
    inTheCopiedTable: false,
    name: "with the caret in 1 of the second table",
  },
  {
    caret: (doc) => endOfText(doc, PARAGRAPH),
    inTheCopiedTable: false,
    name: "with the caret at the end of the paragraph after both tables",
  },
];

/** The names a copy and a paste of a table reach: `HTMLElement` for the DOM round trip of a
 *  table, and `CSSStyleRule` for prosemirror-view's walk of `document.styleSheets` as it reads
 *  clipboard HTML (tests/paste-matrix.test.ts). */
const DOM_GLOBALS = ["HTMLElement", "CSSStyleRule"] as const;

const EDITING = { access: "edit", blockSchema: serverBlockSchema } as const;

type NodeJson = {
  type: string;
  attrs?: Record<string, unknown>;
  content?: NodeJson[];
  marks?: unknown[];
  text?: string;
};

/** `node` as JSON without the block ids, which each load mints afresh. */
function withoutBlockIds(node: NodeJson): NodeJson {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
  return { ...node, attrs, content: node.content?.map(withoutBlockIds) };
}

/** The text of `node` and of everything inside it. */
function textOf(node: NodeJson): string {
  return node.text ?? (node.content ?? []).map(textOf).join("");
}

/** `blocks` as a failure reads them: each table as its rows, each cell as its type and its text,
 *  and any other block as its type and its text. */
function cellsAndText({ editor, yjsDocument }: Blocks) {
  const read = (blocks: NodeJson[]) =>
    blocks.map((block) =>
      block.type === "table"
        ? (block.content ?? []).map((row) =>
            (row.content ?? []).map((cell) => `${cell.type}:${textOf(cell)}`)
          )
        : `${block.type}:${textOf(block)}`
    );
  return { editor: read(editor), yjsDocument: read(yjsDocument) };
}

/** The blocks the editor holds and those the Yjs document holds, which y-prosemirror reads into
 *  a tree as its binding does. A run's two are compared each with its own in the other run, never
 *  with each other: an attribute the editor holds as null, such as a cell's `alignment`, is no
 *  attribute in the Yjs document, which reads back as the schema's default. */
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

/** The number of cells each row of `doc`'s first table holds. */
function cellsPerRow(doc: ProseMirrorNode): number[] {
  const table = doc.firstChild;
  if (table?.type.spec.tableRole !== "table") throw new Error("the document opens with no table");
  const counts: number[] = [];
  table.forEach((row) => {
    counts.push(row.childCount);
  });
  return counts;
}

/** The position at the end of the one text node of `doc` that reads `text` whole. */
function endOfText(doc: ProseMirrorNode, text: string): number {
  const ends: number[] = [];
  doc.descendants((node, pos) => {
    if (node.isText && node.text === text) ends.push(pos + text.length);
    return true;
  });
  if (ends.length !== 1) {
    throw new Error(`the document holds ${ends.length} text nodes reading ${JSON.stringify(text)}`);
  }
  return ends[0];
}

/** The position before the cell holding `text`, resolved. */
function cellHolding(doc: ProseMirrorNode, text: string): ResolvedPos {
  const $cell = cellAround(doc.resolve(endOfText(doc, text)));
  if ($cell === null) throw new Error(`"${text}" stands in no cell`);
  return $cell;
}

/** Drags from the cell holding `from` to the cell holding `to` as prosemirror-tables'
 *  `handleMouseDown` takes a drag: once the pointer leaves the first cell, its `setCellSelection`
 *  dispatches the cell selection from the cell under the press to the cell under the pointer,
 *  with the press's cell under `tableEditingKey`, and the release (`stop`) dispatches that key's
 *  -1. happy-dom lays nothing out, so no pointer finds a cell (`cellUnderMouse` reads
 *  `posAtCoords`), and the two cells are named instead. */
function dragAcross(view: EditorView, from: string, to: string): void {
  const $anchor = cellHolding(view.state.doc, from);
  view.dispatch(
    view.state.tr
      .setSelection(new CellSelection($anchor, cellHolding(view.state.doc, to)))
      .setMeta(tableEditingKey, $anchor.pos)
  );
  view.dispatch(view.state.tr.setMeta(tableEditingKey, -1));
}

/** Each row of `slice`, each cell as its type and its text: a row that holds a row in a cell's
 *  place reads as that row's type and its text. */
function cellsOf(slice: Slice): string[][] {
  const rows: string[][] = [];
  slice.content.forEach((row) => {
    rows.push(row.children.map((cell) => `${cell.type.name}:${cell.textContent}`));
  });
  return rows;
}

/** What a copy carried: the cells of the slice prosemirror-view's copy handler took from the
 *  selection, and the clipboard it wrote. The cells are read by type and text, not as the whole
 *  slice: the repaired table's empty cell has its column's alignment, which Milkdown's
 *  `keepTableAlignPlugin` gives a cell after `fixTables` adds it, and the copy's empty cell the
 *  schema's default, and the clipboard HTML writes both as `left` (`data-proof-text-align`). */
interface Copied {
  cells: string[][];
  clipboard: Required<Clipboard>;
}

/**
 * Copies the editor's selection as a browser's copy does: a real `copy` event on the editor's own
 * DOM, which prosemirror-view's copy handler answers by taking the selection's slice
 * (`CellSelection.content()`, watched here) and writing its clipboard serialization into the
 * event's `DataTransfer`.
 */
function copySelection(view: EditorView): Copied {
  const content = spyOn(CellSelection.prototype, "content");
  try {
    const clipboardData = new window.DataTransfer();
    view.dom.dispatchEvent(
      new window.ClipboardEvent("copy", { bubbles: true, cancelable: true, clipboardData })
    );
    const taken = content.mock.results.map((result) => result.value as Slice);
    if (taken.length !== 1) {
      throw new Error(`the copy took the cell selection's slice ${taken.length} times, not once`);
    }
    const [slice] = taken;
    return {
      cells: cellsOf(slice),
      clipboard: {
        html: clipboardData.getData("text/html"),
        text: clipboardData.getData("text/plain"),
      },
    };
  } finally {
    content.mockRestore();
  }
}

/** What one copy and paste did in one editor. */
interface Run {
  copied: Copied;
  /** The Yjs updates the drag and the copy wrote, neither of them an edit. */
  writtenByTheDragAndTheCopy: number;
  /** What the editor and the Yjs document held right before the paste and right after it. */
  beforeThePaste: Blocks;
  afterThePaste: Blocks;
}

/**
 * Loads `drag`'s table and the blocks after it with `setMarkdown`, repairs the table with
 * `fixTables` where `repaired` is set, makes the drag's cell selection, copies it, and pastes the
 * clipboard as prosemirror-view's `doPaste` does (`pasteHtml`), with the caret where `target`
 * puts it.
 */
async function copyAndPaste(drag: Drag, target: Target, repaired: boolean): Promise<Run> {
  let run: Run | undefined;
  await withMarksEditor(
    "",
    ({ handle, view, ydoc }) => {
      // The copied table first, then the second table, then the paragraph.
      handle.setMarkdown(`${drag.table.markdown}\n${SECOND_TABLE}\n${PARAGRAPH}\n`);
      expect(
        cellsPerRow(view.state.doc),
        "the load did not leave the table's short row as written"
      ).toEqual(drag.table.drawn.unrepaired);
      if (repaired) {
        const repair = fixTables(view.state);
        if (repair === undefined) throw new Error("fixTables found nothing to repair");
        view.dispatch(repair);
        expect(cellsPerRow(view.state.doc), "fixTables left the short row short").toEqual(
          drag.table.drawn.repaired
        );
      }
      let updates = 0;
      ydoc.on("update", () => {
        updates += 1;
      });

      dragAcross(view, drag.from, drag.to);
      const copied = withDomGlobals(DOM_GLOBALS, () => copySelection(view));
      const writtenByTheDragAndTheCopy = updates;

      placeCaret(view, target.caret(view.state.doc));
      const beforeThePaste = blocksHeld(view, ydoc);
      withDomGlobals(DOM_GLOBALS, () =>
        pasteHtml(view, copied.clipboard.html, copied.clipboard.text)
      );
      run = {
        afterThePaste: blocksHeld(view, ydoc),
        beforeThePaste,
        copied,
        writtenByTheDragAndTheCopy,
      };
    },
    EDITING
  );
  if (run === undefined) throw new Error("the editor never ran the copy and paste");
  return run;
}

/** What a paste wrote: every block where it landed in the copied table, and every block but the
 *  copied table, the document's first, where it landed elsewhere. */
function whatThePasteWrote(target: Target, { afterThePaste }: Run): Blocks {
  const written = (blocks: NodeJson[]) => (target.inTheCopiedTable ? blocks : blocks.slice(1));
  return {
    editor: written(afterThePaste.editor),
    yjsDocument: written(afterThePaste.yjsDocument),
  };
}

for (const drag of DRAGS) {
  const { copies, from, table, to } = drag;
  const dragName = `${table.name}, a drag from ${from} to ${to}`;
  const selectedTexts = new Set(copies.flat().map((cell) => cell.slice(cell.indexOf(":") + 1)));
  const unselectedHeaders = ["h1", "h2"].filter((header) => !selectedTexts.has(header));

  test(`${dragName}: the copy carries the selected cells alone, as the repaired table's copy does, and writes nothing`, async () => {
    // One editor at a time, since each puts its happy-dom window on `globalThis` while it runs;
    // the copy is read off the runs of the first paste.
    const unrepaired = await copyAndPaste(drag, TARGETS[0], false);
    const repaired = await copyAndPaste(drag, TARGETS[0], true);
    expect(repaired.copied.cells, "the repaired table's copy carries other cells").toEqual(copies);
    expect(
      {
        cells: unrepaired.copied.cells,
        text: unrepaired.copied.clipboard.text,
        writtenByTheDragAndTheCopy: unrepaired.writtenByTheDragAndTheCopy,
      },
      "the copy of the table held with its short row carried a cell the drag did not select, or otherwise than the repaired table's copy, or the drag or the copy wrote to the Yjs document"
    ).toEqual({
      cells: copies,
      text: repaired.copied.clipboard.text,
      writtenByTheDragAndTheCopy: 0,
    });
    for (const header of unselectedHeaders) {
      expect(
        unrepaired.copied.clipboard.text,
        `the clipboard text holds ${header}, which the drag did not select`
      ).not.toContain(header);
      expect(
        unrepaired.copied.clipboard.html,
        `the clipboard HTML holds ${header}, which the drag did not select`
      ).not.toContain(`>${header}<`);
    }
  });

  for (const target of TARGETS) {
    test(`${dragName}: its paste ${target.name} writes what the repaired table's paste writes, in the editor and in the Yjs document`, async () => {
      const unrepaired = await copyAndPaste(drag, target, false);
      const repaired = await copyAndPaste(drag, target, true);
      const written = whatThePasteWrote(target, unrepaired);
      const writtenRepaired = whatThePasteWrote(target, repaired);
      const otherwise =
        "the paste of the copy from the table held with its short row wrote otherwise than the same paste from the table repaired, in the editor or in the Yjs document";
      // By cells and text first, so that a failure shows the grid each paste left.
      expect(cellsAndText(written), otherwise).toEqual(cellsAndText(writtenRepaired));
      expect(written, otherwise).toEqual(writtenRepaired);
      if (!target.inTheCopiedTable) {
        const { afterThePaste: after, beforeThePaste: before } = unrepaired;
        expect(
          { editor: after.editor[0], yjsDocument: after.yjsDocument[0] },
          "a paste outside the copied table, the document's first block, changed it"
        ).toEqual({ editor: before.editor[0], yjsDocument: before.yjsDocument[0] });
      }
    });
  }
}
