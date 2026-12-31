import { expect, spyOn, test } from "bun:test";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { MarkAction } from "../src/lib";
import { withMarksEditor } from "./marks-editor";
import { cellHolding, cellPositions, endOfText, selectCells } from "./paste";

const TABLE = [
  "| a1 | b1 | c1 |",
  "| --- | --- | --- |",
  "| a2 | b2 | c2 |",
  "| a3 | b3 | c3 |",
  "| a4 | b4 | c4 |",
].join("\n");

const ROW = ["a2", "b2", "c2"];
const COLUMN = ["b1", "b2", "b3", "b4"];

const AREAS = [
  { cells: ROW, name: "a row", placement: null },
  { cells: COLUMN, name: "a column", placement: "apart" },
  { cells: ["b2", "c2", "b3", "c3"], name: "a block of two by two", placement: "apart" },
] as const;
const CELLS_APART =
  "This comment can quote only cells that stand side by side in one row. Select the cells of one row, or one cell.";

const MARK_TYPES = { ask: "dispatchAsk", comment: "proofComment" } as const;

function drag(view: EditorView, from: string, to: string): void {
  const { doc } = view.state;
  selectCells(view, cellHolding(doc, from), cellHolding(doc, to));
}

function dragOver(view: EditorView, cells: readonly string[]): void {
  drag(view, cells[0], cells[cells.length - 1]);
}

function marksHeld(view: EditorView): { id: unknown; text: string; type: string }[] {
  const held: { id: unknown; text: string; type: string }[] = [];
  view.state.doc.descendants((node) => {
    for (const mark of node.marks) {
      held.push({ id: mark.attrs.id, text: node.text ?? node.type.name, type: mark.type.name });
    }
    return true;
  });
  return held;
}

function selectionBar(view: EditorView) {
  const bar = view.dom.parentElement?.querySelector<HTMLElement>(".dispatch-action-bar");
  if (bar === null || bar === undefined) throw new Error("the editor has no selection bar");
  const buttons = [...bar.querySelectorAll<HTMLButtonElement>("button")];
  return {
    offered: () =>
      bar.style.display === "none"
        ? []
        : buttons.filter((button) => !button.hidden).map((button) => button.textContent),
    press: (label: string) => {
      const button = buttons.find((candidate) => candidate.textContent === label);
      if (button === undefined) throw new Error(`the selection bar has no ${label} button`);
      button.click();
    },
    says: () => bar.querySelector('[role="status"]')?.textContent ?? null,
  };
}

function spanOf(view: EditorView, cells: readonly string[]): { from: number; to: number } {
  const { doc } = view.state;
  return {
    from: endOfText(doc, cells[0]) - cells[0].length,
    to: endOfText(doc, cells[cells.length - 1]),
  };
}

for (const { cells, name, placement } of AREAS) {
  for (const backwards of [false, true]) {
    const way = backwards ? "from its last cell to its first" : "from its first cell to its last";
    test(`Comment and Ask over ${name}, dragged ${way}, mark each selected cell and no other, and hand on the text of all`, async () => {
      for (const kind of ["comment", "ask"] as const) {
        const actions: MarkAction[] = [];
        await withMarksEditor(
          TABLE,
          ({ handle, view }) => {
            dragOver(view, backwards ? [...cells].reverse() : cells);
            if (kind === "comment") expect(handle.commentOnSelection()).toBe(true);
            else selectionBar(view).press("Ask");
            expect(actions).toEqual([
              {
                ...spanOf(view, cells),
                kind,
                markId: expect.any(String),
                placement,
                quote: cells.join("\n"),
              },
            ]);
            const [action] = actions;
            const id = "markId" in action ? action.markId : undefined;
            expect(marksHeld(view)).toEqual(
              cells.map((text) => ({ id, text, type: MARK_TYPES[kind] }))
            );
          },
          { onMarkAction: (action) => void actions.push(action) }
        );
      }
    });
  }
}

test("a selected cell with no word is left out, wherever the drag ends, and cells with no word alone get no bar", async () => {
  const actions: MarkAction[] = [];
  await withMarksEditor(
    "| a1 | b1 | c1 |\n| --- | --- | --- |\n| a2 | ![](/p.png) | c2 |\n| a3 |  |  |",
    ({ handle, view }) => {
      const bar = selectionBar(view);
      dragOver(view, ["a2", "c2"]);
      expect(handle.commentOnSelection()).toBe(true);
      expect(actions.at(-1)).toMatchObject({
        kind: "comment",
        placement: "apart",
        quote: "a2\nc2",
      });
      expect(marksHeld(view).map(({ text }) => text)).toEqual(["a2", "c2"]);

      const empty = cellPositions(view).filter(({ text }) => text === "");
      const [, , last] = empty;
      selectCells(view, cellHolding(view.state.doc, "a3"), last.pos);
      expect(bar.offered()).toEqual(["Comment", "Ask"]);
      expect(handle.commentOnSelection()).toBe(true);
      expect(actions.at(-1)).toMatchObject({ kind: "comment", quote: "a3" });
      expect(marksHeld(view).map(({ text }) => text)).toEqual(["a2", "c2", "a3"]);

      selectCells(view, empty[1].pos, last.pos);
      expect(bar.offered()).toEqual([]);
      expect(handle.commentOnSelection()).toBe(false);
      expect(actions).toHaveLength(2);
    },
    { onMarkAction: (action) => void actions.push(action) }
  );
});

