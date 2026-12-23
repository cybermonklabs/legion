import { expect, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { EditorState, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import { selectedRect, TableMap } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { blockIdOf } from "../src/lib-headless";
import {
  insertTable,
  runTableAction,
  tableFitsAt,
  tableItems,
  tableItemTransaction,
} from "../src/table-commands";
import { serverBlockSchema as blockSchema } from "./block-schema-fixture";
import { readerBlockSchema } from "./content-shapes-fixture";
import { withMarksEditor } from "./marks-editor";
import {
  documentTable,
  placeInCell,
  TABLE_ACTIONS,
  TABLE_DOCUMENT,
  tableContext,
} from "./table-actions";

function cells(table: Node) {
  return table.children.map((row) =>
    row.children.map((cell) => ({
      alignment: cell.attrs.alignment,
      content: cell.content.toJSON(),
    }))
  );
}

function changeFrom(view: EditorView, act: () => boolean): Transaction {
  const dispatch = view.dispatch;
  const changes: Transaction[] = [];
  view.dispatch = (tr) => {
    if (tr.docChanged) changes.push(tr);
    dispatch(tr);
  };
  try {
    expect(act()).toBe(true);
  } finally {
    view.dispatch = dispatch;
  }
  expect(changes).toHaveLength(1);
  return changes[0];
}

function expectCaret(view: EditorView, row: number, column: number): void {
  expect(view.state.selection.empty).toBe(true);
  expect(view.state.selection.$head.parent.type.name).toBe("paragraph");
  const { top, left } = selectedRect(view.state);
  expect([top, left]).toEqual([row, column]);
}

for (const undo of ["local", "shared"] as const) {
  for (const action of TABLE_ACTIONS) {
    test(`I2 (${undo}): ${action.name} is one isolated table edit`, async () => {
      await withMarksEditor(
        action.markdown,
        ({ view, press, depths }) => {
          action.prepare?.(view);
          action.place(view);
          const before = view.state.doc;
          const beforeDepth = depths()[undo === "local" ? "history" : "yjs"];
          const changed = changeFrom(view, () => action.run(view));
          const raw = documentTable(changed.doc);
          const table = documentTable(view.state.doc);
          expect(blockIdOf(table)).not.toBeNull();
          expectCaret(view, ...action.caret);
          if (action.name === "insert") {
            expect(raw.children.map((row) => row.type.name)).toEqual([
              "table_header_row",
              "table_row",
              "table_row",
            ]);
            expect(
              raw.children.map((row) =>
                row.children.map((cell) => [cell.textContent, cell.attrs.alignment])
              )
            ).toEqual(
              Array.from({ length: 3 }, () => Array.from({ length: 3 }, () => ["", "none"]))
            );
          } else {
            const original = documentTable(before);
            const expected = cells(original);
            const [row, column] = action.caret;
            const emptyCell = {
              content: [raw.type.schema.nodes.paragraph.create().toJSON()],
              alignment: "none",
            };
            switch (action.name) {
              case "add-row-above":
              case "add-row-below":
                expected.splice(
                  row,
                  0,
                  expected[0].map(({ alignment }) => ({ ...emptyCell, alignment }))
                );
                break;
              case "add-column-left":
              case "add-column-right":
                for (const cellsInRow of expected) cellsInRow.splice(column, 0, emptyCell);
                break;
              case "delete-row":
                expected.splice(3, 1);
                break;
              case "delete-column":
                for (const cellsInRow of expected) cellsInRow.splice(2, 1);
                break;
            }
            expect(blockIdOf(table)).toBe(blockIdOf(original));
            expect(cells(raw)).toEqual(expected);
          }

          const afterFirst = view.state.doc;
          expect(afterFirst.eq(before)).toBe(false);
          expect(depths()[undo === "local" ? "history" : "yjs"]).toBe(beforeDepth + 1);
          expect(runTableAction(view, tableContext(view), "add-row-below")).toBe(true);
          const afterSecond = view.state.doc;
          expect(afterSecond.eq(afterFirst)).toBe(false);
          view.dispatch(view.state.tr.insertText("X"));
          expect(view.state.doc.eq(afterSecond)).toBe(false);
          expect(depths()[undo === "local" ? "history" : "yjs"]).toBe(beforeDepth + 3);
          for (const expected of [afterSecond, afterFirst, before]) {
            press("Mod-z");
            expect(view.state.doc.eq(expected)).toBe(true);
          }
        },
        { undo }
      );
    });
  }

  test(`I2 (${undo}): deleting the header promotes the marked body row and retains header alignments`, async () => {
    await withMarksEditor(
      TABLE_DOCUMENT,
      ({ view, press, depths }) => {
        placeInCell(view, 0, 1);
        const before = view.state.doc;
        const table = documentTable(before);
        // Keep GFM's alignment plugin out of this fixture so the old header and the promoted
        // cell can disagree. The command transaction itself must take the old header's value.
        const { tableStart } = selectedRect(view.state);
        const bodyCell = tableStart + TableMap.get(table).map[4];
        const bare = EditorState.create({ doc: before, selection: view.state.selection });
        const mismatched = bare.apply(bare.tr.setNodeAttribute(bodyCell, "alignment", "left"));
        const promotedRaw = tableItemTransaction(tableContext(view), mismatched, "delete-row");
        expect(promotedRaw?.doc.child(1).child(0).child(1).attrs.alignment).toBe("center");
        const raw = changeFrom(view, () => runTableAction(view, tableContext(view), "delete-row"));
        expect(raw.steps).toHaveLength(1);
        const after = documentTable(view.state.doc);
        const promoted = after.child(0);
        expect(promoted.type.name).toBe("table_header_row");
        expect(promoted.children.map((cell) => cell.type.name)).toEqual([
          "table_header",
          "table_header",
          "table_header",
        ]);
        expect(promoted.children.map((cell) => cell.textContent)).toEqual(["A1 Q1", "A2", "A3"]);
        expect(promoted.children.map((cell) => cell.attrs.alignment)).toEqual(
          table.child(0).children.map((cell) => cell.attrs.alignment)
        );
        expect(
          promoted
            .child(0)
            .child(0)
            .children.flatMap((inline) =>
              inline.marks.map((mark) => [mark.type.name, mark.attrs.id])
            )
        ).toEqual([
          ["proofComment", "comment-a1"],
          ["dispatchAsk", "ask-a1"],
        ]);
        expect(promoted.children.map((cell) => cell.content.toJSON())).toEqual(
          table.child(1).children.map((cell) => cell.content.toJSON())
        );
        expect(after.children.slice(1).map((row) => row.toJSON())).toEqual(
          table.children.slice(2).map((row) => row.toJSON())
        );
        expect(blockIdOf(after)).toBe(blockIdOf(table));
        expectCaret(view, 0, 1);
        expect(depths()[undo === "local" ? "history" : "yjs"]).toBe(1);
        press("Mod-z");
        expect(view.state.doc.eq(before)).toBe(true);
      },
      { undo }
    );
  });
}

const TWO_ROWS = "Peer\n\n| H1 | H2 |\n| --- | --- |\n| A1 | A2 |";

test("B8: a header never offers a row above", async () => {
  await withMarksEditor(TABLE_DOCUMENT, ({ view }) => {
    placeInCell(view, 0, 0);
    expect(tableItems(view.state)).toEqual([
      "add-row-below",
      "add-column-left",
      "add-column-right",
      "delete-row",
      "delete-column",
    ]);
  });
});

test("B9: two rows offer no row delete from either row", async () => {
  await withMarksEditor(TWO_ROWS, ({ view }) => {
    for (const row of [0, 1]) {
      placeInCell(view, row, 0);
      expect(tableItems(view.state)).not.toContain("delete-row");
    }
  });
});

test("B10: a one-column table offers no column delete", async () => {
  await withMarksEditor("Peer\n\n| H1 |\n| --- |\n| A1 |", ({ view }) => {
    placeInCell(view, 1, 0);
    expect(tableItems(view.state)).not.toContain("delete-column");
  });
});

for (const [parent, fits, schema, where] of [
  ["doc", true, blockSchema, ""],
  ["table_cell", false, blockSchema, ""],
  ["requirement", true, blockSchema, ""],
  ["requirement", false, readerBlockSchema, " where the editor creates no widened content"],
  ["callout", true, blockSchema, ""],
  ["ask", false, blockSchema, ""],
] as const) {
  test(`tableFitsAt: an empty paragraph in ${parent} ${fits ? "accepts" : "refuses"} a table${where}`, async () => {
    await withMarksEditor(
      "Peer",
      ({ view }) => {
        const { schema } = view.state;
        const empty = schema.nodes.paragraph.create();
        let node = empty;
        if (parent === "table_cell") {
          const header = schema.nodes.table_header_row.create(
            null,
            schema.nodes.table_header.create(null, schema.nodes.paragraph.create())
          );
          const body = schema.nodes.table_row.create(
            null,
            schema.nodes.table_cell.create(null, empty)
          );
          node = schema.nodes.table.create(null, [header, body]);
        } else if (parent === "ask") {
          const text = schema.nodes.paragraph.create(null, schema.text("Option"));
          const list = schema.nodes.bullet_list.create(
            null,
            schema.nodes.list_item.create(null, text)
          );
          node = schema.nodes.ask.create(null, [text, list, list, empty]);
        } else if (parent !== "doc") {
          node = schema.nodes[parent].create(null, empty);
        }
        const doc = schema.topNodeType.create(null, node);
        let at = -1;
        doc.descendants((child, pos) => {
          if (child === empty) at = pos + 1;
        });
        expect(at).toBeGreaterThan(0);
        const state = EditorState.create({ doc, selection: TextSelection.create(doc, at) });
        expect(tableFitsAt(state)).toBe(fits);
        const slash = state.apply(state.tr.insertText("/ta"));
        expect(tableFitsAt(slash)).toBe(fits);
        if (fits) {
          const ordinary = state.apply(state.tr.insertText("text"));
          expect(tableFitsAt(ordinary)).toBe(false);
          const inserted = insertTable(tableContext(view), slash);
          expect(inserted?.doc.textContent).toBe("");
          expect(inserted?.selection.$head.node(-1).type.name).toBe("table_header");
        }
      },
      { blockSchema: schema }
    );
  });
}