test("Suggest is offered for one cell and for no more, and Define for any", async () => {
  const actions: MarkAction[] = [];
  let defined = 0;
  await withMarksEditor(
    TABLE,
    ({ handle, view }) => {
      const bar = selectionBar(view);
      dragOver(view, ROW);
      expect(bar.offered()).toEqual(["Comment", "Ask", "Define"]);
      bar.press("Suggest");
      expect(marksHeld(view)).toEqual([]);
      expect(actions).toEqual([]);
      bar.press("Define");
      expect(defined).toBe(1);
      view.dispatch(view.state.tr);
      expect(bar.offered()).toEqual([]);

      drag(view, "b2", "b2");
      expect(bar.offered()).toEqual(["Comment", "Suggest", "Ask", "Define"]);
      bar.press("Suggest");
      expect(actions).toMatchObject([{ kind: "suggest", quote: "b2" }]);
      expect(handle.defineSelection()).toBe(true);
      expect(defined).toBe(2);
    },
    {
      onDefine: () => {
        defined += 1;
      },
      onMarkAction: (action) => void actions.push(action),
    }
  );
});

test("a comment over several cells is one write and no undo step, and its removal takes every mark off in one write", async () => {
  for (const undo of ["local", "shared"] as const) {
    const actions: MarkAction[] = [];
    await withMarksEditor(
      TABLE,
      ({ depths, handle, press, view, ydoc }) => {
        let writes = 0;
        ydoc.on("update", () => {
          writes += 1;
        });
        dragOver(view, COLUMN);
        expect(handle.commentOnSelection()).toBe(true);
        expect(writes).toBe(1);
        expect(depths()).toEqual({ history: 0, yjs: 0 });
        press("Mod-z");
        expect(marksHeld(view).map(({ text }) => text)).toEqual(COLUMN);

        const [action] = actions;
        if (action.kind !== "comment") throw new Error("the bar reported no comment");
        handle.removeMark(action.markId);
        expect(marksHeld(view)).toEqual([]);
        expect(writes).toBe(2);
      },
      { onMarkAction: (action) => void actions.push(action), undo }
    );
  }
});

test("a refused action over several cells takes its own marks off every cell and leaves the others'", async () => {
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  try {
    for (const label of ["Comment", "Ask"]) {
      let refuses = false;
      const kinds: string[] = [];
      await withMarksEditor(
        TABLE,
        async ({ view }) => {
          const bar = selectionBar(view);
          dragOver(view, ROW);
          bar.press(label);
          const before = marksHeld(view);
          expect(before.map(({ text }) => text)).toEqual(ROW);

          refuses = true;
          dragOver(view, COLUMN);
          bar.press(label);
          expect(marksHeld(view)).toHaveLength(ROW.length + COLUMN.length);
          await Promise.resolve();
          await Promise.resolve();
          expect(kinds).toHaveLength(2);
          expect(marksHeld(view)).toEqual(before);
        },
        {
          onMarkAction: (action) => {
            kinds.push(action.kind);
            return refuses ? Promise.reject(new Error("composer closed")) : undefined;
          },
        }
      );
    }
    expect(warn).toHaveBeenCalledTimes(2);
  } finally {
    warn.mockRestore();
  }
});

test("a reader who may only comment quotes cells that are one run, and the bar says why it quotes no others until the selection changes", async () => {
  const actions: MarkAction[] = [];
  await withMarksEditor(
    TABLE,
    ({ handle, view }) => {
      const bar = selectionBar(view);
      for (const cells of [ROW, [...ROW].reverse()]) {
        dragOver(view, cells);
        expect(bar.offered()).toEqual(["Comment"]);
        expect(handle.commentOnSelection()).toBe(true);
        expect(actions.at(-1)).toEqual({ kind: "quote-comment", ...spanOf(view, ROW) });
      }
      expect(actions).toHaveLength(2);
      for (const cells of [COLUMN, [...COLUMN].reverse()]) {
        dragOver(view, cells);
        expect(bar.offered()).toEqual(["Comment"]);
        expect(bar.says()).toBeNull();
        bar.press("Comment");
        expect(handle.commentOnSelection()).toBe(true);
        view.dispatch(view.state.tr);
        expect(bar.says()).toBe(CELLS_APART);
        expect(bar.offered()).toEqual(["Comment"]);
      }
      expect(actions).toHaveLength(2);
      expect(marksHeld(view)).toEqual([]);

      dragOver(view, ROW);
      expect(bar.says()).toBeNull();
      dragOver(view, COLUMN);
      bar.press("Comment");
      expect(bar.says()).toBe(CELLS_APART);
      handle.setAccess("edit");
      expect(bar.says()).toBeNull();
    },
    { access: "comment", onMarkAction: (action) => void actions.push(action) }
  );
});
